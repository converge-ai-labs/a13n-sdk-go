package jsonunion

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
)

// NumberOrString preserves the JSON number lexeme or the supplied decimal string.
type NumberOrString struct {
	value    string
	isString bool
}

func Number(value float64) NumberOrString {
	return NumberOrString{value: strconv.FormatFloat(value, 'g', -1, 64)}
}

func DecimalString(value string) NumberOrString {
	return NumberOrString{value: value, isString: true}
}

func (v NumberOrString) AsNumber() (json.Number, bool) {
	if v.isString || v.IsZero() {
		return "", false
	}
	return json.Number(v.value), true
}

func (v NumberOrString) AsString() (string, bool) { return v.value, v.isString }
func (v NumberOrString) IsZero() bool             { return !v.isString && v.value == "" }

func (v NumberOrString) MarshalJSON() ([]byte, error) {
	if v.isString {
		return json.Marshal(v.value)
	}
	if v.IsZero() {
		return nil, errors.New("expected a number or decimal string")
	}
	return json.Marshal(json.Number(v.value))
}

func (v *NumberOrString) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		*v = DecimalString(text)
		return nil
	}
	if bytes.Equal(data, []byte("null")) {
		return errors.New("expected a number or decimal string, got null")
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	*v = NumberOrString{value: n.String()}
	return nil
}

// StringOrBool preserves the distinction between a custom prefix and a flag.
// Its zero value represents false.
type StringOrBool struct {
	text   *string
	enable bool
}

func PrefixName(value string) StringOrBool  { return StringOrBool{text: &value} }
func PrefixEnabled(value bool) StringOrBool { return StringOrBool{enable: value} }

func (v StringOrBool) AsString() (string, bool) {
	if v.text == nil {
		return "", false
	}
	return *v.text, true
}

func (v StringOrBool) AsBool() (bool, bool) { return v.enable, v.text == nil }

func (v StringOrBool) MarshalJSON() ([]byte, error) {
	if v.text != nil {
		return json.Marshal(*v.text)
	}
	return json.Marshal(v.enable)
}

func (v *StringOrBool) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		*v = PrefixName(text)
		return nil
	}
	if bytes.Equal(data, []byte("null")) {
		return errors.New("expected a string or boolean, got null")
	}
	var enabled bool
	if err := json.Unmarshal(data, &enabled); err != nil {
		return err
	}
	*v = PrefixEnabled(enabled)
	return nil
}

// StringOrFalse represents a resolved prefix or disabled prefixing. It rejects
// true even if constructed by converting a StringOrBool configuration value.
type StringOrFalse StringOrBool

func (v StringOrFalse) AsString() (string, bool) { return StringOrBool(v).AsString() }
func (v StringOrFalse) AsBool() (bool, bool)     { return StringOrBool(v).AsBool() }

var errExpectedResolvedPrefix = errors.New("expected a resolved tool prefix or false, got true")

func (v StringOrFalse) MarshalJSON() ([]byte, error) {
	if v.enable {
		return nil, errExpectedResolvedPrefix
	}
	return StringOrBool(v).MarshalJSON()
}

func (v *StringOrFalse) UnmarshalJSON(data []byte) error {
	var value StringOrBool
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.enable {
		return errExpectedResolvedPrefix
	}
	*v = StringOrFalse(value)
	return nil
}
