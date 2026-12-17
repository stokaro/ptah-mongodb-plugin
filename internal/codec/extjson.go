package codec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// wrapperDepth is how many JSON objects canonical Extended JSON may add
// around one BSON value: {"$date": {"$numberLong": "0"}} is two.
const wrapperDepth = 2

// maxJSONDepth is the deepest nesting of JSON objects and arrays the
// driver's Extended JSON parser reads, wrappers counted. A document at
// MaxDepth whose innermost value is wrapped is beyond it, so such a
// document can be stored as BSON but not written as Extended JSON.
const maxJSONDepth = 200

// ParseCanonical reads one document written in canonical Extended JSON v2.
//
// The canonical form names every number's BSON type, so a bare JSON number
// is refused except where the specification itself writes one: the t and i
// fields of $timestamp and the value of $minKey and $maxKey. The legacy
// {"$binary": "...", "$type": "..."} spelling and the relaxed {"$date":
// "<ISO-8601>"} spelling are refused as well. $uuid is
// accepted: the specification defines it as an input spelling of a binary
// value of subtype 4 in both modes. Text after the document, a repeated key
// at any level, invalid UTF-8 and a document beyond limits are refused, and
// so is JSON nested deeper than the driver's parser reads, 200 objects and
// arrays with the wrappers counted.
func ParseCanonical(text []byte, limits Limits) (bson.Raw, error) {
	if len(text) > limits.MaxBytes {
		return nil, fmt.Errorf("%w: %d bytes of text, the limit is %d", ErrTooLarge, len(text), limits.MaxBytes)
	}
	if !utf8.Valid(text) {
		return nil, fmt.Errorf("%w: the text is not valid UTF-8", ErrInvalid)
	}
	if err := scanCanonical(text, min(limits.MaxDepth+wrapperDepth, maxJSONDepth)); err != nil {
		return nil, err
	}
	var doc bson.Raw
	if err := bson.UnmarshalExtJSON(text, true, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := Check(doc, limits); err != nil {
		return nil, err
	}
	return doc, nil
}

// FormatCanonical writes doc in canonical Extended JSON v2, keys in the order
// the document holds them. ParseCanonical reads the result back to the same
// bytes.
func FormatCanonical(doc bson.Raw) ([]byte, error) {
	if err := doc.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	text, err := bson.MarshalExtJSON(doc, true, false)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return text, nil
}

// frame is one open JSON object or array during the canonical scan.
type frame struct {
	object    bool
	keys      map[string]struct{}
	key       string // the key whose value comes next, in an object
	parentKey string // the key this container is the value of
	wantKey   bool
}

// scanner walks the JSON tokens of a document, keeping one frame for each
// open object or array.
type scanner struct {
	decoder  *json.Decoder
	stack    []*frame
	maxDepth int
}

func scanCanonical(text []byte, maxDepth int) error {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	s := &scanner{decoder: decoder, maxDepth: maxDepth}
	for {
		done, err := s.step()
		if done || err != nil {
			return err
		}
	}
}

// step reads one token. It reports done when the document closed and
// nothing follows it.
func (s *scanner) step() (bool, error) {
	token, err := s.decoder.Token()
	if errors.Is(err, io.EOF) {
		if len(s.stack) != 0 {
			return false, fmt.Errorf("%w: the document is not closed", ErrInvalid)
		}
		return false, fmt.Errorf("%w: no document", ErrInvalid)
	}
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if len(s.stack) == 0 && token != json.Delim('{') {
		return false, fmt.Errorf("%w: the text is not a JSON object", ErrInvalid)
	}
	var top *frame
	if len(s.stack) > 0 {
		top = s.stack[len(s.stack)-1]
	}
	if top != nil && top.object && top.wantKey {
		return s.key(top, token)
	}
	return false, s.value(top, token)
}

// key reads a token where top, an object, expects a key or its end.
func (s *scanner) key(top *frame, token json.Token) (bool, error) {
	if token == json.Delim('}') {
		s.stack = s.stack[:len(s.stack)-1]
		if len(s.stack) == 0 {
			return true, requireEnd(s.decoder)
		}
		s.stack[len(s.stack)-1].valueDone()
		return false, nil
	}
	key, _ := token.(string)
	if _, repeated := top.keys[key]; repeated {
		return false, fmt.Errorf("%w: %q", ErrDuplicateKey, key)
	}
	top.keys[key] = struct{}{}
	top.key, top.wantKey = key, false
	return false, nil
}

// value reads a token where top expects a value, or an array its end.
func (s *scanner) value(top *frame, token json.Token) error {
	switch value := token.(type) {
	case json.Delim:
		return s.delimiter(top, value)
	case json.Number:
		if !bareNumberAllowed(top) {
			return fmt.Errorf("%w: the number %s names no BSON type; write it as {\"$numberInt\": ...}, {\"$numberLong\": ...}, "+
				"{\"$numberDouble\": ...} or {\"$numberDecimal\": ...}", ErrNotCanonical, value)
		}
	case string:
		if top.object && top.key == "$binary" {
			return fmt.Errorf("%w: the legacy $binary spelling; write {\"$binary\": {\"base64\": ..., \"subType\": ...}}", ErrNotCanonical)
		}
		if top.object && top.key == "$date" {
			return fmt.Errorf("%w: the relaxed $date spelling; write {\"$date\": {\"$numberLong\": ...}}", ErrNotCanonical)
		}
	}
	top.valueDone()
	return nil
}

// delimiter opens an object or array, or closes an array. The decoder
// returns a closing brace only where an object expects a key, which key
// reads.
func (s *scanner) delimiter(top *frame, value json.Delim) error {
	switch value {
	case ']':
		s.stack = s.stack[:len(s.stack)-1]
		s.stack[len(s.stack)-1].valueDone()
		return nil
	case '}':
		return fmt.Errorf("%w: an object closes where a value belongs", ErrInvalid)
	}
	if len(s.stack) >= s.maxDepth {
		return fmt.Errorf("%w: more than %d levels", ErrTooDeep, s.maxDepth)
	}
	next := &frame{object: value == '{', keys: make(map[string]struct{}), wantKey: value == '{'}
	if top != nil && top.object {
		next.parentKey = top.key
	}
	s.stack = append(s.stack, next)
	return nil
}

// valueDone records that the current value of f ended.
func (f *frame) valueDone() {
	if f.object {
		f.wantKey = true
	}
}

// bareNumberAllowed reports whether the canonical form writes a bare JSON
// number at the position top describes.
func bareNumberAllowed(top *frame) bool {
	if top == nil || !top.object {
		return false
	}
	switch top.key {
	case "$minKey", "$maxKey":
		return true
	case "t", "i":
		return top.parentKey == "$timestamp"
	default:
		return false
	}
}

func requireEnd(decoder *json.Decoder) error {
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: text follows the document", ErrInvalid)
	}
	return nil
}
