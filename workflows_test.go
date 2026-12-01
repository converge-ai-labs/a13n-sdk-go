package a13n_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func TestInboxBindsOnlyAfterConsumption(t *testing.T) {
	for _, status := range []string{"consumed", "withdrawn", "failed"} {
		t.Run(status, func(t *testing.T) {
			var polls atomic.Int32
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/threads/thr/inbox/ent":
					outcome := status
					if polls.Add(1) == 1 && status == "consumed" {
						outcome = "assigned"
					}
					write(w, 200, fmt.Sprintf(`{"id":"ent","thread_id":"thr","assigned_run_id":"run","status":%q}`, outcome))
				case "/api/v1/runs/run":
					if status == "consumed" && polls.Load() < 2 {
						t.Error("observer bound to assigned entry")
					}
					write(w, 200, `{"id":"run","status":"completed","output":{"exact":9007199254740993}}`)
				default:
					write(w, 404, `{}`)
				}
			})
			entry := c.Threads.Handle("thr").Inbox.Handle("ent")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			run, err := entry.Result(ctx)
			if status != "consumed" {
				var disposition *a13n.InboxEntryError
				if run != nil || !errors.As(err, &disposition) || disposition.Entry.Status != a13n.EntryStatus(status) || disposition.Run == nil {
					t.Fatalf("incorrect disposition: %v %v", run, err)
				}
				return
			}
			decoded, err := a13n.DecodeOutput[map[string]any](must(t, run, err))
			decoded = must(t, decoded, err)
			if n := decoded["exact"]; n != json.Number("9007199254740993") {
				t.Fatalf("number rounded: %T %v", n, n)
			}
		})
	}
}

func TestBlockingResumeAndToolLoop(t *testing.T) {
	var resumes atomic.Int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/threads":
			write(w, 201, `{"thread":{"id":"thr"},"entry":{"id":"ent"},"run":null}`)
		case "/api/v1/threads/thr/inbox/ent":
			write(w, 200, `{"id":"ent","assigned_run_id":"run","status":"consumed"}`)
		case "/api/v1/runs/run":
			write(w, 200, `{"id":"run","status":"waiting","pending":{"approvals":[{"tool_call_id":"a","tool_name":"approval","arguments":{}}],"calls":[{"tool_call_id":"c","tool_name":"local_review","arguments":{"n":9007199254740993}}]}}`)
		case "/api/v1/runs/run/resume":
			resumes.Add(1)
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("resume missing key")
			}
			var answer struct {
				Approvals map[string]map[string]any
				Calls     map[string]map[string]any
			}
			if json.NewDecoder(r.Body).Decode(&answer) != nil || answer.Approvals["a"]["action"] != "approve" || answer.Calls["c"]["status"] != "failed" || answer.Calls["c"]["message"] != "local failure" {
				t.Errorf("wrong approval/results: %v", answer)
			}
			write(w, 201, `{"id":"successor","status":"accepted"}`)
		case "/api/v1/runs/successor":
			write(w, 200, `{"id":"successor","status":"completed","output":"done"}`)
		default:
			write(w, 404, `{}`)
		}
	})
	ctx := context.Background()
	agent := c.Agents.Handle("agt")
	waiting, err := agent.Run(ctx, a13n.Text("[tool]"))
	waiting = must(t, waiting, err)
	if waiting.Status != "waiting" || resumes.Load() != 0 {
		t.Fatal("Run executed local tools")
	}
	var steps []a13n.RunStatus
	result, err := agent.RunTools(ctx, a13n.Text("[tool]"), a13n.ToolLoopOptions{
		Tools: map[string]a13n.ToolHandler{"local_review": func(_ context.Context, c a13n.PendingCall) (any, error) {
			if string(c.Arguments["n"]) != "9007199254740993" {
				t.Error("call data changed")
			}
			return nil, errors.New("local failure")
		}},
		OnApproval: func(context.Context, a13n.PendingCall) (a13n.Answer, error) { return a13n.Approve(), nil },
		OnStep:     func(_ context.Context, r *a13n.Run) { steps = append(steps, r.Status) },
	})
	result = must(t, result, err)
	if result.ID != "successor" || resumes.Load() != 1 || fmt.Sprint(steps) != "[waiting completed]" {
		t.Fatalf("wrong tool loop: %v %v", result, steps)
	}
}

