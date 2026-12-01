package a13n

import (
	"encoding/json"
	"strings"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire/sessionstream"
)

// AGUIEvent is one reconstructed AG-UI event. Unknown types keep their wire fields.
type AGUIEvent interface {
	EventType() string
	RawJSON() []byte
}

type eventData struct {
	kind string
	raw  []byte
}

func (e eventData) EventType() string { return e.kind }
func (e eventData) RawJSON() []byte   { return append([]byte(nil), e.raw...) }

type UnknownEvent struct{ eventData }
type TextMessageStartEvent struct {
	eventData
	MessageID string `json:"messageId"`
	Role      string `json:"role"`
}
type TextMessageContentEvent struct {
	eventData
	MessageID string `json:"messageId"`
	Delta     string `json:"delta"`
}
type TextMessageEndEvent struct {
	eventData
	MessageID string `json:"messageId"`
}
type RunStartedEvent struct {
	eventData
	RunID    string `json:"runId"`
	ThreadID string `json:"threadId"`
}
type RunFinishedEvent struct {
	eventData
	RunID    string `json:"runId"`
	ThreadID string `json:"threadId"`
}
type RunErrorEvent struct {
	eventData
	Message string `json:"message"`
	Code    string `json:"code"`
}
type ToolCallStartEvent struct {
	eventData
	ToolCallID   string `json:"toolCallId"`
	ToolCallName string `json:"toolCallName"`
}
type ToolCallArgsEvent struct {
	eventData
	ToolCallID string `json:"toolCallId"`
	Delta      string `json:"delta"`
}
type ToolCallEndEvent struct {
	eventData
	ToolCallID string `json:"toolCallId"`
}
type TextMessageChunkEvent struct {
	eventData
	MessageID string `json:"messageId"`
	Role      string `json:"role"`
	Delta     string `json:"delta"`
}
type ReasoningEvent struct {
	eventData
	MessageID      string `json:"messageId"`
	Delta          string `json:"delta"`
	Content        string `json:"content"`
	EncryptedValue string `json:"encryptedValue"`
}
type ToolCallChunkEvent struct {
	eventData
	ToolCallID   string `json:"toolCallId"`
	ToolCallName string `json:"toolCallName"`
	Delta        string `json:"delta"`
}
type ToolCallResultEvent struct {
	eventData
	MessageID  string `json:"messageId"`
	ToolCallID string `json:"toolCallId"`
	Content    string `json:"content"`
}
type StepEvent struct {
	eventData
	StepName string `json:"stepName"`
}
type StateSnapshotEvent struct {
	eventData
	Snapshot json.RawMessage `json:"snapshot"`
}
type StateDeltaEvent struct {
	eventData
	Delta []json.RawMessage `json:"delta"`
}
type MessagesSnapshotEvent struct {
	eventData
	Messages []json.RawMessage `json:"messages"`
}
type ActivityEvent struct {
	eventData
	MessageID    string            `json:"messageId"`
	ActivityType string            `json:"activityType"`
	Content      json.RawMessage   `json:"content"`
	Patch        []json.RawMessage `json:"patch"`
}
type CustomEvent struct {
	eventData
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}
type TextCitationsEvent struct {
	eventData
	MessageID string     `json:"message_id"`
	Citations []Citation `json:"citations"`
	Replace   bool       `json:"replace"`
}

type Citation = sessionstream.Citation
type CitationAnchor = sessionstream.CitationAnchor
type CitationSource = sessionstream.CitationSource
type WebCitationSource = sessionstream.WebCitationSource
type DocumentCitationSource = sessionstream.DocumentCitationSource

// TextMessage is the content of a saved assistant text item.
type TextMessage struct {
	Text      string     `json:"text"`
	Citations []Citation `json:"citations,omitempty"`
}

