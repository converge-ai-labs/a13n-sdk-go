package a13n

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"mime"
	"sync"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire/sessionstream"
)

// ThreadFrame is an event from a persistent Thread stream. A cursor is set
// only on retained deltas and boundaries.
type ThreadFrame interface {
	EventType() string
	Cursor() string
	threadFrame()
}
type frameMeta struct{ event, cursor string }

func (f frameMeta) EventType() string { return f.event }
func (f frameMeta) Cursor() string    { return f.cursor }
func (frameMeta) threadFrame()        {}

type ItemRef = sessionstream.ItemRef

type BoundaryFrame struct {
	frameMeta
	RunID    string `json:"run_id"`
	Attempt  int    `json:"attempt"`
	Sequence int    `json:"sequence"`
}
type DeltaFrame struct {
	BoundaryFrame
	Event map[string]json.RawMessage `json:"event"`
	Item  *ItemRef                   `json:"item"`
}

// AGUI decodes the framed raw Event once it is complete.
func (f DeltaFrame) AGUI() (AGUIEvent, error) { return parseEvent(f.Event) }

type ChangedFrame struct {
	frameMeta
	Version int `json:"version"`
}
type GapFrame struct {
	frameMeta
	RunID    string  `json:"run_id"`
	Position *string `json:"position"`
}
type ResetFrame struct {
	frameMeta
	RunID string `json:"run_id"`
}

// ThreadStream reads the Thread protocol. Clients can reopen with their own
// last applied cursor or use Sessions.Handle(id).Stream for fresh snapshots.
type ThreadStream struct{ source *eventSource }

func newEventSource(ctx context.Context, body *BinaryBody, maxFrame int) (*eventSource, error) {
	kind, _, _ := mime.ParseMediaType(body.ContentType)
	if kind != "text/event-stream" {
		body.Close()
		return nil, &UnexpectedResponseError{StatusCode: 200, Problem: "expected text/event-stream"}
	}
	return &eventSource{ctx: ctx, body: body, parser: sseParser{reader: bufio.NewReader(body), limit: maxFrame, first: true}}, nil
}

type eventSource struct {
	ctx       context.Context
	body      *BinaryBody
	parser    sseParser
	readMu    sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

func (s *eventSource) next() (sseEvent, error) {
	if err := s.ctx.Err(); err != nil {
		return sseEvent{}, err
	}
	frame, err := s.parser.nextEvent()
	if stopped := s.ctx.Err(); stopped != nil {
		return sseEvent{}, stopped
	}
	return frame, err
}
func (s *eventSource) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.body.Close() })
	return s.closeErr
}

func (t ThreadHandle) Stream(ctx context.Context, params *ThreadStreamParams, opts ...RequestOption) (*ThreadStream, error) {
	body, err := t.openStream(ctx, params, opts...)
	if err != nil {
		return nil, err
	}
	source, err := newEventSource(ctx, body, 1<<20)
	if err != nil {
		return nil, err
	}
	return &ThreadStream{source: source}, nil
}
func (s *ThreadStream) Close() error { return s.source.Close() }
func (s *ThreadStream) next() (ThreadFrame, error) {
	if !s.source.readMu.TryLock() {
		return nil, errors.New("a13n: stream supports one reader")
	}
	defer s.source.readMu.Unlock()
	for {
		e, err := s.source.next()
		if err != nil {
			return nil, err
		}
		m := frameMeta{event: e.event, cursor: e.cursor}
		switch e.event {
		case "boundary":
			f := BoundaryFrame{frameMeta: m}
			if !e.hasID || e.cursor == "" || decodeJSON(e.data, &f) != nil || f.RunID == "" {
				return nil, ErrProtocol
			}
			return f, nil
		case "delta":
			f := DeltaFrame{BoundaryFrame: BoundaryFrame{frameMeta: m}}
			if !e.hasID || e.cursor == "" || decodeJSON(e.data, &f) != nil || f.RunID == "" || f.Event == nil {
				return nil, ErrProtocol
			}
			return f, nil
		case "changed":
			f := ChangedFrame{frameMeta: m}
			if e.hasID || decodeJSON(e.data, &f) != nil {
				return nil, ErrProtocol
			}
			return f, nil
		case "gap":
			f := GapFrame{frameMeta: m}
			if e.hasID || decodeJSON(e.data, &f) != nil || f.RunID == "" {
				return nil, ErrProtocol
			}
			return f, nil
		case "reset":
			f := ResetFrame{frameMeta: m}
			if e.hasID || decodeJSON(e.data, &f) != nil || f.RunID == "" {
				return nil, ErrProtocol
			}
			return f, nil
		}
	}
}
func (s *ThreadStream) Events() iter.Seq2[ThreadFrame, error] { return frames(s.next, s.Close) }

func frames[T any](next func() (T, error), close func() error) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		defer close()
		for {
			value, err := next()
			if err == io.EOF {
				return
			}
			if !yield(value, err) || err != nil {
				return
			}
		}
	}
}

