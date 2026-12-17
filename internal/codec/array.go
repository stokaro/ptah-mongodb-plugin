package codec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// arrayKey is the key a parsed array is held under while it is checked as a
// document: the scanner and the checks read documents only.
const arrayKey = "a"

// ParseCanonicalArray parses text that holds exactly one canonical Extended
// JSON v2 array, such as an aggregation pipeline, under the rules
// [ParseCanonical] applies to a document. The array counts as one level of
// nesting. Element order is kept.
func ParseCanonicalArray(text []byte, limits Limits) (bson.RawArray, error) {
	trimmed := bytes.TrimSpace(text)
	if len(trimmed) == 0 || trimmed[0] != '[' || !json.Valid(trimmed) {
		return nil, fmt.Errorf("%w: the text is not one JSON array", ErrInvalid)
	}
	wrapped := make([]byte, 0, len(trimmed)+len(arrayKey)+5)
	wrapped = append(wrapped, `{"`+arrayKey+`":`...)
	wrapped = append(wrapped, trimmed...)
	wrapped = append(wrapped, '}')
	doc, err := ParseCanonical(wrapped, Limits{MaxBytes: limits.MaxBytes + len(wrapped) - len(trimmed), MaxDepth: limits.MaxDepth + 1})
	if err != nil {
		return nil, err
	}
	return doc.Lookup(arrayKey).Array(), nil
}

// FormatCanonicalArray writes an array as compact canonical Extended JSON v2.
func FormatCanonicalArray(array bson.RawArray) ([]byte, error) {
	text, err := FormatCanonical(wrapArray(array))
	if err != nil {
		return nil, err
	}
	prefix := `{"` + arrayKey + `":`
	return bytes.TrimSuffix(bytes.TrimPrefix(text, []byte(prefix)), []byte("}")), nil
}

// FormatIndented writes a document as canonical Extended JSON v2 with two
// spaces of indentation and a final newline: the text an HCL export writes as
// a heredoc. [ParseCanonical] reads it back to the same bytes.
func FormatIndented(doc bson.Raw) (string, error) {
	if err := doc.Validate(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	text, err := bson.MarshalExtJSONIndent(doc, true, false, "", "  ")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return string(text) + "\n", nil
}

// FormatIndentedArray writes an array of documents as [FormatIndented]
// writes a document: one element after another, each indented.
func FormatIndentedArray(array bson.RawArray) (string, error) {
	values, err := array.Values()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if len(values) == 0 {
		return "[]\n", nil
	}
	var b strings.Builder
	b.WriteString("[\n")
	for i, element := range values {
		doc, ok := element.DocumentOK()
		if !ok {
			return "", fmt.Errorf("%w: element %d is not a document", ErrInvalid, i)
		}
		text, err := FormatIndented(doc)
		if err != nil {
			return "", err
		}
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		for j, line := range lines {
			b.WriteString("  " + line)
			if j == len(lines)-1 && i < len(values)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("]\n")
	return b.String(), nil
}

func wrapArray(array bson.RawArray) bson.Raw {
	doc, err := bson.Marshal(bson.D{{Key: arrayKey, Value: array}})
	if err != nil {
		return nil
	}
	return doc
}
