package a13n

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"time"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire/sessionstream"
)

// SessionFrame is one native Session snapshot or live update. The generated
// sessionstream package owns its complete schema graph. Frames have no cursor.
type SessionThread = sessionstream.ThreadView
type SessionRun = sessionstream.RunView
type SessionItem = sessionstream.Item

type SessionFrame interface {
	EventType() string
	RawJSON() []byte
	sessionFrame()
}

type sessionFrameData struct{ raw []byte }

func (f sessionFrameData) RawJSON() []byte { return bytes.Clone(f.raw) }
func (sessionFrameData) sessionFrame()     {}

type SessionThreadFrame struct {
	sessionFrameData
	sessionstream.ThreadState
}
type SessionItemsFrame struct {
	sessionFrameData
	sessionstream.RunSnapshot
}
type SessionDeltaFrame struct {
	sessionFrameData
	ThreadID string                     `json:"thread_id"`
	RunID    string                     `json:"run_id"`
	Attempt  int                        `json:"attempt"`
	Sequence int                        `json:"sequence"`
	Event    map[string]json.RawMessage `json:"event"`
	Item     *ItemPatch                 `json:"item"`
	AGUI     AGUIEvent                  `json:"-"`
}
type SessionGapFrame struct {
	sessionFrameData
	sessionstream.Gap
}

type SessionScheduleFrame struct {
	sessionFrameData
	sessionstream.ScheduleEvent
}
type SessionOccurrenceFrame struct {
	sessionFrameData
	sessionstream.OccurrenceEvent
}

type SessionAppReadyFrame struct {
	sessionFrameData
	sessionstream.AppReady
}

type SessionInteractionsFrame struct {
	sessionFrameData
	sessionstream.PendingInteractions
}

func (SessionInteractionsFrame) EventType() string { return "interactions" }

func (SessionAppReadyFrame) EventType() string { return "app_ready" }

func (SessionScheduleFrame) EventType() string   { return "schedule" }
func (SessionOccurrenceFrame) EventType() string { return "occurrence" }

func (SessionThreadFrame) EventType() string { return "thread" }
func (SessionItemsFrame) EventType() string  { return "items" }
func (SessionDeltaFrame) EventType() string  { return "delta" }
func (SessionGapFrame) EventType() string    { return "gap" }

// SessionStream carries one connection's fresh snapshot followed by live frames.
type SessionStream struct {
	source    *eventSource
	fragments map[string]*eventAssembler
}

func (r SessionHandle) Stream(ctx context.Context, opts ...RequestOption) (*SessionStream, error) {
	body, err := r.openStream(ctx, opts...)
	if err != nil {
		return nil, err
	}
	source, err := newEventSource(ctx, body, 0)
	if err != nil {
		return nil, err
	}
	return &SessionStream{source: source, fragments: make(map[string]*eventAssembler)}, nil
}
func (s *SessionStream) Close() error                           { return s.source.Close() }
func (s *SessionStream) Events() iter.Seq2[SessionFrame, error] { return frames(s.next, s.Close) }
func (s *SessionStream) next() (SessionFrame, error) {
	if !s.source.readMu.TryLock() {
		return nil, errors.New("a13n: stream supports one reader")
	}
	defer s.source.readMu.Unlock()
	for {
		event, err := s.source.next()
		if err != nil {
			if err == io.EOF && len(s.fragments) > 0 {
				return nil, errTruncatedSSE
			}
			return nil, err
		}
		frame, err := parseSessionFrame(event)
		if err != nil {
			return nil, err
		}
		if frame == nil {
			continue
		}
		switch f := frame.(type) {
		case *SessionItemsFrame:
			delete(s.fragments, f.RunID)
		case *SessionGapFrame:
			delete(s.fragments, f.RunID)
		case *SessionDeltaFrame:
			a := s.fragments[f.RunID]
			if a == nil {
				a = &eventAssembler{}
			}
			f.AGUI, err = a.read(f.Event, true)
			if err != nil {
				return nil, err
			}
			if a.pending() {
				s.fragments[f.RunID] = a
			} else {
				delete(s.fragments, f.RunID)
			}
		}
		return frame, nil
	}
}

// SessionSnapshotReset means a reconnection starts a new Session snapshot.
// Discard the previous provisional display before consuming more frames.
type SessionSnapshotReset struct{ sessionFrameData }

func (SessionSnapshotReset) EventType() string { return "snapshot_reset" }

