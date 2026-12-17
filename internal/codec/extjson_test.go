package codec_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// Every BSON type the provider stores reads as that type and writes back to
// the same text, so a value keeps its type through the provider: an int32 is
// never widened, a date never becomes a timestamp, and a binary keeps its
// subtype.
func TestParseCanonical_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name  string
		value string
		want  bson.Type
	}{
		{"int32", `{"$numberInt":"7"}`, bson.TypeInt32},
		{"negative int32", `{"$numberInt":"-2147483648"}`, bson.TypeInt32},
		{"int64", `{"$numberLong":"7"}`, bson.TypeInt64},
		{"int64 beyond int32", `{"$numberLong":"9007199254740993"}`, bson.TypeInt64},
		{"integral double", `{"$numberDouble":"1.0"}`, bson.TypeDouble},
		{"fractional double", `{"$numberDouble":"1.5"}`, bson.TypeDouble},
		{"negative zero", `{"$numberDouble":"-0.0"}`, bson.TypeDouble},
		{"NaN", `{"$numberDouble":"NaN"}`, bson.TypeDouble},
		{"infinity", `{"$numberDouble":"-Infinity"}`, bson.TypeDouble},
		{"decimal with trailing zeros", `{"$numberDecimal":"1.00"}`, bson.TypeDecimal128},
		{"decimal exponent", `{"$numberDecimal":"1.2E+10"}`, bson.TypeDecimal128},
		{"string", `"a \"quoted\" é"`, bson.TypeString},
		{"empty string", `""`, bson.TypeString},
		{"boolean", `false`, bson.TypeBoolean},
		{"null", `null`, bson.TypeNull},
		{"date", `{"$date":{"$numberLong":"1700000000123"}}`, bson.TypeDateTime},
		{"date before the epoch", `{"$date":{"$numberLong":"-1"}}`, bson.TypeDateTime},
		{"timestamp", `{"$timestamp":{"t":1700000000,"i":3}}`, bson.TypeTimestamp},
		{"object id", `{"$oid":"5f2b1c3d4e5f6a7b8c9d0e1f"}`, bson.TypeObjectID},
		{"generic binary", `{"$binary":{"base64":"AQID","subType":"00"}}`, bson.TypeBinary},
		{"UUID binary", `{"$binary":{"base64":"ASNFZ4mrze8BI0VniavN7w==","subType":"04"}}`, bson.TypeBinary},
		{"user-defined binary", `{"$binary":{"base64":"AQID","subType":"80"}}`, bson.TypeBinary},
		{"empty binary", `{"$binary":{"base64":"","subType":"00"}}`, bson.TypeBinary},
		{"regular expression", `{"$regularExpression":{"pattern":"^a.b$","options":"im"}}`, bson.TypeRegex},
		{"JavaScript", `{"$code":"function () { return 1; }"}`, bson.TypeJavaScript},
		{"min key", `{"$minKey":1}`, bson.TypeMinKey},
		{"max key", `{"$maxKey":1}`, bson.TypeMaxKey},
		{"empty document", `{}`, bson.TypeEmbeddedDocument},
		{"nested document", `{"b":{"c":{"$numberLong":"1"},"a":null}}`, bson.TypeEmbeddedDocument},
		{"empty array", `[]`, bson.TypeArray},
		{"nested arrays", `[{"$numberInt":"1"},[{"$numberLong":"2"},[]],{"k":null}]`, bson.TypeArray},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			text := `{"v":` + test.value + `}`

			doc, err := codec.ParseCanonical([]byte(text), codec.Authored)

			c.Assert(err, qt.IsNil)
			c.Assert(doc.Lookup("v").Type, qt.Equals, test.want)
			out, err := codec.FormatCanonical(doc)
			c.Assert(err, qt.IsNil)
			c.Assert(string(out), qt.Equals, text)
		})
	}
}

