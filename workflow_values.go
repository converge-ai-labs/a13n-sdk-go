package a13n

import (
	"encoding/json"
	"errors"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/opt"
)

// Opt is a JSON field that is omitted, explicitly null, or set to a value.
// The zero value omits the field when used with json:",omitzero".
type Opt[T any] = opt.Opt[T]

func Some[T any](value T) Opt[T]  { return opt.Some(value) }
func Null[T any]() Opt[T]         { return opt.Null[T]() }
func String(v string) Opt[string] { return Some(v) }
func Int(v int) Opt[int]          { return Some(v) }
func Bool(v bool) Opt[bool]       { return Some(v) }

// InputPart is a part of an Agent message. Both Part and Asset implement it.
type InputPart interface{ AsInputPart() (Part, error) }

// Input is an ordered message. Use Text for a single text part.
type Input []InputPart

func Text(value string) Input { return Input{TextPart(value)} }
func TextPart(value string) InputPart {
	return inputPartFunc(func() (Part, error) {
		var part Part
		err := part.FromTextPart(TextInputPart{Type: "text", Text: value})
		return part, err
	})
}
func URLPart(value string) InputPart {
	return inputPartFunc(func() (Part, error) {
		var part Part
		err := part.FromURLPart(URLInputPart{Type: "url", URL: value})
		return part, err
	})
}
func AssetPart(id string) InputPart {
	return inputPartFunc(func() (Part, error) {
		var part Part
		err := part.FromAssetPart(AssetInputPart{Type: "asset", AssetID: id})
		return part, err
	})
}
func JSONPart(value any) InputPart {
	return inputPartFunc(func() (Part, error) {
		var part Part
		raw, err := json.Marshal(value)
		if err == nil {
			err = part.FromJSONPart(JSONInputPart{Type: "json", Value: raw})
		}
		return part, err
	})
}

type inputPartFunc func() (Part, error)

func (build inputPartFunc) AsInputPart() (Part, error) { return build() }

func (input Input) payload() (MessagePayload, error) {
	payload := MessagePayload{Content: make([]Part, 0, len(input))}
	for _, build := range input {
		if build == nil {
			return payload, errors.New("a13n: input contains an empty part")
		}
		part, err := build.AsInputPart()
		if err != nil {
			return payload, err
		}
		payload.Content = append(payload.Content, part)
	}
	return payload, nil
}

// DecodeOutput decodes the authoritative Run output without rounding JSON numbers.
func DecodeOutput[T any](run *Run) (T, error) {
	var value T
	if run == nil {
		return value, errors.New("a13n: run output is missing")
	}
	raw, ok := run.Output.Get()
	if !ok {
		return value, errors.New("a13n: run output is missing")
	}
	return value, decodeJSON(raw, &value)
}
