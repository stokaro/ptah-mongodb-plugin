package model

import (
	"bytes"
	"fmt"
	"math"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// Index is the state of one index: its specification as createIndexes takes
// it and listIndexes reports it, keys in the order written. An observed
// specification carries the name and index version the server reports; a
// declared one may leave out the name, which its reference carries.
type Index struct {
	Spec bson.Raw
}

// Index types MongoDB names by string in a key pattern.
var indexTypes = []string{"text", "2dsphere", "2d", "hashed", "geoHaystack"}

// generatedIndexFields are the specification fields the server writes for
// itself: the index version, the namespace older servers reported, and the
// version of a text or 2dsphere index format. background is listed because
// MongoDB 4.2 and later build every index the same way and ignore it.
var generatedIndexFields = []string{"v", "ns", "background", "textIndexVersion", "2dsphereIndexVersion"}

// falseIsAbsent are the boolean options whose false value MongoDB treats as
// not set; listIndexes drops unique: false and keeps sparse: false, and both
// mean the same index.
var falseIsAbsent = []string{"unique", "sparse", "hidden", "prepareUnique"}

// Payload returns the provider payload of i.
func (i Index) Payload() ([]byte, error) {
	return codec.EncodePayload(bson.D{{Key: "spec", Value: i.Spec}})
}

// DecodeIndex reads an index payload and checks that its key pattern is a
// nonempty document.
func DecodeIndex(payload []byte) (Index, error) {
	doc, err := codec.DecodePayload(payload)
	if err != nil {
		return Index{}, fmt.Errorf("%w: %w", ErrPayload, err)
	}
	if err := onlyKeys(doc, "spec"); err != nil {
		return Index{}, err
	}
	spec, err := requiredDocument(doc, "spec")
	if err != nil {
		return Index{}, err
	}
	index := Index{Spec: spec}
	if len(index.Key()) <= len(emptyDocument) {
		return Index{}, fmt.Errorf("%w: an index has a nonempty key pattern", ErrDeclaration)
	}
	return index, nil
}

// Key returns the key pattern, or nil when the specification has none.
func (i Index) Key() bson.Raw {
	key, ok := lookup(i.Spec, "key")
	if !ok || key.Type != bson.TypeEmbeddedDocument {
		return nil
	}
	return key.Document()
}

// Name returns the name the specification carries, or "".
func (i Index) Name() string {
	name, ok := lookup(i.Spec, "name")
	if !ok || name.Type != bson.TypeString {
		return ""
	}
	return name.StringValue()
}

// Clustered reports whether the specification is the clustered index of a
// clustered collection, which listIndexes reports with clustered: true. It
// exists with its collection and goes with it; its options are the
// collection's clusteredIndex option.
func (i Index) Clustered() bool {
	clustered, ok := lookup(i.Spec, "clustered")
	return ok && clustered.Type == bson.TypeBoolean && clustered.Boolean()
}

// Collation returns the specification's collation, or nil.
func (i Index) Collation() bson.Raw {
	collation, ok := lookup(i.Spec, "collation")
	if !ok || collation.Type != bson.TypeEmbeddedDocument {
		return nil
	}
	return collation.Document()
}

// ValidateDeclaration refuses a declared index MongoDB would refuse or that
// names what the server chooses. name, when present, must equal the name the
// declaration's reference carries.
func (i Index) ValidateDeclaration(name string) error {
	for _, f := range elements(i.Spec) {
		if err := validateIndexOption(f, name); err != nil {
			return err
		}
	}
	for _, f := range elements(i.Key()) {
		if err := validateKeyValue(f); err != nil {
			return err
		}
	}
	if name == IDIndexName && !bytes.Equal(canonicalKey(i.Key()), canonicalKey(document([]field{{"_id", value(int32(1))}}))) {
		return fmt.Errorf("%w: the %s index has the key pattern {_id: 1}", ErrDeclaration, IDIndexName)
	}
	return nil
}

// refusedIndexOptions are the options a declared index may not carry, each
// with the reason.
var refusedIndexOptions = map[string]string{
	"v":             "the index version is chosen by the server; leave v out",
	"clustered":     "a clustered index belongs to its collection's clusteredIndex option",
	"prepareUnique": "prepareUnique is a step toward a unique index, not a declaration; declare unique: true",
}

// optionType is what an option holds: its name in a refusal and the check.
type optionType struct {
	name  string
	holds func(bson.RawValue) bool
}

var (
	booleanOption  = optionType{"a boolean", func(v bson.RawValue) bool { return v.Type == bson.TypeBoolean }}
	documentOption = optionType{"a document", func(v bson.RawValue) bool { return v.Type == bson.TypeEmbeddedDocument }}
	stringOption   = optionType{"a string", func(v bson.RawValue) bool { return v.Type == bson.TypeString }}
	integerOption  = optionType{"an integer", func(v bson.RawValue) bool { _, ok := integerValue(v); return ok }}
	numberOption   = optionType{"a number", func(v bson.RawValue) bool { _, ok := numericValue(v); return ok }}
)

// indexOptionTypes are the index options whose only rule is their type.
var indexOptionTypes = map[string]optionType{
	"unique": booleanOption, "sparse": booleanOption, "hidden": booleanOption, "background": booleanOption,
	"partialFilterExpression": documentOption, "weights": documentOption, "wildcardProjection": documentOption, "storageEngine": documentOption,
	"default_language": stringOption, "language_override": stringOption,
	"textIndexVersion": integerOption, "2dsphereIndexVersion": integerOption, "bits": integerOption,
	"min": numberOption, "max": numberOption,
}

func validateIndexOption(f field, name string) error {
	if reason, refused := refusedIndexOptions[f.key]; refused {
		return fmt.Errorf("%w: %s", ErrDeclaration, reason)
	}
	switch f.key {
	case "key":
		return nil
	case "name":
		if f.value.Type != bson.TypeString || f.value.StringValue() != name {
			return fmt.Errorf("%w: the specification's name differs from the name the index is declared under", ErrDeclaration)
		}
		return nil
	case "collation":
		if f.value.Type != bson.TypeEmbeddedDocument {
			return fmt.Errorf("%w: collation is a document", ErrDeclaration)
		}
		return validateCollation(f.value.Document())
	case "expireAfterSeconds":
		if seconds, ok := integerValue(f.value); !ok || seconds < 0 || seconds > math.MaxInt32 {
			return fmt.Errorf("%w: expireAfterSeconds is an integer from 0 to %d", ErrDeclaration, math.MaxInt32)
		}
		return nil
	}
	kind, known := indexOptionTypes[f.key]
	if !known {
		return fmt.Errorf("%w: %q is not an index option the provider models", ErrDeclaration, f.key)
	}
	if !kind.holds(f.value) {
		return fmt.Errorf("%w: index option %s is %s", ErrDeclaration, f.key, kind.name)
	}
	return nil
}

func validateKeyValue(f field) error {
	if f.value.Type == bson.TypeString {
		if !slices.Contains(indexTypes, f.value.StringValue()) {
			return fmt.Errorf("%w: key %q names an index type that is not one of %q", ErrDeclaration, f.key, indexTypes)
		}
		return nil
	}
	number, ok := numericValue(f.value)
	if !ok || number == 0 || math.IsNaN(number) {
		return fmt.Errorf("%w: key %q has a direction that is neither a nonzero number nor an index type", ErrDeclaration, f.key)
	}
	return nil
}

// canonicalKey returns a key pattern with every number in one BSON type.
// MongoDB compares key patterns by value: measured on MongoDB 9.0.9,
// createIndexes with {a: 1.0}, {a: NumberLong(1)} or {a: NumberDecimal("1")}
// answers "all indexes already exist" for an index on {a: NumberInt(1)}.
func canonicalKey(key bson.Raw) bson.Raw {
	fields := elements(key)
	for i := range fields {
		fields[i].value = canonicalNumber(fields[i].value)
	}
	return document(fields)
}

// textKey returns the key pattern MongoDB stores for a text index and the
// default weights it records: the text fields become _fts: "text" and
// _ftsx: 1, placed where the first text field was, and each text field gets
// weight 1. A key pattern without a text field is returned unchanged.
func textKey(key bson.Raw) (bson.Raw, []field) {
	fields := elements(key)
	var (
		result  []field
		weights []field
		placed  bool
	)
	for _, f := range fields {
		if f.value.Type == bson.TypeString && f.value.StringValue() == "text" {
			weights = append(weights, field{f.key, value(int32(1))})
			if !placed {
				result = append(result, field{"_fts", value("text")}, field{"_ftsx", value(int32(1))})
				placed = true
			}
			continue
		}
		result = append(result, f)
	}
	if !placed {
		return key, nil
	}
	return document(result), weights
}

// IndexProjection is an index projected for comparison.
type IndexProjection struct {
	// Doc is the projection. Its key pattern keeps its order with numbers
	// in one type; every other option is ordered by key.
	Doc bson.Raw
	// CollationDefaulted names the collation fields the projection filled
	// in from collationDefaults.
	CollationDefaulted []string
}

// Project returns the comparison projection of i. inherited is the
// collation the index takes when it names none: its collection's default
// collation, or nil.
//
// The projection drops what the server generates (generatedIndexFields) and
// the name, which is the index's identity. It drops unique, sparse and hidden
// when false. It writes a text index the way MongoDB stores one, with
// default weights of 1, default_language "english" and language_override
// "language". expireAfterSeconds becomes an int64: MongoDB stores an
// integral value whatever its type, and 0 stays distinct from absent, which
// means no expiry.
func (i Index) Project(inherited bson.Raw) IndexProjection {
	key, defaultWeights := i.Key(), []field(nil)
	if _, stored := lookup(key, "_fts"); !stored {
		key, defaultWeights = textKey(key)
	}
	fields := []field{{"key", documentValue(canonicalKey(key))}}
	text := defaultWeights != nil
	if _, stored := lookup(key, "_fts"); stored {
		text = true
	}
	collation := i.Collation()
	if collation == nil {
		collation = inherited
	}
	var projection IndexProjection
	if projected := ProjectCollation(collation); projected.Doc != nil {
		fields = append(fields, field{"collation", documentValue(projected.Doc)})
		projection.CollationDefaulted = projected.Defaulted
	}
	for _, f := range elements(i.Spec) {
		switch {
		case f.key == "key" || f.key == "name" || f.key == "collation" || slices.Contains(generatedIndexFields, f.key):
		case slices.Contains(falseIsAbsent, f.key) && f.value.Type == bson.TypeBoolean && !f.value.Boolean():
		case f.key == "expireAfterSeconds":
			if seconds, ok := integerValue(f.value); ok {
				f.value = value(seconds)
			}
			fields = append(fields, f)
		case f.key == "weights":
			fields = append(fields, field{f.key, documentValue(mergedWeights(f.value.Document(), defaultWeights))})
		default:
			fields = append(fields, f)
		}
	}
	if text {
		fields = withDefault(fields, "weights", documentValue(sortedDocument(defaultWeights)))
		fields = withDefault(fields, "default_language", value("english"))
		fields = withDefault(fields, "language_override", value("language"))
	}
	projection.Doc = sortedDocument(fields)
	return projection
}

// Flag reports whether a boolean option of the specification is true.
func (i Index) Flag(key string) bool {
	v, ok := lookup(i.Spec, key)
	return ok && v.Type == bson.TypeBoolean && v.Boolean()
}

// IntegerOption returns the integer value of an option the specification
// names, such as expireAfterSeconds or textIndexVersion, and whether it names
// it with an integral number.
func (i Index) IntegerOption(key string) (int64, bool) {
	v, ok := lookup(i.Spec, key)
	if !ok {
		return 0, false
	}
	return integerValue(v)
}

// GeneratedVersionFields are the generated fields a declaration may still
// name: a declared text or 2dsphere index version must match the server's.
var GeneratedVersionFields = []string{"textIndexVersion", "2dsphereIndexVersion"}

// mergedWeights returns declared weights with each number in one type and
// weight 1 for every text field they leave out, which is what MongoDB
// records.
func mergedWeights(declared bson.Raw, defaults []field) bson.Raw {
	fields := elements(declared)
	for i := range fields {
		fields[i].value = canonicalNumber(fields[i].value)
	}
	for _, def := range defaults {
		fields = withDefault(fields, def.key, def.value)
	}
	return sortedDocument(fields)
}

func withDefault(fields []field, key string, def bson.RawValue) []field {
	if slices.ContainsFunc(fields, func(f field) bool { return f.key == key }) {
		return fields
	}
	return append(fields, field{key, def})
}
