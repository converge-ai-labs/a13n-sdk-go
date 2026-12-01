package a13n_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func must[T any](t *testing.T, value T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return value
}
func clientFor(t *testing.T, handler http.HandlerFunc, opts ...a13n.ClientOption) *a13n.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c, err := a13n.NewClient(append([]a13n.ClientOption{a13n.WithServiceURL(server.URL), a13n.WithAPIKey("test-key")}, opts...)...)
	return must(t, c, err)
}
func write(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}
func ptr[T any](v T) *T { return &v }

func TestClientConstructorsAndNoRedirect(t *testing.T) {
	var leaked atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Store(true) }))
	defer target.Close()
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/base/healthz" {
			write(w, 200, `{"auth":"`+r.Header.Get("Authorization")+`"}`)
			return
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer service.Close()
	ctx := context.Background()
	t.Setenv("A13N_SERVICE_URL", service.URL+"/base")
	t.Setenv("A13N_API_KEY", "")
	if _, err := a13n.NewClient(); err == nil {
		t.Fatal("missing key accepted")
	}
	t.Setenv("A13N_API_KEY", "env-secret")
	if _, err := a13n.NewClient(a13n.WithServiceURL(service.URL)); err == nil {
		t.Fatal("explicit host used env key")
	}
	client, err := a13n.NewClient()
	client = must(t, client, err)
	health, err := client.Health(ctx)
	if (*must(t, health, err))["auth"] != "Bearer env-secret" {
		t.Fatal("env key not used")
	}
	if _, err = client.Ready(ctx); err == nil || leaked.Load() {
		t.Fatal("redirect followed")
	}
	public, err := a13n.NewPublicClient(service.URL + "/base")
	public = must(t, public, err)
	health, err = public.Health(ctx)
	if (*must(t, health, err))["auth"] != "" {
		t.Fatal("public client used env key")
	}
	if _, err = public.WithOptions(a13n.WithWorkspace("w")); err == nil {
		t.Fatal("non-login client scoped")
	}
}

func TestSessionDerivationCASAndLogRedaction(t *testing.T) {
	var logs bytes.Buffer
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "session-secret", Path: "/"})
			write(w, 200, `{"principal_id":"usr","csrf_token":"csrf-secret"}`)
		case "/api/v1/agents/agt":
			if cookie, _ := r.Cookie("session"); cookie == nil || cookie.Value != "session-secret" {
				t.Error("missing shared cookie")
			}
			if r.Method == "PATCH" {
				if r.Header.Get("X-Workspace-ID") != "w2" || r.Header.Get("X-CSRF-Token") != "csrf-secret" || r.Header.Get("If-Match") != `"agt:3"` {
					t.Error("missing scope, CSRF or ETag")
				}
				var body map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&body) != nil || string(body["description"]) != "null" || string(body["name"]) != `""` || body["labels"] != nil {
					t.Errorf("wrong patch: %v", body)
				}
				write(w, 200, `{"id":"agt","version":4}`)
				return
			}
			w.Header().Set("X-Test-Scope", r.Header.Get("X-Workspace-ID"))
			write(w, 200, `{"id":"agt","version":3}`)
		default:
			if r.Header.Get("X-Workspace-ID") != "" {
				t.Error("scope leaked to public route")
			}
			write(w, 200, `{}`)
		}
	}))
	defer server.Close()
	orig, err := a13n.NewLoginSessionClient(server.URL, a13n.LoginSessionConfig{}, a13n.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	orig = must(t, orig, err)
	scoped, err := orig.WithOptions(a13n.WithWorkspace("w2"))
	scoped = must(t, scoped, err)
	ctx := context.Background()
	login, err := orig.Auth.Login(ctx, a13n.LoginInput{Email: "person@example.com", Password: ptr("password-secret")})
	login = must(t, login, err)
	var raw a13n.RawResponse
	seen, err := orig.Agents.Handle("agt").Get(ctx, a13n.WithResponseInto(&raw))
	seen = must(t, seen, err)
	if raw.StatusCode != 200 || raw.Headers.Get("X-Test-Scope") != "" || seen.ETag() != `"agt:3"` {
		t.Fatal("incorrect unscoped read")
	}
	checked, err := scoped.Agents.Handle("agt").Update(ctx, seen.ETag(), a13n.AgentUpdate{Description: a13n.Null[string](), Name: a13n.String("")})
	checked = must(t, checked, err)
	if checked.ETag() != `"agt:4"` {
		t.Fatal(checked.ETag())
	}
	_, _ = scoped.Health(ctx)
	diagnostic := logs.String() + fmt.Sprintf("%+v %#v %#v %#v", orig, login, raw, a13n.LoginInput{Password: ptr("password-secret")})
	for _, secret := range []string{"session-secret", "csrf-secret", "password-secret", "Authorization", "Cookie"} {
		if strings.Contains(diagnostic, secret) {
			t.Fatalf("diagnostics leaked %q", secret)
		}
	}
}