// Keys keep the order the author wrote them in, at every level.
func TestParseCanonical_KeepsKeyOrder(t *testing.T) {
	c := testcheck.New(t)
	text := `{"z":null,"a":{"y":null,"b":null},"m":[{"q":null,"p":null}]}`

	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)

	c.Assert(err, qt.IsNil)
	c.Assert(keys(c, doc), qt.DeepEquals, []string{"z", "a", "m"})
	c.Assert(keys(c, doc.Lookup("a").Document()), qt.DeepEquals, []string{"y", "b"})
	out, err := codec.FormatCanonical(doc)
	c.Assert(err, qt.IsNil)
	c.Assert(string(out), qt.Equals, text)
}

// A key set to null and a key that is absent are different documents.
func TestParseCanonical_KeepsNullApartFromMissing(t *testing.T) {
	c := testcheck.New(t)

	withNull, err := codec.ParseCanonical([]byte(`{"a":null}`), codec.Authored)
	c.Assert(err, qt.IsNil)
	missing, err := codec.ParseCanonical([]byte(`{}`), codec.Authored)
	c.Assert(err, qt.IsNil)

	c.Assert(withNull.Lookup("a").Type, qt.Equals, bson.TypeNull)
	_, err = missing.LookupErr("a")
	c.Assert(err, qt.ErrorIs, bsoncore.ErrElementNotFound)
	c.Assert([]byte(withNull), qt.Not(qt.DeepEquals), []byte(missing))
}

// Numbers that are equal as values stay different BSON values: the codec
// normalizes nothing.
func TestParseCanonical_KeepsNumericTypesApart(t *testing.T) {
	c := testcheck.New(t)
	var docs []bson.Raw
	for _, value := range []string{`{"$numberInt":"1"}`, `{"$numberLong":"1"}`, `{"$numberDouble":"1.0"}`, `{"$numberDecimal":"1"}`} {
		doc, err := codec.ParseCanonical([]byte(`{"v":`+value+`}`), codec.Authored)
		c.Assert(err, qt.IsNil)
		docs = append(docs, doc)
	}
	types := make([]bson.Type, 0, len(docs))
	for _, doc := range docs {
		types = append(types, doc.Lookup("v").Type)
	}

	c.Assert(types, qt.DeepEquals, []bson.Type{bson.TypeInt32, bson.TypeInt64, bson.TypeDouble, bson.TypeDecimal128})
}

// $uuid is the specification's input spelling of a subtype 4 binary; it
// reads as that binary and writes back in the canonical spelling.
func TestParseCanonical_ReadsUUIDAsBinary(t *testing.T) {
	c := testcheck.New(t)

	doc, err := codec.ParseCanonical([]byte(`{"v":{"$uuid":"01234567-89ab-cdef-0123-456789abcdef"}}`), codec.Authored)

	c.Assert(err, qt.IsNil)
	subtype, data := doc.Lookup("v").Binary()
	c.Assert(subtype, qt.Equals, bson.TypeBinaryUUID)
	c.Assert(data, qt.HasLen, 16)
	out, err := codec.FormatCanonical(doc)
	c.Assert(err, qt.IsNil)
	c.Assert(string(out), qt.Equals, `{"v":{"$binary":{"base64":"ASNFZ4mrze8BI0VniavN7w==","subType":"04"}}}`)
}

// A document as deep as the limit is accepted.
func TestParseCanonical_AcceptsTheDepthLimit(t *testing.T) {
	c := testcheck.New(t)
	text := strings.Repeat(`{"a":`, codec.MaxDepth-1) + `{"d":null}` + strings.Repeat(`}`, codec.MaxDepth-1)

	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)

	c.Assert(err, qt.IsNil)
	c.Assert(doc, qt.Not(qt.HasLen), 0)
}

