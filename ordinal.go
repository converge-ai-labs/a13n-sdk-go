package a13n

import "encoding/json"

// RunItemWindow is a saved Run history window. NextBefore and NextAfter are
// ordinals, not cursor tokens. Filtered and compact windows carry RunCompact;
// unfiltered detailed windows carry Run. Compact items have summary fields
// instead of the detailed Content map.
type RunItemWindow struct {
	Run        *Run          `json:"-"`
	RunCompact *RunCompact   `json:"-"`
	Items      []DisplayItem `json:"items"`
	Complete   bool          `json:"complete"`
	View       ReadView      `json:"view,omitempty"`
	NextBefore Opt[int]      `json:"next_before,omitzero"`
	NextAfter  Opt[int]      `json:"next_after,omitzero"`
}

type ordinalWindow RunItemWindow

func (w *RunItemWindow) UnmarshalJSON(data []byte) error {
	var shape struct {
		ordinalWindow
		Run json.RawMessage `json:"run"`
	}
	if err := json.Unmarshal(data, &shape); err != nil {
		return err
	}
	result := RunItemWindow(shape.ordinalWindow)
	// Both ItemPage views carry a compact Run. RunItems (unfiltered
	// detailed history) omits the top-level view altogether.
	switch result.View {
	case ReadViewCompact, ReadViewDetailed:
		if err := json.Unmarshal(shape.Run, &result.RunCompact); err != nil {
			return err
		}
	case "":
		if err := json.Unmarshal(shape.Run, &result.Run); err != nil {
			return err
		}
	default:
		return ErrProtocol
	}
	if result.Run == nil && result.RunCompact == nil {
		return ErrProtocol
	}
	*w = result
	return nil
}

func (w RunItemWindow) MarshalJSON() ([]byte, error) {
	var run any = w.Run
	if w.RunCompact != nil {
		run = w.RunCompact
	}
	return json.Marshal(struct {
		ordinalWindow
		Run any `json:"run"`
	}{ordinalWindow(w), run})
}

// DisplayItem retains both detailed and compact ordinal representations.
type DisplayItem struct {
	Item
	Text                  Preview     `json:"text,omitzero"`
	Arguments             Preview     `json:"arguments,omitzero"`
	Result                Preview     `json:"result,omitzero"`
	ToolCallID            Opt[string] `json:"tool_call_id,omitzero"`
	ToolName              Opt[string] `json:"tool_name,omitzero"`
	SourceTruncated       bool        `json:"source_truncated,omitempty"`
	SourceTruncatedFields []string    `json:"source_truncated_fields,omitempty"`
	OmittedSections       []string    `json:"omitted_sections,omitempty"`
}

// TextMessage decodes a saved text item's content and annotations.
func (i DisplayItem) TextMessage() (TextMessage, error) { return textMessage(i.Content) }
