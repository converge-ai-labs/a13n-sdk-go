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

	"github.com/coder/websocket"
	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func TestSessionFramesCitationsFragmentsAndReconnect(t *testing.T) {
	var connects atomic.Int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Last-Event-ID") != "" || r.URL.RawQuery != "" {
			t.Errorf("session requested cursor: %v", r.URL)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		request := connects.Add(1)
		_, _ = io.WriteString(w, "event: thread\ndata: {\"thread\":{\"id\":\"thr\"},\"entries\":[],\"current_run\":null,\"last_run\":null}\n\n")
		if request > 1 {
			return
		}
		for event, data := range map[string]string{"items": `{"run_id":"run","thread_id":"thr","first":0,"items":[],"complete":false,"continuation":null}`, "gap": `{"run_id":"run","thread_id":"thr"}`, "app_ready": `{"run_id":"run","thread_id":"thr","apps":[]}`, "schedule": `{"session_id":"ses","schedule_id":"sch","configuration":{},"progress":{}}`, "occurrence": `{"session_id":"ses","schedule_id":"sch","occurrence":{"id":"occ"}}`, "interactions": `{"thread_id":"thr","requests":[]}`} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		}
		original := `{"type":"CUSTOM","name":"a13n.text_citations","value":{"event":{"message_id":"m","replace":true,"citations":[{"sources":[{"kind":"web","url":"https://example.com/"}]}]}}}`
		for i, fragment := range []string{original[:35], original[35:]} {
			event, _ := json.Marshal(map[string]any{"thread_id": "thr", "run_id": "run", "attempt": 1, "sequence": i + 1, "item": nil, "event": map[string]any{"type": "CUSTOM", "name": "a13n.stream.fragment", "value": map[string]any{"id": "fragment", "index": i, "count": 2, "data": fragment}}})
			_, _ = fmt.Fprintf(w, "event: delta\ndata: %s\n\n", event)
		}
		_, _ = io.WriteString(w, "event: delta\ndata: {\"run_id\":\"run\",\"thread_id\":\"thr\",\"attempt\":1,\"sequence\":3,\"item\":null,\"event\":{\"type\":\"FUTURE_EVENT\"}}\n\n")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	seen := map[string]int{}
	citations := false
	unknown := false
	for frame, err := range c.Sessions.Handle("ses").StreamWithReconnect(ctx, 1) {
		if err != nil {
			t.Fatal(err)
		}
		seen[frame.EventType()]++
		if delta, ok := frame.(*a13n.SessionDeltaFrame); ok {
			switch e := delta.AGUI.(type) {
			case *a13n.TextCitationsEvent:
				citations = e.MessageID == "m" && e.Replace && len(e.Citations) == 1
			case *a13n.UnknownEvent:
				unknown = e.EventType() == "FUTURE_EVENT"
			}
		}
	}
	if !citations || !unknown || seen["snapshot_reset"] != 1 || seen["thread"] != 2 || len(seen) != 9 {
		t.Fatalf("frames=%v citations=%v unknown=%v", seen, citations, unknown)
	}
}

func TestRunStreamPreviewBreakPreservesResult(t *testing.T) {
	release := make(chan struct{})
	peerClosed := make(chan struct{})
	var stopped atomic.Bool
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/threads":
			write(w, 201, `{"thread":{"id":"thr"},"entry":{"id":"ent"}}`)
		case "/api/v1/threads/thr/inbox/ent":
			write(w, 200, `{"id":"ent","status":"consumed","assigned_run_id":"run"}`)
		case "/api/v1/runs/run":
			if r.Method == "POST" {
				stopped.Store(true)
			}
			select {
			case <-release:
				write(w, 200, `{"id":"run","status":"completed","output":"hello world"}`)
			default:
				write(w, 200, `{"id":"run","status":"running"}`)
			}
		case "/api/v1/threads/thr/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			for i, event := range []string{`{"type":"TEXT_MESSAGE_START","messageId":"m","role":"assistant"}`, `{"type":"TEXT_MESSAGE_CONTENT","messageId":"m","delta":"hello"}`} {
				_, _ = fmt.Fprintf(w, "id: 1-%d\nevent: delta\ndata: {\"run_id\":\"run\",\"attempt\":1,\"sequence\":%d,\"item\":null,\"event\":%s}\n\n", i+1, i+1, event)
			}
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(peerClosed)
		default:
			write(w, 404, `{}`)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := c.Agents.Handle("agt").Stream(ctx, a13n.Text("hello"))
	result = must(t, result, err)
	defer result.Close()
	var text string
	for chunk, err := range result.TextStream() {
		if err != nil {
			t.Fatal(err)
		}
		text += chunk
		break
	}
	if text != "hello" {
		t.Fatal(text)
	}
	select {
	case <-peerClosed:
	case <-ctx.Done():
		t.Fatal("break did not close the SSE response")
	}
	close(release)
	run, err := result.Result(ctx)
	run = must(t, run, err)
	final, ok := run.Text()
	if !ok || final != "hello world" || stopped.Load() {
		t.Fatal("authoritative result did not survive preview close")
	}
}