func TestCursorIteratorEmptyPagesRepeatAndBreak(t *testing.T) {
	var hits atomic.Int32
	client := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		i := hits.Add(1)
		switch r.URL.Query().Get("cursor") {
		case "":
			write(w, 200, `{"items":[],"next_cursor":"next"}`)
		case "next":
			write(w, 200, `{"items":[{"id":"one"}],"next_cursor":"`+map[bool]string{true: "repeat", false: "next"}[i > 2]+`"}`)
		case "repeat":
			write(w, 200, `{"items":[],"next_cursor":"repeat"}`)
		default:
			t.Errorf("unexpected cursor %s", r.URL.RawQuery)
			write(w, 400, `{}`)
		}
	})
	ctx := context.Background()
	for agent, err := range client.Agents.All(ctx, nil) {
		if err != nil || agent.ID != "one" {
			t.Fatalf("%v %v", agent, err)
		}
		break
	}
	if hits.Load() != 2 {
		t.Fatalf("break fetched more pages: %d", hits.Load())
	}
	var repeated error
	for _, err := range client.Agents.All(ctx, nil) {
		repeated = err
	}
	if !errors.Is(repeated, a13n.ErrRepeatedCursor) || hits.Load() != 5 {
		t.Fatalf("repeat guard: %v, calls=%d", repeated, hits.Load())
	}
}

func TestAPIStatusErrorAndParentFileETag(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/memories/mem/files/notes/a.md" {
			t.Errorf("wrong path %s", r.URL.Path)
		}
		if r.Method == "GET" {
			write(w, 200, `{"id":"file","path":"notes/a.md","version":9}`)
			return
		}
		if r.Header.Get("If-Match") != `"file:9"` {
			t.Error("wrong CAS token")
		}
		w.Header().Set("X-Request-ID", "req")
		write(w, 412, `{"error":{"code":"precondition_failed","message":"Read current file","details":{"reason":"stale","current_etag":"\"file:10\""}}}`)
	})
	h := c.Memories.Handle("mem").Files.Handle("notes/a.md")
	got, err := h.Read(context.Background())
	got = must(t, got, err)
	err = h.Delete(context.Background(), got.ETag())
	var status *a13n.APIStatusError
	if !errors.Is(err, a13n.ErrPreconditionFailed) || !errors.As(err, &status) || status.Reason != "stale" || status.RequestID != "req" || !strings.Contains(err.Error(), `"file:10"`) {
		t.Fatalf("failed error projection: %v", err)
	}
	if !errors.Is(h.Delete(context.Background(), ""), a13n.ErrPreconditionRequired) {
		t.Fatal("missing CAS was not rejected locally")
	}
	if tag := (a13n.Model{Key: "provider/model", Version: 2}).ETag(); tag != `"provider/model:2"` {
		t.Fatal(tag)
	}
}

func TestSafeRetryPolicyAndSameKey(t *testing.T) {
	var calls atomic.Int32
	var requestBody string
	client := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		i := calls.Add(1)
		data, _ := io.ReadAll(r.Body)
		if i == 1 {
			requestBody = string(data)
		}
		if r.Header.Get("Idempotency-Key") != "persist-this" || requestBody != string(data) {
			t.Error("retry changed intent")
		}
		if i < 3 {
			w.Header().Set("Retry-After", "0")
			write(w, 503, `{}`)
			return
		}
		write(w, 200, `{"thread":{"id":"thr"},"entry":{"id":"ent"},"run":null}`)
	})
	handle, err := client.Agents.Handle("agt").Submit(context.Background(), a13n.Text("hello"), a13n.WithIdempotencyKey("persist-this"))
	handle = must(t, handle, err)
	if calls.Load() != 3 || handle.IdempotencyKey() != "persist-this" {
		t.Fatal("safe retry policy did not preserve result")
	}
}

