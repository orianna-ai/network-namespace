package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ErrEmpty is returned when there's no JSON to decode.
var ErrEmpty = errors.New("empty")

// Decode decodes one JSON object from `r` into `v`. It refuses fields `v` doesn't have, null, and
// anything after the object, and returns [ErrEmpty] if `r` has no JSON in it.
func Decode(r io.Reader, v any) error {
	decoder := json.NewDecoder(r)

	var raw json.RawMessage
	if err := decoder.Decode(&raw); errors.Is(err, io.EOF) {
		return ErrEmpty
	} else if err != nil {
		return err
	}

	if bytes.Equal(raw, []byte("null")) {
		return errors.New("null isn't an object")
	}

	if _, err := decoder.Token(); err == nil {
		return errors.New("more after the JSON object: give one object")
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("more after the JSON object: %w", err)
	}

	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()

	return strict.Decode(v)
}
