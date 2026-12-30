package a13n_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func TestSecretStoresLifecycle(t *testing.T) {
	const store = `{"id":"store","version":1,"name":"app-secrets","type":"vault"}`
	const updated = `{"id":"store","version":2,"name":"app-secrets","type":"vault","enabled":false}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Workspace-ID"); got != "workspace" {
			t.Errorf("workspace header = %q", got)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/secret-store-types":
			write(w, 200, `[{"type":"vault","requires_field":true,"profiles":["dev"]}]`)
		case "POST /api/v1/secret-stores":
			var body a13n.SecretStoreCreate
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name != "app-secrets" || body.Type != "vault" {
				t.Errorf("create body = %+v, %v", body, err)
			}
			write(w, 201, store)
		case "GET /api/v1/secret-stores":
			switch cursor := r.URL.Query().Get("cursor"); cursor {
			case "":
				write(w, 200, `{"items":[],"next_cursor":"next"}`)
			case "next":
				write(w, 200, `{"items":[`+store+`],"next_cursor":null}`)
			default:
				t.Errorf("unexpected cursor: %q", cursor)
				write(w, 400, `{}`)
			}
		case "GET /api/v1/secret-stores/store":
			write(w, 200, store)
		case "PATCH /api/v1/secret-stores/store":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || string(body["enabled"]) != "false" {
				t.Errorf("update body = %+v, %v", body, err)
			}
			if got := r.Header.Get("If-Match"); got != `"store:1"` {
				t.Errorf("update If-Match = %q", got)
			}
			write(w, 200, updated)
		case "POST /api/v1/secret-stores/store/test":
			w.WriteHeader(204)
		case "DELETE /api/v1/secret-stores/store":
			if got := r.Header.Get("If-Match"); got != `"store:2"` {
				t.Errorf("delete If-Match = %q", got)
			}
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			write(w, 404, `{}`)
		}
	}))
	t.Cleanup(server.Close)
	client, err := a13n.NewLoginSessionClient(server.URL, a13n.LoginSessionConfig{}, a13n.WithWorkspace("workspace"))
	ctx := context.Background()
	stores := must(t, client, err).SecretStores
	types, err := stores.ListTypes(ctx)
	if got := must(t, types, err); len(*got) != 1 || (*got)[0].Type != "vault" || !(*got)[0].RequiresField {
		t.Fatalf("store types = %+v", got)
	}
	created, err := stores.Create(ctx, a13n.SecretStoreCreate{Name: "app-secrets", Type: "vault"})
	handle := stores.Handle(must(t, created, err).ID)
	var ids []string
	for store, err := range stores.All(ctx, nil) {
		ids = append(ids, must(t, store, err).ID)
	}
	if len(ids) != 1 || ids[0] != "store" {
		t.Fatalf("store listing = %v", ids)
	}
	fetched, err := handle.Get(ctx)
	changed, err := handle.Update(ctx, must(t, fetched, err).ETag(), a13n.SecretStoreUpdate{Enabled: ptr(false)})
	changed = must(t, changed, err)
	if changed.Enabled || changed.Version != 2 {
		t.Fatalf("updated store = %+v", changed)
	}
	if err := handle.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := handle.Delete(ctx, changed.ETag()); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshEgressCredentialReadsAcceptedResponseAndDoesNotRetry(t *testing.T) {
	var attempts atomic.Int32
	client := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || err != nil || len(body) != 0 || r.Header.Get("If-Match") != "" || r.Header.Get("Idempotency-Key") != "" {
			t.Errorf("unexpected refresh request: %s, body length %d, error %v", r.Method, len(body), err)
		}
		switch r.URL.Path {
		case "/api/v1/egress-credentials/credential/refresh":
			write(w, 202, `{"id":"credential","source":"external","secret_store_id":"store","credential_version":2}`)
		case "/api/v1/egress-credentials/unavailable/refresh":
			attempts.Add(1)
			write(w, 503, `{"error":{"code":"unavailable","message":"unavailable"}}`)
		default:
			t.Errorf("unexpected refresh path: %s", r.URL.Path)
			write(w, 404, `{}`)
		}
	}, a13n.WithMaxRetries(2))
	resource := client.Environments.EgressCredentials
	ctx := context.Background()
	var raw a13n.RawResponse
	credential, err := resource.Handle("credential").Refresh(ctx, a13n.WithResponseInto(&raw))
	credential = must(t, credential, err)
	if storeID, ok := credential.SecretStoreID.Get(); !ok || storeID != "store" || credential.Source != a13n.CredentialSourceExternal {
		t.Fatalf("refresh response = %+v", credential)
	}
	if raw.StatusCode != 202 {
		t.Fatalf("refresh status = %d", raw.StatusCode)
	}
	_, err = resource.Handle("unavailable").Refresh(ctx)
	var status *a13n.APIStatusError
	if !errors.As(err, &status) || status.Code != "unavailable" || attempts.Load() != 1 {
		t.Fatalf("refresh error = %v; attempts = %d", err, attempts.Load())
	}
}

func TestRunOptionsPrivateNetworkAccessRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  a13n.Opt[a13n.PrivateNetworkAccess]
		wire string
	}{
		{"omitted", a13n.Opt[a13n.PrivateNetworkAccess]{}, `{}`},
		{"null", a13n.Null[a13n.PrivateNetworkAccess](), `{"private_network_access":null}`},
		{"deny", a13n.Some(a13n.PrivateNetworkAccessDeny), `{"private_network_access":"deny"}`},
		{"allow-local", a13n.Some(a13n.PrivateNetworkAccessAllowLocal), `{"private_network_access":"allow_local"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := a13n.RunOptions{Configuration: a13n.Some(a13n.RunConfiguration{PrivateNetworkAccess: tc.opt})}
			optionsJSON := `{"configuration":` + tc.wire + `}`
			modelJSON := `{"options":` + optionsJSON + `}`
			want := decode[map[string]any](t, []byte(optionsJSON))
			for _, body := range []any{a13n.NewThread{Options: &options}, a13n.Message{Options: &options}, a13n.Fork{Options: &options}} {
				encoded, err := json.Marshal(body)
				got := decode[map[string]json.RawMessage](t, must(t, encoded, err))
				if actual := decode[map[string]any](t, got["options"]); !reflect.DeepEqual(actual, want) {
					t.Fatalf("%T options = %s, want %s", body, got["options"], optionsJSON)
				}
			}
			run := decode[a13n.Run](t, []byte(modelJSON))
			entry := decode[a13n.InboxEntry](t, []byte(modelJSON))
			streamRun := decode[a13n.SessionRun](t, []byte(modelJSON))
			stream := decode[a13n.SessionThreadFrame](t, []byte(`{"entries":[`+modelJSON+`]}`))
			runConfig, runOK := run.Options.Configuration.Get()
			entryConfig, entryOK := entry.Options.Configuration.Get()
			streamRunConfig, streamRunOK := streamRun.Options.Configuration.Get()
			if len(stream.Entries) != 1 {
				t.Fatalf("stream entries = %+v", stream.Entries)
			}
			streamEntryConfig, streamEntryOK := stream.Entries[0].Options.Configuration.Get()
			if !runOK || !entryOK || !streamRunOK || !streamEntryOK {
				t.Fatal("configuration missing from decoded options")
			}
			for _, got := range []a13n.Opt[a13n.PrivateNetworkAccess]{
				runConfig.PrivateNetworkAccess, entryConfig.PrivateNetworkAccess,
				streamRunConfig.PrivateNetworkAccess, streamEntryConfig.PrivateNetworkAccess,
			} {
				if got != tc.opt {
					t.Fatalf("private network access = %+v, want %+v", got, tc.opt)
				}
			}
			for _, got := range []any{run.Options, entry.Options, streamRun.Options, stream.Entries[0].Options} {
				encoded, err := json.Marshal(got)
				if actual := decode[map[string]any](t, must(t, encoded, err)); !reflect.DeepEqual(actual, want) {
					t.Fatalf("%T options round-trip = %s, want %s", got, encoded, optionsJSON)
				}
			}
		})
	}
}
