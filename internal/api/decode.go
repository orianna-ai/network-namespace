package api

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
)

// ErrEmpty is returned when there's no JSON to decode.
var ErrEmpty = errors.New("empty")

// jsonSpace is the whitespace JSON allows around a value.
const jsonSpace = " \t\r\n"

// Decode decodes one JSON object from `r` into `v`. It refuses names that aren't exactly one of
// `v`'s fields, a name given twice, null, and anything after the object, and returns [ErrEmpty] if
// `r` has no JSON in it.
func Decode(r io.Reader, v any) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	switch string(bytes.Trim(data, jsonSpace)) {
	case "":
		return ErrEmpty
	case "null":
		return errors.New("null isn't an object")
	}

	return json.Unmarshal(data, v, json.RejectUnknownMembers(true))
}