func TestAsyncExecutionAndMCPUseIndependentEndpoints(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/api/v1/threads/thr/tool-executions/exec/respond":
			if !strings.Contains(string(data), `"status":"succeeded"`) || !strings.Contains(string(data), `"value":null`) {
				t.Errorf("wrong external body %s", data)
			}
			write(w, 200, `{"execution_id":"exec","status":"succeeded"}`)
		case "/api/v1/runs/run/mcp-inputs/mcp/response":
			if string(data) != `{"action":"accept","content":{"answer":9007199254740993}}` {
				t.Errorf("wrong MCP body: %s", data)
			}
			w.WriteHeader(204)
		default:
			write(w, 404, `{}`)
		}
	})
	ctx := context.Background()
	result, err := c.Threads.Handle("thr").ToolExecutions.Handle("exec").Succeed(ctx, nil)
	result = must(t, result, err)
	if result.ExecutionID != "exec" {
		t.Fatal("wrong execution ID")
	}
	if err = c.Runs.Handle("run").MCPInputs.Handle("mcp").Accept(ctx, map[string]any{"answer": json.Number("9007199254740993")}); err != nil {
		t.Fatal(err)
	}
}

func TestUploadMultipartUsesDeterministicKeyAndAssetAsInput(t *testing.T) {
	var uploads atomic.Int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/uploads":
			if r.Header.Get("Idempotency-Key") != "stable:upload" {
				t.Error("incorrect upload key")
			}
			part, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				write(w, 400, `{}`)
				return
			}
			first, err := part.NextPart()
			if err != nil {
				t.Error(err)
				write(w, 400, `{}`)
				return
			}
			body, _ := io.ReadAll(first)
			if first.FileName() != "notes.md" || first.Header.Get("Content-Type") != "text/markdown" || string(body) != "hello" {
				t.Error("bad upload part")
			}
			if uploads.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				write(w, 503, `{}`)
				return
			}
			write(w, 201, `{"upload_id":"upload"}`)
		case "/api/v1/assets":
			if r.Header.Get("Idempotency-Key") != "" {
				t.Error("unsupported asset key header")
			}
			data, _ := io.ReadAll(r.Body)
			if string(data) != `{"name":"notes.md","upload_id":"upload"}` {
				t.Errorf("wrong asset body %s", data)
			}
			write(w, 200, `{"id":"asset"}`)
		case "/api/v1/threads":
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), `{"asset_id":"asset","type":"asset"}`) {
				t.Errorf("asset input lost: %s", data)
			}
			write(w, 201, `{"thread":{"id":"thr"},"entry":{"id":"ent"}}`)
		default:
			write(w, 404, `{}`)
		}
	})
	ctx := context.Background()
	asset, err := c.Assets.Upload(ctx, a13n.UploadFile{Filename: "notes.md", Body: strings.NewReader("hello")}, a13n.WithIdempotencyKey("stable"))
	asset = must(t, asset, err)
	entry, err := c.Agents.Handle("agt").Submit(ctx, a13n.Input{a13n.TextPart("read the file"), asset})
	entry = must(t, entry, err)
	if entry.ThreadID() != "thr" || uploads.Load() != 2 {
		t.Fatal("upload did not replay safely")
	}
}

func TestOrdinalWindowAndHybridCatalog(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/runs/run/items":
			q := r.URL.Query()
			if q.Get("before") != "5" || q.Get("cursor") != "" {
				t.Errorf("wrong ordinal request: %v", q)
			}
			write(w, 200, `{"run":{"id":"run"},"items":[{"id":"item","ordinal":4,"content":{"text":"ok","citations":[]}}],"next_before":4,"complete":true,"view":"detailed"}`)
		case "/api/v1/model-catalog":
			write(w, 200, `{"items":[{"model_id":"m"}],"status":"ready"}`)
		default:
			write(w, 404, `{}`)
		}
	})
	ctx := context.Background()
	list, err := c.Runs.Handle("run").Items.Get(ctx, &a13n.RunItemsParams{Before: ptr(5)})
	list = must(t, list, err)
	before, _ := list.NextBefore.Get()
	msg, err := list.Items[0].TextMessage()
	msg = must(t, msg, err)
	if before != 4 || list.Items[0].Ordinal != 4 || msg.Text != "ok" {
		t.Fatal("incorrect ordinal window")
	}
	page, err := c.Models.Catalog.List(ctx, nil)
	page = must(t, page, err)
	if page.NextCursor != nil || len(page.Items) != 1 || page.Status == nil || *page.Status != "ready" {
		t.Fatalf("wrong hybrid page: %#v", page)
	}
}

