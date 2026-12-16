package api

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
)

// ErrEmpty is returned when there's no JSON to decode.
var ErrEmpty = errors.New("empty")

// Decode decodes one JSON object from `r` into `v`. It refuses names that aren't exactly one of
// `v`'s fields, a name given twice, null, and anything after the object, and returns [ErrEmpty] if
// `r` has no JSON in it. The value is cloned, as the decoder's next read reuses its buffer.
func Decode(r io.Reader, v any) error {
	decoder := jsontext.NewDecoder(r)

	value, err := decoder.ReadValue()
	if errors.Is(err, io.EOF) {
		return ErrEmpty
	}

	if err != nil {
		return err
	}

	value = value.Clone()

	if value.Kind() == 'n' {
		return errors.New("null isn't an object")
	}

	_, err = decoder.ReadToken()
	if err == nil {
		return errors.New("more after the JSON object: give one object")
	}

	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("more after the JSON object: %w", err)
	}

	return json.Unmarshal(value, v, json.RejectUnknownMembers(true))
}