func TestRealtimeSubprotocolPCMCommandsAndHTTPSealFallback(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/realtime/sessions":
			write(w, 201, `{"run_id":"run","ticket":"ticket-secret","websocket_path":"/api/v1/workspaces/ws/realtime","subprotocol":"a13n.realtime.v1"}`)
		case "/api/v1/workspaces/ws/realtime":
			if strings.ReplaceAll(r.Header.Get("Sec-WebSocket-Protocol"), " ", "") != "a13n.realtime.v1,ticket-secret" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("wrong WebSocket admission")
			}
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"a13n.realtime.v1"}})
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.CloseNow()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err = conn.Write(ctx, websocket.MessageBinary, []byte{1, 2, 3, 4}); err != nil {
				t.Error(err)
				return
			}
			for _, expect := range []string{`{"type":"input","text":"hello"}`, `{"type":"interrupt","played_bytes":2}`, `{"type":"stop"}`} {
				kind, cmd, err := conn.Read(ctx)
				if err != nil || kind != websocket.MessageText || string(cmd) != expect {
					t.Errorf("wrong command %v %s (%v)", kind, cmd, err)
					return
				}
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
		case "/api/v1/runs/run":
			write(w, 200, `{"id":"run","status":"completed","output":"ok"}`)
		default:
			write(w, 404, `{}`)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticket, err := c.Realtime.CreateSession(ctx, a13n.RealtimeSessionCreate{AgentID: "agt"})
	ticket = must(t, ticket, err)
	socket, err := c.Realtime.Connect(ctx, ticket)
	socket = must(t, socket, err)
	defer socket.Close()
	frame, err := socket.Receive(ctx)
	frame = must(t, frame, err)
	if frame.Type != a13n.RealtimeAudio || len(frame.PCM16LE) != 4 {
		t.Fatal(frame)
	}
	for _, err := range []error{socket.Input(ctx, "hello"), socket.Interrupt(ctx, 2), socket.Stop(ctx)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = socket.Receive(ctx); err != io.EOF {
		t.Fatalf("expected lost seal: %v", err)
	}
	run, err := socket.Result(ctx)
	run = must(t, run, err)
	if run.Status != "completed" || strings.Contains(fmt.Sprintf("%#v", ticket), "ticket-secret") {
		t.Fatal("invalid fallback or ticket redaction")
	}
}

func TestSessionReconnectHonorsRetryAfter(t *testing.T) {
	var calls atomic.Int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "2")
		write(w, 429, `{"error":{"code":"rate_limited"}}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	for _, err := range c.Sessions.Handle("ses").StreamWithReconnect(ctx, 3) {
		if !errors.Is(err, a13n.ErrRateLimited) || ctx.Err() != nil {
			t.Fatalf("expected original rate limit before caller deadline: %v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("reconnected before Retry-After: %d", calls.Load())
	}
}

func TestSessionRejectsMalformedKnownFrame(t *testing.T) {
	for _, body := range []string{"null", "{}"} {
		t.Run(body, func(t *testing.T) {
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: gap\ndata: %s\n\n", body)
			})
			stream, err := c.Sessions.Handle("ses").Stream(context.Background())
			stream = must(t, stream, err)
			rejected := false
			for frame, err := range stream.Events() {
				if frame != nil || err == nil {
					t.Fatalf("accepted invalid frame: %v", frame)
				}
				rejected = true
			}
			if !rejected {
				t.Fatal("malformed frame silently dropped")
			}
		})
	}
}

func TestRealtimeRefusalRetainsAPIError(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		write(w, 403, `{"error":{"code":"forbidden","request_id":"req","details":{"reason":"ticket_scope"}}}`)
	})
	_, err := c.Realtime.Connect(context.Background(), &a13n.RealtimeSessionTicket{Ticket: "test-ticket", RunID: "run", Subprotocol: "a13n.realtime.v1", WebsocketPath: "/api/v1/workspaces/ws/realtime"})
	var status *a13n.APIStatusError
	if !errors.As(err, &status) || status.Code != "forbidden" || status.Reason != "ticket_scope" || status.RequestID != "req" {
		t.Fatalf("refusal evidence was lost: %v", err)
	}
}

func TestSessionContinuesAnIncompleteCustomEventFromSnapshot(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		first := `{"type":"CUSTOM","name":"a13n.text_citations",`
		rest := `"value":{"event":{"message_id":"m","citations":[]}}}`
		_, _ = fmt.Fprintf(w, `event: items
data: {"thread_id":"thr","run_id":"run","first":0,"items":[],"complete":false,"continuation":{"run_id":"run","fragments":{"pending":{"f":{"count":2,"parts":[%q]}}}}}

event: delta
data: {"run_id":"run","thread_id":"thr","attempt":1,"sequence":2,"item":null,"event":{"type":"CUSTOM","name":"a13n.stream.fragment","value":{"id":"f","index":1,"count":2,"data":%q}}}

`, first, rest)
	})
	stream, err := c.Sessions.Handle("ses").Stream(context.Background())
	stream = must(t, stream, err)
	seen := false
	for frame, err := range stream.Events() {
		if err != nil {
			t.Fatal(err)
		}
		if delta, ok := frame.(*a13n.SessionDeltaFrame); ok {
			citation, ok := delta.AGUI.(*a13n.TextCitationsEvent)
			seen = ok && citation.MessageID == "m"
		}
	}
	if !seen {
		t.Fatal("fragment continuation did not produce its complete event")
	}
}
