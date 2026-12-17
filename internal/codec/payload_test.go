package codec_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// A payload keeps every value's BSON type and the order of its keys.
func TestPayload_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	id, err := bson.ObjectIDFromHex("5f2b1c3d4e5f6a7b8c9d0e1f")
	c.Assert(err, qt.IsNil)
	decimal, err := bson.ParseDecimal128("1.00")
	c.Assert(err, qt.IsNil)
	doc := bson.D{
		{Key: "int32", Value: int32(1)},
		{Key: "int64", Value: int64(1)},
		{Key: "double", Value: 1.0},
		{Key: "decimal", Value: decimal},
		{Key: "date", Value: bson.DateTime(time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC).UnixMilli())},
		{Key: "timestamp", Value: bson.Timestamp{T: 1700000000, I: 3}},
		{Key: "id", Value: id},
		{Key: "binary", Value: bson.Binary{Subtype: 0x80, Data: []byte{1, 2, 3}}},
		{Key: "regex", Value: bson.Regex{Pattern: "^a", Options: "i"}},
		{Key: "null", Value: nil},
		{Key: "nested", Value: bson.D{{Key: "b", Value: bson.A{int32(1), bson.D{{Key: "a", Value: "x"}}}}}},
	}

	payload, err := codec.EncodePayload(doc)
	c.Assert(err, qt.IsNil)
	got, err := codec.DecodePayload(payload)
	c.Assert(err, qt.IsNil)

	c.Assert(keys(c, got), qt.DeepEquals, []string{"int32", "int64", "double", "decimal", "date", "timestamp", "id", "binary", "regex", "null", "nested"})
	types := make([]bson.Type, 0, len(doc))
	for _, key := range keys(c, got) {
		types = append(types, got.Lookup(key).Type)
	}
	c.Assert(types, qt.DeepEquals, []bson.Type{
		bson.TypeInt32, bson.TypeInt64, bson.TypeDouble, bson.TypeDecimal128, bson.TypeDateTime, bson.TypeTimestamp,
		bson.TypeObjectID, bson.TypeBinary, bson.TypeRegex, bson.TypeNull, bson.TypeEmbeddedDocument,
	})
	subtype, _ := got.Lookup("binary").Binary()
	c.Assert(subtype, qt.Equals, byte(0x80))
	text, err := codec.FormatCanonical(got)
	c.Assert(err, qt.IsNil)
	c.Assert(string(text), qt.Equals, `{"int32":{"$numberInt":"1"},"int64":{"$numberLong":"1"},"double":{"$numberDouble":"1.0"},`+
		`"decimal":{"$numberDecimal":"1.00"},"date":{"$date":{"$numberLong":"1704164645000"}},"timestamp":{"$timestamp":{"t":1700000000,"i":3}},`+
		`"id":{"$oid":"5f2b1c3d4e5f6a7b8c9d0e1f"},"binary":{"$binary":{"base64":"AQID","subType":"80"}},`+
		`"regex":{"$regularExpression":{"pattern":"^a","options":"i"}},"null":null,"nested":{"b":[{"$numberInt":"1"},{"a":"x"}]}}`)
}

func TestDecodePayload_FailurePath(t *testing.T) {
	repeated := bsoncore.NewDocumentBuilder().AppendInt32("a", 1).AppendInt32("a", 2).Build()
	nestedRepeat := bsoncore.NewDocumentBuilder().
		AppendDocument("a", bsoncore.NewDocumentBuilder().AppendNull("b").AppendNull("b").Build()).Build()
	symbol := bsoncore.NewDocumentBuilder().AppendSymbol("a", "s").Build()
	undefined := bsoncore.NewDocumentBuilder().AppendUndefined("a").Build()
	deep := bsoncore.NewDocumentBuilder().AppendNull("leaf").Build()
	for range codec.Payload.MaxDepth {
		deep = bsoncore.NewDocumentBuilder().AppendDocument("a", deep).Build()
	}
	for _, test := range []struct {
		name    string
		payload []byte
		want    error
	}{
		{"no bytes", nil, codec.ErrInvalid},
		{"a truncated document", []byte{5, 0, 0}, codec.ErrInvalid},
		{"a wrong length", []byte{9, 0, 0, 0, 0}, codec.ErrInvalid},
		{"a repeated key", repeated, codec.ErrDuplicateKey},
		{"a repeated nested key", nestedRepeat, codec.ErrDuplicateKey},
		{"a symbol", symbol, codec.ErrDeprecatedType},
		{"undefined", undefined, codec.ErrDeprecatedType},
		{"nesting beyond the limit", deep, codec.ErrTooDeep},
		{"more bytes than the limit", []byte(strings.Repeat("x", codec.Payload.MaxBytes+1)), codec.ErrTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			doc, err := codec.DecodePayload(test.payload)

			c.Assert(err, qt.ErrorIs, test.want)
			c.Assert(doc, qt.IsNil)
		})
	}
}

func TestEncodePayload_FailurePath(t *testing.T) {
	c := testcheck.New(t)

	payload, err := codec.EncodePayload(bson.D{{Key: "a", Value: make(chan int)}})

	c.Assert(err, qt.ErrorIs, codec.ErrInvalid)
	c.Assert(payload, qt.IsNil)
}
