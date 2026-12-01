// Package opt implements the shared JSON presence type for generated models.
package opt

import (
	"bytes"
	"encoding/json"
)

// Opt distinguishes an omitted field, an explicit null, and a supplied value.
// Use the omitzero JSON tag to omit its zero value in user-defined structs.
type Opt[T any] struct {
	value T
	state uint8
}

func Some[T any](value T) Opt[T] { return Opt[T]{value: value, state: 2} }
func Null[T any]() Opt[T]        { return Opt[T]{state: 1} }

func (o Opt[T]) IsZero() bool   { return o.state == 0 }
func (o Opt[T]) IsSet() bool    { return o.state != 0 }
func (o Opt[T]) IsNull() bool   { return o.state == 1 }
func (o Opt[T]) Get() (T, bool) { return o.value, o.state == 2 }

func (o Opt[T]) MarshalJSON() ([]byte, error) {
	if o.state != 2 {
		return []byte("null"), nil
	}
	return json.Marshal(o.value)
}

func (o *Opt[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		*o = Null[T]()
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value T
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	*o = Some(value)
	return nil
}
