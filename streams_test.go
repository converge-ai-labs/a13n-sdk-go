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
		for event, data := range map[string]string{"items": `{"run_id":"run","thread_id":"thr","first":0,"items":[],"complete":false}`, "gap": `{"run_id":"run","thread_id":"thr"}`, "app_ready": `{"run_id":"run","thread_id":"thr","apps":[]}`, "schedule": `{"session_id":"ses","schedule_id":"sch","configuration":{},"progress":{}}`, "occurrence": `{"session_id":"ses","schedule_id":"sch","occurrence":{"id":"occ","status":"submitted"}}`, "interactions": `{"thread_id":"thr","requests":[]}`} {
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

func TestSessionStreamWideIntegerFields(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: thread\ndata: "+`{"thread":{"id":"thr"},"entries":[],"last_run":null,"current_run":{"id":"run","environment_mounts":[{"environment_id":"env","name":"workspace","session_configuration":{"lifecycle":{"idle_timeout_ms":2592000000,"max_lifetime_ms":18446744073709551615},"isolation":{"mode":"vm","memory_mib":4294967295}}}]}}`+"\n\n")
	})
	stream, err := c.Sessions.Handle("ses").Stream(context.Background())
	stream = must(t, stream, err)
	count := 0
	for frame, err := range stream.Events() {
		if err != nil {
			t.Fatal(err)
		}
		count++
		thread, ok := frame.(*a13n.SessionThreadFrame)
		if !ok {
			t.Fatalf("got frame %T, want thread", frame)
		}
		run, ok := thread.CurrentRun.Get()
		if !ok || len(run.EnvironmentMounts) != 1 || run.EnvironmentMounts[0].SessionConfiguration == nil {
			t.Fatalf("missing mounted Session configuration: %+v", run)
		}
		configuration := run.EnvironmentMounts[0].SessionConfiguration
		lifecycle, ok := configuration.Lifecycle.Get()
		lifetime, hasLifetime := lifecycle.MaxLifetimeMs.Get()
		if !ok || lifecycle.IdleTimeoutMs != uint64(2592000000) || !hasLifetime || lifetime != uint64(1<<64-1) {
			t.Fatalf("invalid lifecycle policy: %+v", lifecycle)
		}
		isolation, ok := configuration.Isolation.Get()
		if !ok {
			t.Fatal("missing VM isolation")
		}
		vm, err := isolation.AsVMIsolation()
		if err != nil || vm.MemoryMib != uint32(1<<32-1) {
			t.Fatalf("invalid VM isolation: %+v, %v", vm, err)
		}
	}
	if count != 1 {
		t.Fatalf("got %d frames, want 1", count)
	}
}