func TestTwoStageUploadErrorExposesReusableLogicalKey(t *testing.T) {
	for _, stage := range []string{"upload", "asset"} {
		t.Run(stage, func(t *testing.T) {
			fail := atomic.Bool{}
			fail.Store(true)
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/uploads":
					if r.Header.Get("Idempotency-Key") != "logical:upload" {
						t.Errorf("upload key drifted: %s", r.Header.Get("Idempotency-Key"))
					}
					if stage == "upload" && fail.Swap(false) {
						write(w, 502, `gateway`)
						return
					}
					write(w, 200, `{"upload_id":"upl"}`)
				case "/api/v1/assets":
					if stage == "asset" && fail.Swap(false) {
						write(w, 502, `gateway`)
						return
					}
					write(w, 201, `{"id":"asset"}`)
				default:
					write(w, 404, `{}`)
				}
			}, a13n.WithMaxRetries(0))
			send := func(key string) (*a13n.Asset, error) {
				return c.Assets.Upload(context.Background(), a13n.UploadFile{Filename: "text.txt", Body: strings.NewReader("data")}, a13n.WithIdempotencyKey(key))
			}
			_, err := send("logical")
			var uncertain *a13n.UnknownOutcomeError
			if !errors.As(err, &uncertain) || uncertain.IdempotencyKey != "logical" {
				t.Fatalf("lost recoverable key: %v", err)
			}
			if stage == "asset" {
				var step *a13n.AssetUploadError
				if !errors.As(err, &step) || step.UploadID != "upl" || step.IdempotencyKey != "logical" {
					t.Fatalf("lost known upload: %v", err)
				}
			}
			asset, err := send(uncertain.IdempotencyKey)
			asset = must(t, asset, err)
			if asset.ID != "asset" {
				t.Fatal("recovery did not return asset")
			}
		})
	}
}

func TestCompactOrdinalTracksRunSummary(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("view") != "compact" {
			t.Error("missing compact view")
		}
		write(w, 200, `{"view":"compact","run":{"id":"run","output":{"text":"preview only","truncated":true}},"items":[{"ordinal":7,"text":{"text":"short","truncated":true}}],"complete":true,"next_after":null}`)
	})
	page, err := c.Runs.Handle("run").Items.Get(context.Background(), &a13n.RunItemsParams{View: ptr(a13n.ReadViewCompact)})
	page = must(t, page, err)
	if page.Run != nil || page.RunSummary == nil || page.RunSummary.Output.Text != "preview only" || page.Items[0].Text.Text != "short" {
		t.Fatalf("wrong compact model: %+v", page)
	}
}

func TestNativeHistoryAndRunOptionsPreserveOmissionAndNumbers(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		for _, token := range []string{`"message_history":[{"kind":"response","z":9007199254740993,"a":false}]`, `"allowed_hosts":[]`, `"extensions":{"owner":{"enabled":false,"max":9007199254740993}}`} {
			if !strings.Contains(string(body), token) {
				t.Errorf("lost ordered history or explicit value %s from %s", token, body)
			}
		}
		write(w, 201, `{"thread":{"id":"thr"},"entry":{"id":"ent"}}`)
	})
	native := a13n.MessageHistory{json.RawMessage(`{"kind":"response","z":9007199254740993,"a":false}`)}
	config := a13n.RunConfiguration{AllowedHosts: a13n.Some([]string{}), Extensions: ptr(map[string]a13n.JSONValue{"owner": json.RawMessage(`{"enabled":false,"max":9007199254740993}`)})}
	entry, err := c.Agents.Handle("agt").Submit(context.Background(), a13n.Text("hello"), a13n.WithNewThread(a13n.NewThread{MessageHistory: &native}), a13n.WithRunOptions(a13n.RunOptions{Configuration: a13n.Some(config)}))
	must(t, entry, err)
}
