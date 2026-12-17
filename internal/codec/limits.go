package codec

import (
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// MaxDocumentBytes is the largest BSON document MongoDB stores or accepts as
// a command argument other than the command envelope: 16 MiB.
const MaxDocumentBytes = 16 * 1024 * 1024

// MaxDepth is the deepest nesting of documents and arrays a document may
// have, the document itself counted as one. MongoDB refuses a command whose
// arguments nest deeper than 200 levels below the command document, so an
// authored document placed one level below the command may have 200 levels.
const MaxDepth = 200

// Errors the codec returns. Each refusal wraps exactly one of them.
var (
	// ErrInvalid reports a document that is not well-formed Extended JSON or
	// BSON.
	ErrInvalid = errors.New("invalid document")
	// ErrNotCanonical reports Extended JSON that is valid but not in the
	// canonical form, such as a bare number whose BSON type it does not name.
	ErrNotCanonical = errors.New("document is not canonical Extended JSON v2")
	// ErrDuplicateKey reports a document that names one key twice.
	ErrDuplicateKey = errors.New("document repeats a key")
	// ErrTooLarge reports a document beyond MaxDocumentBytes.
	ErrTooLarge = errors.New("document is too large")
	// ErrTooDeep reports a document nested beyond its depth limit.
	ErrTooDeep = errors.New("document is nested too deeply")
	// ErrDeprecatedType reports a BSON type MongoDB deprecated: undefined,
	// DBPointer, symbol or JavaScript code with scope.
	ErrDeprecatedType = errors.New("document uses a deprecated BSON type")
)

// Limits bounds a document the codec accepts.
type Limits struct {
	// MaxBytes is the largest accepted BSON size, and for text input the
	// largest accepted text size as well.
	MaxBytes int
	// MaxDepth is the deepest accepted nesting, the document counted as one.
	MaxDepth int
}

// Authored is the limit on a document an author writes, such as a validator
// or an index key pattern.
var Authored = Limits{MaxBytes: MaxDocumentBytes, MaxDepth: MaxDepth}

// Check validates doc as one BSON document within limits: well-formed bytes,
// no repeated key in any document it contains, no deprecated type, and its
// size and nesting within the limits.
func Check(doc bson.Raw, limits Limits) error {
	if len(doc) > limits.MaxBytes {
		return fmt.Errorf("%w: %d bytes, the limit is %d", ErrTooLarge, len(doc), limits.MaxBytes)
	}
	if err := doc.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return walkDocument(doc, 1, limits.MaxDepth)
}

func walkDocument(doc bson.Raw, depth, limit int) error {
	if depth > limit {
		return fmt.Errorf("%w: more than %d levels", ErrTooDeep, limit)
	}
	elements, err := doc.Elements()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	seen := make(map[string]struct{}, len(elements))
	for _, element := range elements {
		key := element.Key()
		if _, repeated := seen[key]; repeated {
			return fmt.Errorf("%w: %q", ErrDuplicateKey, key)
		}
		seen[key] = struct{}{}
		if err := walkValue(element.Value(), depth, limit); err != nil {
			return err
		}
	}
	return nil
}

func walkArray(array bson.RawArray, depth, limit int) error {
	if depth > limit {
		return fmt.Errorf("%w: more than %d levels", ErrTooDeep, limit)
	}
	values, err := array.Values()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	for _, value := range values {
		if err := walkValue(value, depth, limit); err != nil {
			return err
		}
	}
	return nil
}

func walkValue(value bson.RawValue, depth, limit int) error {
	switch value.Type {
	case bson.TypeEmbeddedDocument:
		return walkDocument(value.Document(), depth+1, limit)
	case bson.TypeArray:
		return walkArray(value.Array(), depth+1, limit)
	case bson.TypeUndefined, bson.TypeDBPointer, bson.TypeSymbol, bson.TypeCodeWithScope:
		return fmt.Errorf("%w: %s", ErrDeprecatedType, value.Type)
	default:
		return nil
	}
}