func parseEvent(fields map[string]json.RawMessage) (AGUIEvent, error) {
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, ErrProtocol
	}
	kind, _ := rawString(fields, "type")
	meta := eventData{kind: kind, raw: raw}
	var target AGUIEvent
	switch kind {
	case "TEXT_MESSAGE_CHUNK":
		target = &TextMessageChunkEvent{eventData: meta}
	case "REASONING_START", "REASONING_END", "REASONING_MESSAGE", "REASONING_MESSAGE_START", "REASONING_MESSAGE_CONTENT", "REASONING_MESSAGE_END", "REASONING_MESSAGE_CHUNK", "REASONING_ENCRYPTED_VALUE":
		target = &ReasoningEvent{eventData: meta}
	case "TOOL_CALL_CHUNK":
		target = &ToolCallChunkEvent{eventData: meta}
	case "TOOL_CALL_RESULT":
		target = &ToolCallResultEvent{eventData: meta}
	case "STEP_STARTED", "STEP_FINISHED":
		target = &StepEvent{eventData: meta}
	case "STATE_SNAPSHOT":
		target = &StateSnapshotEvent{eventData: meta}
	case "STATE_DELTA":
		target = &StateDeltaEvent{eventData: meta}
	case "MESSAGES_SNAPSHOT":
		target = &MessagesSnapshotEvent{eventData: meta}
	case "ACTIVITY_SNAPSHOT", "ACTIVITY_DELTA":
		target = &ActivityEvent{eventData: meta}
	case "TEXT_MESSAGE_START":
		target = &TextMessageStartEvent{eventData: meta}
	case "TEXT_MESSAGE_CONTENT":
		target = &TextMessageContentEvent{eventData: meta}
	case "TEXT_MESSAGE_END":
		target = &TextMessageEndEvent{eventData: meta}
	case "RUN_STARTED":
		target = &RunStartedEvent{eventData: meta}
	case "RUN_FINISHED":
		target = &RunFinishedEvent{eventData: meta}
	case "RUN_ERROR":
		target = &RunErrorEvent{eventData: meta}
	case "TOOL_CALL_START":
		target = &ToolCallStartEvent{eventData: meta}
	case "TOOL_CALL_ARGS":
		target = &ToolCallArgsEvent{eventData: meta}
	case "TOOL_CALL_END":
		target = &ToolCallEndEvent{eventData: meta}
	case "CUSTOM":
		name, _ := rawString(fields, "name")
		if name == "a13n.text_citations" {
			var value struct {
				Event TextCitationsEvent `json:"event"`
			}
			if decodeJSON(fields["value"], &value) != nil || value.Event.MessageID == "" {
				return nil, ErrProtocol
			}
			value.Event.eventData = meta
			return &value.Event, nil
		}
		target = &CustomEvent{eventData: meta}
	default:
		return &UnknownEvent{eventData: meta}, nil
	}
	if decodeJSON(raw, target) != nil {
		return nil, ErrProtocol
	}
	return target, nil
}

const maxFragmentBytes = 64 << 20
const maxPendingFragments = 8

type fragments struct {
	count, next int
	text        strings.Builder
}
type eventAssembler struct {
	parts map[string]*fragments
	size  int
}

func (a *eventAssembler) pending() bool { return len(a.parts) > 0 }
func (a *eventAssembler) reset()        { a.parts = nil; a.size = 0 }

// restore keeps only native custom framing state from a saved snapshot. It
// neither reconstructs earlier deltas nor applies display continuation rules.
func (a *eventAssembler) restore(state *sessionstream.FragmentState) error {
	a.reset()
	if state == nil || state.Pending == nil || len(*state.Pending) == 0 {
		return nil
	}
	if len(*state.Pending) > maxPendingFragments {
		return ErrProtocol
	}
	a.parts = make(map[string]*fragments, len(*state.Pending))
	for id, saved := range *state.Pending {
		if id == "" || saved.Parts == nil || len(*saved.Parts) >= saved.Count {
			return ErrProtocol
		}
		part := &fragments{count: saved.Count, next: len(*saved.Parts)}
		for _, chunk := range *saved.Parts {
			if len(chunk) > maxFragmentBytes-a.size {
				return ErrProtocol
			}
			a.size += len(chunk)
			part.text.WriteString(chunk)
		}
		a.parts[id] = part
	}
	return nil
}

func (a *eventAssembler) read(fields map[string]json.RawMessage) (AGUIEvent, error) {
	kind, _ := rawString(fields, "type")
	name, _ := rawString(fields, "name")
	if kind != "CUSTOM" || name != "a13n.stream.fragment" {
		return parseEvent(fields)
	}
	var fragment struct {
		ID    string `json:"id"`
		Index int    `json:"index"`
		Count int    `json:"count"`
		Data  string `json:"data"`
	}
	if decodeJSON(fields["value"], &fragment) != nil || fragment.ID == "" || fragment.Count < 1 {
		return nil, ErrProtocol
	}
	if a.parts == nil {
		a.parts = make(map[string]*fragments)
	}
	part := a.parts[fragment.ID]
	if part == nil {
		if len(a.parts) >= maxPendingFragments || fragment.Index != 0 {
			return nil, previewInterrupted("missing_fragment")
		}
		part = &fragments{count: fragment.Count}
		a.parts[fragment.ID] = part
	}
	if part.count != fragment.Count || part.next != fragment.Index || a.size+len(fragment.Data) > maxFragmentBytes {
		return nil, previewInterrupted("invalid_fragment_sequence")
	}
	a.size += len(fragment.Data)
	part.text.WriteString(fragment.Data)
	part.next++
	if part.next < part.count {
		return nil, nil
	}
	delete(a.parts, fragment.ID)
	a.size -= part.text.Len()
	var complete map[string]json.RawMessage
	if decodeJSON([]byte(part.text.String()), &complete) != nil || complete == nil {
		return nil, ErrProtocol
	}
	kind, _ = rawString(complete, "type")
	name, _ = rawString(complete, "name")
	if kind != "CUSTOM" || name == "a13n.stream.fragment" {
		return nil, ErrProtocol
	}
	return parseEvent(complete)
}

func textMessage(content map[string]json.RawMessage) (TextMessage, error) {
	var message TextMessage
	var err error
	if raw, ok := content["text"]; ok {
		err = decodeJSON(raw, &message.Text)
	}
	if raw, ok := content["citations"]; ok && err == nil {
		err = decodeJSON(raw, &message.Citations)
	}
	return message, err
}
