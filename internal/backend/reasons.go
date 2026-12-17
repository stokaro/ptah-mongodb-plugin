package backend

import (
	"errors"
	"unicode"
	"unicode/utf8"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// maxReasonBytes leaves room below the protocol's 512-byte limit for the
// prefix a caller adds.
const maxReasonBytes = 400

// codecErrors are the codec's refusals. A codec error can wrap the driver's
// text about the bytes it read, so its reason is the sentinel's own text.
var codecErrors = []error{
	codec.ErrInvalid, codec.ErrNotCanonical, codec.ErrDuplicateKey,
	codec.ErrTooLarge, codec.ErrTooDeep, codec.ErrDeprecatedType,
}

// modelErrors are the refusals whose text the provider writes: it names
// fields and object names, and never quotes a value.
var modelErrors = []error{compare.ErrRecord, model.ErrReference, model.ErrDeclaration, model.ErrPayload, docop.ErrOperation}

// reasonOf returns the reason for a refusal of a value or a comparison
// record. A codec refusal reads as its sentinel, after the model sentinel
// that wraps it; a model refusal reads as its text when that is one short
// line, else as its sentinel; anything else reads as a fixed text.
func reasonOf(err error) string {
	prefix := ""
	for _, sentinel := range modelErrors {
		if errors.Is(err, sentinel) {
			prefix = sentinel.Error() + ": "
			break
		}
	}
	for _, sentinel := range codecErrors {
		if errors.Is(err, sentinel) {
			return prefix + sentinel.Error()
		}
	}
	if prefix == "" {
		return "the provider could not read the value"
	}
	if text := err.Error(); oneLine(text) {
		return text
	}
	return prefix[:len(prefix)-2]
}

func oneLine(text string) bool {
	if text == "" || len(text) > maxReasonBytes || !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return false
		}
	}
	return true
}
