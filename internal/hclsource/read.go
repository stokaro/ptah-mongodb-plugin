package hclsource

import (
	"errors"
	"fmt"
	"math/big"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// ErrSource marks a declaration the engine refuses. Its text starts at the
// position the host evaluated the refused block or attribute from.
var ErrSource = errors.New("invalid MongoDB declaration")

// block reads one evaluated block, and positions what it refuses. owner is
// the type of the top-level block a child belongs to, which a refusal names.
type block struct {
	file    string
	source  *protocol.SourceBlock
	owner   string
	name    string
	entries map[string]*protocol.SourceEntry
}

func newBlock(file string, source *protocol.SourceBlock, owner, name string) *block {
	b := &block{file: file, source: source, owner: owner, name: name, entries: make(map[string]*protocol.SourceEntry)}
	for _, entry := range source.GetAttributes().GetEntries() {
		b.entries[entry.GetKey()] = entry
	}
	return b
}

// position writes a span's start as file:line:column, or the file alone
// when the span carries no position.
func position(file string, span *protocol.SourceSpan) string {
	start := span.GetStart()
	if start.GetLine() == 0 {
		return file
	}
	return fmt.Sprintf("%s:%d:%d", file, start.GetLine(), start.GetColumn())
}

// fail refuses the block, at its position.
func (b *block) fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s %q: %s", ErrSource, position(b.file, b.source.GetSpan()), b.owner, b.name, fmt.Sprintf(format, args...))
}

// failAt refuses an attribute, at its position.
func (b *block) failAt(attribute, format string, args ...any) error {
	span := b.source.GetSpan()
	if entry := b.entries[attribute]; entry != nil {
		span = entry.GetKeySpan()
		if span.GetStart().GetLine() == 0 {
			span = entry.GetValue().GetSpan()
		}
	}
	return fmt.Errorf("%w: %s: %s %q: %s: %s", ErrSource, position(b.file, span), b.owner, b.name, attribute, fmt.Sprintf(format, args...))
}

func (b *block) has(attribute string) bool {
	_, ok := b.entries[attribute]
	return ok
}

// text returns a string attribute.
func (b *block) text(attribute string) (string, bool, error) {
	entry, ok := b.entries[attribute]
	if !ok {
		return "", false, nil
	}
	text, isText := entry.GetValue().GetValue().(*protocol.SourceValue_Text)
	if !isText {
		return "", false, b.failAt(attribute, "is a string")
	}
	return text.Text, true, nil
}

// flag returns a boolean attribute.
func (b *block) flag(attribute string) (value, ok bool, err error) {
	entry, present := b.entries[attribute]
	if !present {
		return false, false, nil
	}
	boolean, isBool := entry.GetValue().GetValue().(*protocol.SourceValue_Boolean)
	if !isBool {
		return false, false, b.failAt(attribute, "is a boolean")
	}
	return boolean.Boolean, true, nil
}

// integer returns a number attribute that is a whole number from lowest to
// highest. The host sends the number's exact decimal text, so a fraction or a
// value out of range is refused rather than rounded.
func (b *block) integer(attribute string, lowest, highest int64) (int64, bool, error) {
	entry, ok := b.entries[attribute]
	if !ok {
		return 0, false, nil
	}
	value, isNumber := entry.GetValue().GetValue().(*protocol.SourceValue_Number)
	if !isNumber {
		return 0, false, b.failAt(attribute, "is a number")
	}
	rat, valid := new(big.Rat).SetString(value.Number)
	if !valid || !rat.IsInt() || !rat.Num().IsInt64() || rat.Num().Int64() < lowest || rat.Num().Int64() > highest {
		return 0, false, b.failAt(attribute, "is a whole number from %d to %d", lowest, highest)
	}
	return rat.Num().Int64(), true, nil
}

// document returns a string attribute that holds one canonical Extended JSON
// v2 object.
func (b *block) document(attribute string) (bson.Raw, bool, error) {
	text, ok, err := b.text(attribute)
	if !ok || err != nil {
		return nil, false, err
	}
	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)
	if err != nil {
		return nil, false, b.failAt(attribute, "%s", documentReason(err, "document"))
	}
	return doc, true, nil
}

// array returns a string attribute that holds one canonical Extended JSON v2
// array.
func (b *block) array(attribute string) (bson.RawArray, bool, error) {
	text, ok, err := b.text(attribute)
	if !ok || err != nil {
		return nil, false, err
	}
	array, err := codec.ParseCanonicalArray([]byte(text), codec.Authored)
	if err != nil {
		return nil, false, b.failAt(attribute, "%s", documentReason(err, "array"))
	}
	return array, true, nil
}

// children returns the child blocks of a type, in order.
func (b *block) children(childType string) []*block {
	var out []*block
	for _, child := range b.source.GetChildren() {
		if child.GetType() == childType {
			out = append(out, newBlock(b.file, child, b.owner, b.name))
		}
	}
	return out
}

// child returns the one child block of a type, or nil, and refuses a second.
func (b *block) child(childType string) (*block, error) {
	children := b.children(childType)
	switch len(children) {
	case 0:
		return nil, nil
	case 1:
		return children[0], nil
	default:
		return nil, children[1].fail("declares a second %s block", childType)
	}
}

// fields reads the attributes of a child that spell a document's fields.
func (b *block) fields(spelled []attributeField, numbers func(string) (int64, int64)) (bson.D, error) {
	var d bson.D
	for _, f := range spelled {
		switch f.kind {
		case protocol.HCLSourceAttribute_BOOL:
			value, ok, err := b.flag(f.hcl)
			if err != nil {
				return nil, err
			}
			if ok {
				d = append(d, bson.E{Key: f.bson, Value: value})
			}
		case protocol.HCLSourceAttribute_NUMBER:
			lowest, highest := numbers(f.hcl)
			value, ok, err := b.integer(f.hcl, lowest, highest)
			if err != nil {
				return nil, err
			}
			if ok {
				d = append(d, bson.E{Key: f.bson, Value: int32(value)}) // #nosec G115 -- numbers bounds every child number to int32
			}
		default:
			value, ok, err := b.text(f.hcl)
			if err != nil {
				return nil, err
			}
			if ok {
				d = append(d, bson.E{Key: f.bson, Value: value})
			}
		}
	}
	return d, nil
}

// firstLine keeps the first line of an error the provider wrote.
func firstLine(err error) string {
	text, _, _ := strings.Cut(err.Error(), "\n")
	return text
}

// documentReason says why a document attribute is refused. It keeps the
// codec's own sentence, and for a text the JSON reader refused, only that it
// is not valid: the reader's message quotes the text.
func documentReason(err error, noun string) string {
	switch {
	case errors.Is(err, codec.ErrNotCanonical), errors.Is(err, codec.ErrTooLarge), errors.Is(err, codec.ErrTooDeep),
		errors.Is(err, codec.ErrDeprecatedType):
		return firstLine(err)
	case errors.Is(err, codec.ErrDuplicateKey):
		return codec.ErrDuplicateKey.Error()
	default:
		return "the text is not one canonical Extended JSON v2 " + noun
	}
}