func TestNonReplayableAndCASWritesNotRetried(t *testing.T) {
	for _, test := range []string{"upload", "cas", "create"} {
		t.Run(test, func(t *testing.T) {
			var calls atomic.Int32
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "0")
				write(w, 503, `{"error":{"code":"unavailable"}}`)
			})
			var err error
			ctx := context.Background()
			switch test {
			case "upload":
				_, err = c.Assets.Uploads.Create(ctx, a13n.UploadFile{Filename: "file.txt", Body: io.LimitReader(strings.NewReader("hello"), 5)})
			case "cas":
				_, err = c.Agents.Handle("agt").Archive(ctx, `"agt:1"`)
			case "create":
				_, err = c.Agents.Create(ctx, a13n.AgentCreate{})
			}
			if !errors.Is(err, a13n.ErrServer) || calls.Load() != 1 {
				t.Fatalf("%s sent %d: %v", test, calls.Load(), err)
			}
		})
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUnknownWriteOutcomeAndCancellation(t *testing.T) {
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("connection terminated; private credential evidence")
	})
	client, err := a13n.NewClient(a13n.WithServiceURL("https://unit.invalid"), a13n.WithAPIKey("k"), a13n.WithRoundTripper(transport), a13n.WithMaxRetries(0))
	client = must(t, client, err)
	_, err = client.Agents.Handle("agt").Submit(context.Background(), a13n.Text("hello"), a13n.WithIdempotencyKey("stable"))
	var uncertain *a13n.UnknownOutcomeError
	if !errors.As(err, &uncertain) || uncertain.IdempotencyKey != "stable" || !errors.Is(err, a13n.ErrTransport) || strings.Contains(err.Error(), "private credential") {
		t.Fatalf("unknown outcome: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Agents.Handle("agt").Submit(ctx, a13n.Text("hello"))
	if !errors.Is(err, context.Canceled) || errors.As(err, &uncertain) {
		t.Fatalf("cancel before dispatch: %v", err)
	}
}

func TestRetryAfterPreservesStatusWhenRetryCannotWait(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		budget       time.Duration
	}{
		{"over client budget", "61", 0},
		{"HTTP date over client budget", time.Now().Add(2 * time.Minute).UTC().Format(http.TimeFormat), 0},
		{"overflowing delay", "999999999999999999999999", 0},
		{"beyond caller deadline", "5", 2 * time.Second},
		{"HTTP date beyond caller deadline", time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat), 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", tc.header)
				w.Header().Set("X-Request-ID", "retry-after-test")
				write(w, 429, `{"error":{"code":"rate_limited"}}`)
			})
			parent := context.Background()
			if tc.budget != 0 {
				withDeadline, cancel := context.WithTimeout(parent, tc.budget)
				defer cancel()
				parent = withDeadline
			}
			ctx, cancel := context.WithCancel(parent)
			defer cancel()
			// The client-bound cases have no context deadline. Cancel only
			// to fail promptly if a regression makes the request wait.
			timer := time.AfterFunc(2*time.Second, cancel)
			defer timer.Stop()
			_, err := c.Agents.Handle("agt").Submit(ctx, a13n.Text("next"), a13n.WithThread("thr"))
			var status *a13n.APIStatusError
			if !errors.Is(err, a13n.ErrRateLimited) || !errors.As(err, &status) || status.RequestID != "retry-after-test" || calls.Load() != 1 || ctx.Err() != nil {
				t.Fatalf("expected the original HTTP response without waiting or retrying: %v, calls=%d, ctx=%v", err, calls.Load(), ctx.Err())
			}
		})
	}
}

func TestUncertainGatewayResponseKeepsSubmissionKey(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) { write(w, 502, `gateway returned an incomplete response`) }, a13n.WithMaxRetries(0))
	_, err := c.Agents.Handle("agt").Submit(context.Background(), a13n.Text("hello"), a13n.WithIdempotencyKey("gateway"))
	var uncertain *a13n.UnknownOutcomeError
	if !errors.As(err, &uncertain) || uncertain.IdempotencyKey != "gateway" || uncertain.StatusCode != 502 {
		t.Fatalf("unexpected gateway response: %v", err)
	}
}

func TestGetRunAlternateProjectionReturnsRawRatherThanAnEmptyRun(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("view") != "compact" {
			t.Error("missing alternate selector")
		}
		write(w, 200, `{"id":"run","view":"compact","status":"completed","output":{"text":"text preview"}}`)
	})
	ctx := context.Background()
	handle := c.Runs.Handle("run")
	params := &a13n.GetRunParams{View: ptr(a13n.ReadViewCompact)}
	if run, err := handle.Get(ctx, params); run != nil || !errors.Is(err, a13n.ErrProtocol) {
		t.Fatalf("alternate silently decoded: %+v (%v)", run, err)
	}
	var raw a13n.RawResponse
	run, err := handle.Get(ctx, params, a13n.WithResponseInto(&raw))
	if run != nil || err != nil {
		t.Fatalf("alternate failed: %+v (%v)", run, err)
	}
	var summary a13n.RunSummary
	if err = json.Unmarshal(raw.Body, &summary); err != nil || summary.Output.Text != "text preview" {
		t.Fatalf("raw summary not preserved: %v", err)
	}
}