// RunStream follows the Run that consumed a submission. Preview interruptions
// do not change its authoritative Result. Close releases local resources only.
type RunStream struct {
	ctx         context.Context
	cancel      context.CancelFunc
	entry       InboxEntryHandle
	done        chan struct{}
	bound       chan RunHandle
	stopPreview context.CancelFunc
	preview     context.Context
	run         *Run
	err         error
	readOnce    sync.Once
}

func startRunStream(ctx context.Context, entry InboxEntryHandle) *RunStream {
	ctx, cancel := context.WithCancel(ctx)
	preview, stopPreview := context.WithCancel(ctx)
	s := &RunStream{ctx: ctx, cancel: cancel, entry: entry, done: make(chan struct{}), bound: make(chan RunHandle, 1), preview: preview, stopPreview: stopPreview}
	go func() {
		defer close(s.done)
		defer s.stopPreview()
		defer close(s.bound)
		r, err := entry.consumedRun(ctx)
		if err != nil {
			s.err = err
			return
		}
		s.bound <- r
		s.run, s.err = r.Result(ctx)
	}()
	return s
}
func (a AgentHandle) Stream(ctx context.Context, input Input, opts ...RunOption) (*RunStream, error) {
	entry, err := a.Submit(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return startRunStream(ctx, *entry), nil
}
func (c *Chat) Stream(ctx context.Context, input Input, opts ...RunOption) (*RunStream, error) {
	entry, err := c.Submit(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return startRunStream(ctx, *entry), nil
}
func (s *RunStream) Close() error     { s.cancel(); return nil }
func (s *RunStream) ThreadID() string { return s.entry.ThreadID() }
func (s *RunStream) EntryID() string  { return s.entry.ID() }
func (s *RunStream) Result(ctx context.Context) (*Run, error) {
	select {
	case <-s.done:
		return s.run, s.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type RunEvent struct {
	Frame ThreadFrame
	Event AGUIEvent
}

// Events exposes raw Thread frames and their typed AG-UI content for this Run.
// A stream has one event reader; use TextStream or Events, not both.
func (s *RunStream) Events() iter.Seq2[RunEvent, error] {
	return func(yield func(RunEvent, error) bool) {
		first := false
		s.readOnce.Do(func() { first = true })
		if !first {
			yield(RunEvent{}, errors.New("a13n: RunStream has one event reader"))
			return
		}
		defer s.stopPreview()
		var run RunHandle
		select {
		case r, ok := <-s.bound:
			if !ok {
				_, err := s.Result(s.ctx)
				if err != nil {
					yield(RunEvent{}, err)
				}
				return
			}
			run = r
		case <-s.ctx.Done():
			yield(RunEvent{}, s.ctx.Err())
			return
		}
		stream, err := s.entry.client.Threads.Handle(s.entry.thread_id).Stream(s.preview, nil, noRetry())
		if err != nil {
			if s.preview.Err() == nil || s.ctx.Err() != nil {
				yield(RunEvent{}, err)
			}
			return
		}
		defer stream.Close()
		var assembler eventAssembler
		for {
			f, err := stream.next()
			if s.preview.Err() != nil {
				if s.ctx.Err() != nil {
					yield(RunEvent{}, s.ctx.Err())
				}
				return
			}
			if err == io.EOF {
				if assembler.pending() {
					yield(RunEvent{}, previewInterrupted("incomplete_fragment"))
				}
				return
			}
			if err != nil {
				yield(RunEvent{}, err)
				return
			}
			var event AGUIEvent
			switch frame := f.(type) {
			case BoundaryFrame:
				if frame.RunID != run.run_id {
					continue
				}
			case GapFrame:
				if frame.RunID != run.run_id {
					continue
				}
				assembler.reset()
			case ResetFrame:
				if frame.RunID != run.run_id {
					continue
				}
				assembler.reset()
			case DeltaFrame:
				if frame.RunID != run.run_id {
					continue
				}
				event, err = assembler.read(frame.Event)
				if err != nil {
					yield(RunEvent{}, err)
					return
				}
			default:
				continue
			}
			if !yield(RunEvent{Frame: f, Event: event}, nil) {
				return
			}
		}
	}
}

// TextStream previews only root assistant text. Result is authoritative.
func (s *RunStream) TextStream() iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		preview := textPreview{active: make(map[string]bool)}
		seen := false
		for ev, err := range s.Events() {
			if err != nil {
				yield("", err)
				return
			}
			text, ok, err := preview.project(ev.Frame)
			if err != nil {
				yield("", err)
				return
			}
			if ok {
				seen = true
				if !yield(text, nil) {
					return
				}
			}
		}
		// If a short run sealed before the stream could observe any chunks,
		// surface its final string once. Never append it to a partial preview.
		if !seen {
			run, err := s.Result(s.ctx)
			if err != nil {
				yield("", err)
				return
			}
			if text, ok := run.Text(); ok {
				yield(text, nil)
			}
		}

	}
}
