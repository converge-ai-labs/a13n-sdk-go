package a13n

import (
	"encoding/json"
	"fmt"
)

// PreviewInterruptedError means the next preview cannot be appended safely.
type PreviewInterruptedError struct{ Reason string }

func (e *PreviewInterruptedError) Error() string {
	return fmt.Sprintf("a13n: text preview interrupted (%s); read the authoritative Run result", e.Reason)
}

type textPreview struct {
	active            map[string]bool
	attempt, sequence int
	seen              bool
}

func previewInterrupted(reason string) error { return &PreviewInterruptedError{Reason: reason} }
func rawString(fields map[string]json.RawMessage, key string) (string, bool) {
	var value string
	raw, ok := fields[key]
	if !ok || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}
func foreignEvent(event map[string]json.RawMessage) bool {
	for _, key := range []string{"subagentRunId", "parentSubagentRunId", "parentToolCallId"} {
		raw, ok := event[key]
		if ok && string(raw) != "null" && string(raw) != `""` {
			return true
		}
	}
	return false
}
func hiddenEvent(event map[string]json.RawMessage) bool {
	var metadata map[string]json.RawMessage
	if json.Unmarshal(event["metadata"], &metadata) == nil {
		var display bool
		if raw, ok := metadata["display"]; ok && json.Unmarshal(raw, &display) == nil && !display {
			return true
		}
	}
	return false
}
func (p *textPreview) project(frame ThreadFrame) (string, bool, error) {
	switch frame.(type) {
	case GapFrame:
		return "", false, previewInterrupted("gap")
	case ResetFrame:
		return "", false, previewInterrupted("reset")
	}
	var boundary BoundaryFrame
	switch f := frame.(type) {
	case DeltaFrame:
		boundary = f.BoundaryFrame
	case BoundaryFrame:
		boundary = f
	default:
		return "", false, nil
	}
	delta, isDelta := frame.(DeltaFrame)
	if !isDelta {
		// Boundaries commit already delivered deltas; they are not new deltas.
		// Late/equal boundaries neither regress nor advance preview coverage.
		if !p.seen {
			// An initial boundary supplies a coordinate, not message state or
			// reconstructed content. A following orphan remains untrustworthy.
			p.seen = true
			p.attempt, p.sequence = boundary.Attempt, boundary.Sequence
			return "", false, nil
		}
		if boundary.Attempt != p.attempt {
			return "", false, previewInterrupted("attempt_changed")
		}
		if boundary.Sequence > p.sequence {
			return "", false, previewInterrupted("sequence_discontinuity")
		}
		return "", false, nil
	}
	if p.seen {
		if boundary.Attempt != p.attempt {
			return "", false, previewInterrupted("attempt_changed")
		}
		if boundary.Sequence != p.sequence+1 {
			return "", false, previewInterrupted("sequence_discontinuity")
		}
	}
	p.seen = true
	p.attempt, p.sequence = boundary.Attempt, boundary.Sequence
	event := delta.Event
	if foreignEvent(event) {
		return "", false, nil
	}
	kind, _ := rawString(event, "type")
	id, _ := rawString(event, "messageId")
	hidden := hiddenEvent(event)
	if hidden && kind != "TEXT_MESSAGE_START" && kind != "TEXT_MESSAGE_END" {
		return "", false, nil
	}
	switch kind {
	case "TEXT_MESSAGE_START":
		role, ok := rawString(event, "role")
		if id == "" || (!ok && !hidden) {
			if hidden {
				return "", false, nil
			}
			return "", false, previewInterrupted("ambiguous_start")
		}
		if _, exists := p.active[id]; exists {
			return "", false, previewInterrupted("duplicate_start")
		}
		if len(p.active) >= 8 {
			return "", false, previewInterrupted("active_message_limit")
		}
		// Suppressed starts remain bounded identities until END; producers need
		// not repeat display:false on every content frame.
		p.active[id] = role == "assistant" && !hidden
	case "TEXT_MESSAGE_CONTENT":
		assistant, exists := p.active[id]
		if id == "" || !exists {
			return "", false, previewInterrupted("missing_start")
		}
		if !assistant {
			return "", false, nil
		}
		text, ok := rawString(event, "delta")
		if !ok {
			return "", false, previewInterrupted("non_string_content")
		}
		return text, true, nil
	case "TEXT_MESSAGE_END":
		if id == "" {
			if hidden {
				return "", false, nil
			}
			return "", false, previewInterrupted("ambiguous_end")
		}
		if _, exists := p.active[id]; !exists {
			if hidden {
				return "", false, nil
			}
			return "", false, previewInterrupted("missing_start")
		}
		delete(p.active, id)
	}
	return "", false, nil
}