// StreamWithReconnect yields a reset before each new connection. Session SSE
// has no resume cursor, so deltas across a disconnect are not continuous.
func (r SessionHandle) StreamWithReconnect(ctx context.Context, maxReconnects int, opts ...RequestOption) iter.Seq2[SessionFrame, error] {
	return func(yield func(SessionFrame, error) bool) {
		for attempt, failures := 0, 0; ; attempt++ {
			started := time.Now()
			s, err := r.Stream(ctx, appendRequestOption(opts, noRetry())...)
			if err == nil {
				if attempt > 0 && !yield(SessionSnapshotReset{}, nil) {
					s.Close()
					return
				}
				for {
					frame, nextErr := s.next()
					if nextErr != nil {
						err = nextErr
						break
					}
					if !yield(frame, nil) {
						s.Close()
						return
					}
				}
				s.Close()
			}
			var status *APIStatusError
			refusal := errors.As(err, &status) && status.StatusCode >= 400 && status.StatusCode < 500 && status.StatusCode != 429
			retry := !refusal && (!errors.Is(err, ErrProtocol) || errors.Is(err, errTruncatedSSE))
			if !retry || attempt >= maxReconnects || ctx.Err() != nil {
				if err != io.EOF {
					yield(nil, err)
				}
				return
			}
			if time.Since(started) >= 30*time.Second {
				failures = 0
			}
			backoff := min(30*time.Second, 500*time.Millisecond<<min(failures, 6))
			delay := rand.N(backoff)
			failures++
			if status != nil && (status.StatusCode == 429 || status.StatusCode == 503) {
				if advised, ok := retryAfter(status.retryAfter); ok {
					if !canWaitForRetryAfter(ctx, advised) {
						yield(nil, err)
						return
					}
					delay = advised
				}
			}
			if err = sleep(ctx, delay); err != nil {
				yield(nil, err)
				return
			}
		}
	}
}

func parseSessionFrame(event sseEvent) (SessionFrame, error) {
	// Unknown names are ignored before interpreting their payload or SSE ID.
	var target any
	meta := sessionFrameData{raw: event.data}
	switch event.event {
	case "thread":
		target = &SessionThreadFrame{sessionFrameData: meta}
	case "items":
		target = &SessionItemsFrame{sessionFrameData: meta}
	case "delta":
		target = &SessionDeltaFrame{sessionFrameData: meta}
	case "schedule":
		target = &SessionScheduleFrame{sessionFrameData: meta}
	case "occurrence":
		target = &SessionOccurrenceFrame{sessionFrameData: meta}
	case "app_ready":
		target = &SessionAppReadyFrame{sessionFrameData: meta}
	case "interactions":
		target = &SessionInteractionsFrame{sessionFrameData: meta}
	case "gap":
		target = &SessionGapFrame{sessionFrameData: meta}
	default:
		return nil, nil
	}
	invalid := func() (SessionFrame, error) { return nil, fmt.Errorf("%w: malformed Session frame", ErrProtocol) }
	var fields map[string]json.RawMessage
	if event.hasID || json.Unmarshal(event.data, &fields) != nil || fields == nil || decodeJSON(event.data, target) != nil {
		return invalid()
	}
	var required []string
	var valid bool
	switch f := target.(type) {
	case *SessionThreadFrame:
		required = []string{"current_run", "last_run", "entries"}
		valid = f.Thread.ID != "" && f.Entries != nil
	case *SessionItemsFrame:
		required = []string{"first", "items", "complete"}
		valid = f.ThreadID != "" && f.RunID != "" && f.Items != nil
	case *SessionDeltaFrame:
		required = []string{"attempt", "sequence", "event", "item"}
		kind, _ := rawString(f.Event, "type")
		valid = f.ThreadID != "" && f.RunID != "" && kind != ""
	case *SessionGapFrame:
		valid = f.ThreadID != "" && f.RunID != ""
	case *SessionAppReadyFrame:
		valid = f.ThreadID != "" && f.RunID != "" && f.Apps != nil
	case *SessionInteractionsFrame:
		valid = f.ThreadID != "" && f.Requests != nil
	case *SessionScheduleFrame:
		required = []string{"configuration", "progress"}
		valid = f.SessionID != "" && f.ScheduleID != ""
	case *SessionOccurrenceFrame:
		valid = f.SessionID != "" && f.ScheduleID != "" && f.Occurrence.ID != ""
	}
	for _, k := range required {
		if _, ok := fields[k]; !ok {
			return invalid()
		}
	}
	if !valid {
		return invalid()
	}
	return target.(SessionFrame), nil
}

// TextMessage decodes the text and annotations on an item in this snapshot.
func (f *SessionItemsFrame) TextMessage(index int) (TextMessage, error) {
	if index < 0 || index >= len(f.Items) {
		return TextMessage{}, errors.New("a13n: display item index is out of range")
	}
	return textMessage(f.Items[index].Content)
}