func TestParseCanonical_FailurePath(t *testing.T) {
	small := codec.Limits{MaxBytes: 32, MaxDepth: codec.MaxDepth}
	shallow := codec.Limits{MaxBytes: codec.MaxDocumentBytes, MaxDepth: 3}
	for _, test := range []struct {
		name   string
		text   string
		limits codec.Limits
		want   error
	}{
		{"a repeated key", `{"a":null,"a":null}`, codec.Authored, codec.ErrDuplicateKey},
		{"a repeated nested key", `{"a":{"b":null,"b":{"$numberInt":"1"}}}`, codec.Authored, codec.ErrDuplicateKey},
		{"a repeated key in an array element", `{"a":[{"b":null,"b":null}]}`, codec.Authored, codec.ErrDuplicateKey},
		{"a bare integer", `{"a":1}`, codec.Authored, codec.ErrNotCanonical},
		{"a bare number in an array", `{"a":[1.5]}`, codec.Authored, codec.ErrNotCanonical},
		{"a bare number in a timestamp outside t and i", `{"a":{"$timestamp":{"t":1,"x":2}}}`, codec.Authored, codec.ErrNotCanonical},
		{"the legacy binary spelling", `{"a":{"$binary":"AQID","$type":"00"}}`, codec.Authored, codec.ErrNotCanonical},
		{"the relaxed date spelling", `{"a":{"$date":"2024-01-01T00:00:00Z"}}`, codec.Authored, codec.ErrNotCanonical},
		{"text after the document", `{"a":null} x`, codec.Authored, codec.ErrInvalid},
		{"two documents", `{}{}`, codec.Authored, codec.ErrInvalid},
		{"an array at the top", `[]`, codec.Authored, codec.ErrInvalid},
		{"a string at the top", `"a"`, codec.Authored, codec.ErrInvalid},
		{"no text", ``, codec.Authored, codec.ErrInvalid},
		{"an unclosed document", `{"a":null`, codec.Authored, codec.ErrInvalid},
		{"invalid UTF-8", "{\"a\":\"\xff\"}", codec.Authored, codec.ErrInvalid},
		{"a NUL in a key", `{"a\u0000b":null}`, codec.Authored, codec.ErrInvalid},
		{"an unknown wrapper", `{"a":{"$numberInt":"x"}}`, codec.Authored, codec.ErrInvalid},
		{"text beyond the size limit", `{"a":"` + strings.Repeat("x", 40) + `"}`, small, codec.ErrTooLarge},
		{"nesting beyond the depth limit", `{"a":{"b":{"c":{}}}}`, shallow, codec.ErrTooDeep},
		{"an array beyond the depth limit", `{"a":[[[]]]}`, shallow, codec.ErrTooDeep},
		{"a wrapped value at the depth limit", strings.Repeat(`{"a":`, codec.MaxDepth-1) + `{"d":{"$date":{"$numberLong":"0"}}}` + strings.Repeat(`}`, codec.MaxDepth-1), codec.Authored, codec.ErrTooDeep},
		{"nesting far beyond the depth limit", strings.Repeat(`{"a":`, 300) + `{}` + strings.Repeat(`}`, 300), codec.Authored, codec.ErrTooDeep},
		{"a symbol", `{"a":{"$symbol":"s"}}`, codec.Authored, codec.ErrDeprecatedType},
		{"undefined", `{"a":{"$undefined":true}}`, codec.Authored, codec.ErrDeprecatedType},
		{"a DBPointer", `{"a":{"$dbPointer":{"$ref":"c","$id":{"$oid":"5f2b1c3d4e5f6a7b8c9d0e1f"}}}}`, codec.Authored, codec.ErrDeprecatedType},
		{"code with scope", `{"a":{"$code":"x","$scope":{}}}`, codec.Authored, codec.ErrDeprecatedType},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			doc, err := codec.ParseCanonical([]byte(test.text), test.limits)

			c.Assert(err, qt.ErrorIs, test.want)
			c.Assert(doc, qt.IsNil)
		})
	}
}

func TestFormatCanonical_FailurePath(t *testing.T) {
	c := testcheck.New(t)

	text, err := codec.FormatCanonical(bson.Raw{1, 2, 3})

	c.Assert(err, qt.ErrorIs, codec.ErrInvalid)
	c.Assert(text, qt.IsNil)
}

func keys(c *qt.C, doc bson.Raw) []string {
	c.Helper()
	elements, err := doc.Elements()
	c.Assert(err, qt.IsNil)
	names := make([]string, 0, len(elements))
	for _, element := range elements {
		names = append(names, element.Key())
	}
	return names
}
