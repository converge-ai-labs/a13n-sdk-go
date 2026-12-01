package a13n_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/converge-ai-labs/a13n-sdk-go"
)

func TestBlockedInboxStopsOnFirstRead(t *testing.T) {
	for _, method := range []string{"wait", "run", "stream"} {
		t.Run(method, func(t *testing.T) {
			var reads atomic.Int32
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/threads/thr/inbox":
					write(w, 201, `{"thread":{"id":"thr"},"entry":{"id":"ent"}}`)
				case "GET /api/v1/threads/thr/inbox/ent":
					reads.Add(1)
					write(w, 200, `{"id":"ent","status":"pending","blocked_by_run_id":"blocker","assigned_run_id":null}`)
				default:
					t.Errorf("unexpected follow-up: %s %s", r.Method, r.URL.Path)
					write(w, 404, `{}`)
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			agent := c.Agents.Handle("agt")
			var err error
			switch method {
			case "wait":
				_, err = c.Threads.Handle("thr").Inbox.Handle("ent").Wait(ctx)
			case "run":
				_, err = agent.Run(ctx, a13n.Text("next"), a13n.WithThread("thr"))
			case "stream":
				stream, openErr := agent.Stream(ctx, a13n.Text("next"), a13n.WithThread("thr"))
				stream = must(t, stream, openErr)
				defer stream.Close()
				_, err = stream.Result(ctx)
			}
			var blocked *a13n.InboxEntryError
			if !errors.As(err, &blocked) || reads.Load() != 1 || blocked.Run != nil || blocked.Entry.ID != "ent" || !strings.Contains(err.Error(), "blocker") {
				t.Fatalf("read count %d, error %v", reads.Load(), err)
			}
			if id, _ := blocked.Entry.BlockedByRunID.Get(); id != "blocker" {
				t.Fatalf("wrong blocker: %q", id)
			}
		})
	}
}

func TestSteerConflictPreservesReasonAndUsesInput(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/threads/thr/inbox" {
			t.Errorf("wrong submission route: %s %s", r.Method, r.URL.Path)
		}
		data, _ := io.ReadAll(r.Body)
		body := decode[map[string]any](t, data)
		if body["input"] == nil || body["payload"] != nil || body["delivery"] != "steer" {
			t.Errorf("unexpected steer body: %s", data)
		}
		write(w, 409, `{"error":{"code":"conflict","message":"incompatible steer","details":{"kind":"run","id":"active","reason":"steer_incompatible"}}}`)
	})
	_, err := c.Agents.Handle("agt").Run(context.Background(), a13n.Text("steer"), a13n.WithThread("thr"), a13n.WithDelivery(a13n.Delivery("steer")))
	var status *a13n.APIStatusError
	if !errors.Is(err, a13n.ErrConflict) || !errors.As(err, &status) || status.StatusCode != 409 || status.Reason != "steer_incompatible" || string(status.Details["id"]) != `"active"` || !strings.Contains(err.Error(), "steer_incompatible") {
		t.Fatalf("lost conflict evidence: %v", err)
	}
}

func TestOpenAPIRateLimitedRetryAndReplayStatus(t *testing.T) {
	var calls atomic.Int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/threads/thr/inbox" || r.Header.Get("Idempotency-Key") != "stable" {
			t.Errorf("retry changed intent: %s", r.URL.Path)
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			write(w, 429, `{"error":{"code":"rate_limited"}}`)
			return
		}
		write(w, 200, `{"thread":{"id":"thr"},"entry":{"id":"ent"}}`)
	})
	entry, err := c.Agents.Handle("agt").Submit(context.Background(), a13n.Text("next"), a13n.WithThread("thr"), a13n.WithIdempotencyKey("stable"))
	if err != nil || entry.ID() != "ent" || calls.Load() != 2 {
		t.Fatalf("expected a safe retry and HTTP 200 replay: %v (%d calls)", err, calls.Load())
	}
}

func TestDisplayPatchDecodesOnThreadAndSessionStreams(t *testing.T) {
	for _, serviceStream := range []string{"sessions", "threads"} {
		t.Run(serviceStream, func(t *testing.T) {
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if serviceStream == "sessions" {
					_, _ = io.WriteString(w, "event: items\ndata: {\"first\":1,\"items\":[],\"complete\":false,\"run_id\":\"run\",\"thread_id\":\"thr\"}\n\n")
					_, _ = io.WriteString(w, "event: delta\ndata: {\"run_id\":\"run\",\"thread_id\":\"thr\",\"attempt\":1,\"sequence\":1,\"item\":null,\"event\":{\"type\":\"CUSTOM\",\"name\":\"a13n.stream.fragment\",\"value\":{\"id\":\"f\",\"index\":1,\"count\":2,\"data\":\"trailing fragment\"}}}\n\n")
				} else {
					_, _ = io.WriteString(w, "id: 1-1\n")
				}
				_, _ = io.WriteString(w, "event: delta\ndata: {\"run_id\":\"run\",\"thread_id\":\"thr\",\"attempt\":1,\"sequence\":1,\"event\":{\"type\":\"CUSTOM\"},\"item\":{\"changes\":[{\"op\":\"create\",\"item\":{\"id\":\"itm\",\"state\":\"waiting\",\"content\":{\"text\":\"hi\"}}}]}}\n\n")
			})
			ctx := context.Background()
			items := map[string]a13n.Item{}
			if serviceStream == "sessions" {
				s, err := c.Sessions.Handle("ses").Stream(ctx)
				s = must(t, s, err)
				for frame, err := range s.Events() {
					if err != nil {
						t.Fatal(err)
					}
					if delta, ok := frame.(*a13n.SessionDeltaFrame); ok {
						if delta.Item == nil && delta.AGUI != nil {
							t.Fatal("orphan fragment produced a typed event")
						}
						applyPatch(t, items, delta.Item)
					}
				}
			} else {
				s, err := c.Threads.Handle("thr").Stream(ctx, nil)
				s = must(t, s, err)
				for frame, err := range s.Events() {
					if err != nil {
						t.Fatal(err)
					}
					if delta, ok := frame.(a13n.DeltaFrame); ok {
						applyPatch(t, items, delta.Item)
					}
				}
			}
			if item := items["itm"]; item.State != a13n.ItemStateWaiting || string(item.Content["text"]) != `"hi"` {
				t.Fatalf("patch not decoded or applied: %+v", item)
			}
		})
	}
}