func TestSessionOccurrenceStatus(t *testing.T) {
	for _, tc := range []struct {
		name, statusField string
		wantStatus        string
	}{
		{name: "unknown nonempty status", statusField: `,"status":"deferred"`, wantStatus: "deferred"},
		{name: "missing status"},
		{name: "empty status", statusField: `,"status":""`},
		{name: "non-string status", statusField: `,"status":123`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: occurrence\ndata: {\"session_id\":\"ses\",\"schedule_id\":\"sch\",\"occurrence\":{\"id\":\"occ\"%s}}\n\n", tc.statusField)
				_, _ = io.WriteString(w, "event: gap\ndata: {\"run_id\":\"run\",\"thread_id\":\"thr\"}\n\n")
			})
			stream, err := c.Sessions.Handle("ses").Stream(context.Background())
			stream = must(t, stream, err)
			count := 0
			for frame, err := range stream.Events() {
				count++
				if tc.wantStatus == "" {
					if frame != nil || !errors.Is(err, a13n.ErrProtocol) {
						t.Fatalf("got frame %v, error %v; want ErrProtocol", frame, err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				switch count {
				case 1:
					occurrence, ok := frame.(*a13n.SessionOccurrenceFrame)
					if !ok || occurrence.Occurrence.ID != "occ" || string(occurrence.Occurrence.Status) != tc.wantStatus {
						t.Fatalf("did not preserve occurrence status: %+v", frame)
					}
				case 2:
					if _, ok := frame.(*a13n.SessionGapFrame); !ok {
						t.Fatalf("expected subsequent gap frame, got %+v", frame)
					}
				}
			}
			wantCount := 1
			if tc.wantStatus != "" {
				wantCount = 2
			}
			if count != wantCount {
				t.Fatalf("got %d stream results, want %d", count, wantCount)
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

const clearedOverlay = `{"revision":2,"target":null,"items":[],"virtual_cursor":null,"ttl_ms":null}`
const populatedOverlay = `{"revision":3,"target":{"mount":"workspace","target_id":"desktop","share_epoch":7},"virtual_cursor":{"x":80,"y":70,"action":"move"},"ttl_ms":0,"items":[` +
	`{"kind":"point","id":"p","label":null,"tone":"accent","x":10,"y":11},` +
	`{"kind":"label","id":"l","label":null,"tone":"info","x":20,"y":21,"text":"Look"},` +
	`{"kind":"box","id":"b","label":"Area","tone":"warning","x":30,"y":31,"width":32,"height":33},` +
	`{"kind":"ellipse","id":"e","label":null,"tone":"success","x":40,"y":41,"width":42,"height":43},` +
	`{"kind":"arrow","id":"a","label":null,"tone":"accent","x1":50,"y1":51,"x2":52,"y2":53}]}`

func TestRealtimeDesktopOverlay(t *testing.T) {
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"a13n.realtime.v1"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		for _, raw := range []string{clearedOverlay, populatedOverlay, "null"} {
			if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"desktop_overlay","snapshot":`+raw+`}`)); err != nil {
				t.Error(err)
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	socket, err := c.Realtime.Connect(ctx, &a13n.RealtimeSessionTicket{Ticket: "test-ticket", RunID: "run", Subprotocol: "a13n.realtime.v1", WebsocketPath: "/api/v1/workspaces/ws/realtime"})
	socket = must(t, socket, err)
	defer socket.Close()
	clear, err := socket.Receive(ctx)
	clear = must(t, clear, err)
	if clear.Type != a13n.RealtimeDesktopOverlay || clear.DesktopOverlay == nil || clear.DesktopOverlay.Type != a13n.DesktopOverlayFrameTypeDesktopOverlay {
		t.Fatalf("missing desktop overlay: %+v", clear)
	}
	snapshot := clear.DesktopOverlay.Snapshot
	if snapshot.Revision != 2 || snapshot.Items == nil || len(snapshot.Items) != 0 || snapshot.Target != nil || snapshot.VirtualCursor != nil || snapshot.TTLMs != nil {
		t.Fatalf("invalid cleared desktop overlay: %+v", snapshot)
	}
	frame, err := socket.Receive(ctx)
	frame = must(t, frame, err)
	if frame.Type != a13n.RealtimeDesktopOverlay || frame.DesktopOverlay == nil {
		t.Fatalf("missing desktop overlay: %+v", frame)
	}
	snapshot = frame.DesktopOverlay.Snapshot
	if snapshot.Revision != 3 || snapshot.Target == nil || snapshot.Target.ShareEpoch != 7 || snapshot.VirtualCursor == nil || snapshot.VirtualCursor.X != 80 || snapshot.TTLMs == nil || *snapshot.TTLMs != 0 || len(snapshot.Items) != 5 {
		t.Fatalf("invalid populated snapshot: %+v", snapshot)
	}
	for i, item := range snapshot.Items {
		value, err := item.ValueByDiscriminator()
		if err != nil {
			t.Fatal(err)
		}
		tag, err := item.Discriminator()
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"point", "label", "box", "ellipse", "arrow"}[i]
		if tag != want {
			t.Fatalf("item %d discriminator: got %s, want %s", i, tag, want)
		}
		switch typed := value.(type) {
		case a13n.OverlayPoint:
			if want != "point" || typed.X != 10 || !typed.Label.IsNull() {
				t.Fatal(typed)
			}
		case a13n.OverlayLabel:
			if want != "label" || typed.Text != "Look" {
				t.Fatal(typed)
			}
		case a13n.OverlayShape:
			if string(typed.Kind) != want || typed.Width == 0 || typed.Height == 0 {
				t.Fatal(typed)
			}
			var roundtrip a13n.OverlayItem
			if err := roundtrip.FromOverlayShape(typed); err != nil {
				t.Fatal(err)
			}
			got, err := roundtrip.Discriminator()
			if err != nil || got != want {
				t.Fatalf("round-trip shape got %s, %v, want %s", got, err, want)
			}
		case a13n.OverlayArrow:
			if want != "arrow" || typed.X2 != 52 {
				t.Fatal(typed)
			}
		default:
			t.Fatalf("unexpected item %T", value)
		}
	}
	if _, err := socket.Receive(ctx); !errors.Is(err, a13n.ErrProtocol) {
		t.Fatalf("accepted null desktop overlay snapshot: %v", err)
	}
}

func TestSessionAndThreadOverlayCustomEvent(t *testing.T) {
	ctx := context.Background()
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "/threads/") {
			_, _ = io.WriteString(w, "id: cursor-overlay\n")
		}
		_, _ = fmt.Fprintf(w, "event: delta\ndata: %s\n\n", `{"run_id":"run","thread_id":"thr","attempt":1,"sequence":2,"item":null,"event":{"type":"CUSTOM","name":"a13n.desktop.overlay","value":{"event":{"payload":`+populatedOverlay+`}}}}`)
	})
	check := func(event a13n.AGUIEvent) {
		t.Helper()
		custom, ok := event.(*a13n.CustomEvent)
		if !ok || custom.Name != "a13n.desktop.overlay" {
			t.Fatalf("unexpected event: %+v", event)
		}
		var envelope struct {
			Event struct{ Payload a13n.DesktopOverlaySnapshot }
		}
		if err := json.Unmarshal(custom.Value, &envelope); err != nil || envelope.Event.Payload.Revision != 3 || len(envelope.Event.Payload.Items) != 5 {
			t.Fatalf("overlay custom payload: %+v (%v)", envelope, err)
		}
	}
	session, err := c.Sessions.Handle("ses").Stream(ctx)
	session = must(t, session, err)
	count := 0
	for frame, err := range session.Events() {
		delta, ok := must(t, frame, err).(*a13n.SessionDeltaFrame)
		if !ok || delta.Item != nil {
			t.Fatalf("expected a transient Session delta, got %+v", frame)
		}
		check(delta.AGUI)
		count++
	}
	thread, err := c.Threads.Handle("thr").Stream(ctx, nil)
	thread = must(t, thread, err)
	for frame, err := range thread.Events() {
		delta, ok := must(t, frame, err).(a13n.DeltaFrame)
		if !ok || delta.Item != nil || delta.Cursor() != "cursor-overlay" {
			t.Fatalf("expected a cursor-bearing transient Thread delta, got %+v", frame)
		}
		event, err := delta.AGUI()
		check(must(t, event, err))
		count++
	}
	if count != 2 {
		t.Fatalf("got %d custom events, want both streams", count)
	}
}
