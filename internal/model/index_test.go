package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

func indexSubject(name string) model.Subject {
	return model.Subject{Kind: model.KindIndex, Database: "app", Collection: "users", Name: name}
}

// declaredIndex encodes spec as a desired index's payload and reads it back
// as the declaration of the index named name.
func declaredIndex(c *qt.C, name, spec string) (model.Object, error) {
	c.Helper()
	payload, err := model.Index{Spec: ejson(c, spec)}.Payload()
	c.Assert(err, qt.IsNil)
	return model.DecodeObject(indexSubject(name), payload, model.Desired)
}

func TestIndexDeclaration_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, index, spec string
	}{
		{"an ascending key", "a_1", `{"key":{"a":{"$numberInt":"1"}}}`},
		{"a compound key", "b_-1_c_1", `{"key":{"b":{"$numberInt":"-1"},"c":{"$numberInt":"1"}}}`},
		{"a name that matches the reference", "by_email", `{"key":{"email":{"$numberInt":"1"}},"name":"by_email","unique":true}`},
		{"a text index", "t_text", `{"key":{"t":"text"},"weights":{"t":{"$numberInt":"2"}},"default_language":"french"}`},
		{"a hashed index", "h_hashed", `{"key":{"h":"hashed"}}`},
		{"a 2dsphere index", "loc_2dsphere", `{"key":{"loc":"2dsphere"}}`},
		{"a TTL index", "at_1", `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"0"}}`},
		{"a partial index", "p_1", `{"key":{"p":{"$numberInt":"1"}},"partialFilterExpression":{"p":{"$gt":{"$numberInt":"1"}}}}`},
		{"a hidden sparse index", "s_1", `{"key":{"s":{"$numberInt":"1"}},"sparse":true,"hidden":true}`},
		{"a wildcard index", "$**_1", `{"key":{"$**":{"$numberInt":"1"}},"wildcardProjection":{"a":{"$numberInt":"0"}}}`},
		{"an index with a collation", "n_1", `{"key":{"n":{"$numberInt":"1"}},"collation":{"locale":"en","strength":{"$numberInt":"2"}}}`},
		{"the _id index", "_id_", `{"key":{"_id":{"$numberInt":"1"}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			object, err := declaredIndex(c, test.index, test.spec)

			c.Assert(err, qt.IsNil)
			c.Assert(object.Index, qt.IsNotNil)
		})
	}
}

func TestIndexDeclaration_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, index, spec string
	}{
		{"no key", "a_1", `{"unique":true}`},
		{"an empty key", "a_1", `{"key":{}}`},
		{"a zero direction", "a_0", `{"key":{"a":{"$numberInt":"0"}}}`},
		{"an unknown index type", "a_x", `{"key":{"a":"columnstore"}}`},
		{"a direction of another type", "a_1", `{"key":{"a":true}}`},
		{"the index version", "a_1", `{"key":{"a":{"$numberInt":"1"}},"v":{"$numberInt":"2"}}`},
		{"a clustered index", "a_1", `{"key":{"a":{"$numberInt":"1"}},"clustered":true}`},
		{"the unique preparation step", "a_1", `{"key":{"a":{"$numberInt":"1"}},"prepareUnique":true}`},
		{"an unknown option", "a_1", `{"key":{"a":{"$numberInt":"1"}},"dropDups":true}`},
		{"a name that differs from the reference", "a_1", `{"key":{"a":{"$numberInt":"1"}},"name":"other"}`},
		{"a negative TTL", "a_1", `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"-1"}}`},
		{"a fractional TTL", "a_1", `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberDouble":"1.5"}}`},
		{"a unique flag that is not a boolean", "a_1", `{"key":{"a":{"$numberInt":"1"}},"unique":"yes"}`},
		{"an _id index on another key", "_id_", `{"key":{"a":{"$numberInt":"1"}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			object, err := declaredIndex(c, test.index, test.spec)

			c.Assert(err, qt.ErrorIs, model.ErrDeclaration)
			c.Assert(object, qt.DeepEquals, model.Object{})
		})
	}
}

// A declaration and what listIndexes reports for it project alike: the
// server's generated fields and defaults are measured on MongoDB 8.0 and 9.0
// (integration/compare_live_test.go creates each and compares it).
func TestIndexProject_Equivalent(t *testing.T) {
	for _, test := range []struct {
		name               string
		declared, observed string
	}{
		{"the version and the name", `{"key":{"a":{"$numberInt":"1"}}}`, `{"v":{"$numberInt":"2"},"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`},
		{"a key direction as a long", `{"key":{"a":{"$numberLong":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}}}`},
		{"a key direction as a double", `{"key":{"a":{"$numberDouble":"-1.0"}}}`, `{"key":{"a":{"$numberInt":"-1"}}}`},
		{"a key direction as a decimal", `{"key":{"a":{"$numberDecimal":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}}}`},
		{"unique false", `{"key":{"a":{"$numberInt":"1"}},"unique":false}`, `{"key":{"a":{"$numberInt":"1"}}}`},
		{"hidden false", `{"key":{"a":{"$numberInt":"1"}},"hidden":false}`, `{"key":{"a":{"$numberInt":"1"}}}`},
		{"sparse false", `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}},"sparse":false}`},
		{"background", `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}},"background":true}`},
		{"a TTL as a long", `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberLong":"60"}}`, `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"60"}}`},
		{"a TTL as a double", `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberDouble":"60.0"}}`, `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"60"}}`},
		{
			"a text index as the server stores it",
			`{"key":{"title":"text","body":"text"},"weights":{"title":{"$numberInt":"5"}}}`,
			`{"v":{"$numberInt":"2"},"key":{"_fts":"text","_ftsx":{"$numberInt":"1"}},"name":"title_text_body_text","weights":{"body":{"$numberInt":"1"},"title":{"$numberInt":"5"}},` +
				`"default_language":"english","language_override":"language","textIndexVersion":{"$numberInt":"3"}}`,
		},
		{"a 2dsphere index version", `{"key":{"loc":"2dsphere"}}`, `{"key":{"loc":"2dsphere"},"2dsphereIndexVersion":{"$numberInt":"4"}}`},
		{
			"a collation the server wrote in full",
			`{"key":{"a":{"$numberInt":"1"}},"collation":{"locale":"fr"}}`,
			`{"key":{"a":{"$numberInt":"1"}},"collation":{"locale":"fr","caseLevel":false,"caseFirst":"off","strength":{"$numberInt":"3"},"numericOrdering":false,` +
				`"alternate":"non-ignorable","maxVariable":"punct","normalization":false,"backwards":false,"version":"57.1"}}`,
		},
		{"the simple collation", `{"key":{"a":{"$numberInt":"1"}},"collation":{"locale":"simple"}}`, `{"key":{"a":{"$numberInt":"1"}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			declared := model.Index{Spec: ejson(c, test.declared)}.Project(nil)
			observed := model.Index{Spec: ejson(c, test.observed)}.Project(nil)

			c.Assert(text(c, declared.Doc), qt.Equals, text(c, observed.Doc))
		})
	}
}

// What MongoDB tells apart stays apart. A TTL of 0 expires a document at
// the time its field names; no TTL never expires it.
func TestIndexProject_Distinct(t *testing.T) {
	for _, test := range []struct {
		name        string
		left, right string
	}{
		{"the key order", `{"key":{"a":{"$numberInt":"1"},"b":{"$numberInt":"1"}}}`, `{"key":{"b":{"$numberInt":"1"},"a":{"$numberInt":"1"}}}`},
		{"the direction", `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":{"$numberInt":"-1"}}}`},
		{"a TTL of zero", `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"0"}}`},
		{"unique", `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}},"unique":true}`},
		{"sparse", `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}},"sparse":true}`},
		{"a partial filter number type", `{"key":{"a":{"$numberInt":"1"}},"partialFilterExpression":{"a":{"$gt":{"$numberInt":"1"}}}}`,
			`{"key":{"a":{"$numberInt":"1"}},"partialFilterExpression":{"a":{"$gt":{"$numberLong":"1"}}}}`},
		{"a text weight", `{"key":{"t":"text"}}`, `{"key":{"t":"text"},"weights":{"t":{"$numberInt":"2"}}}`},
		{"a hashed key", `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":"hashed"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			left := model.Index{Spec: ejson(c, test.left)}.Project(nil)
			right := model.Index{Spec: ejson(c, test.right)}.Project(nil)

			c.Assert(text(c, left.Doc), qt.Not(qt.Equals), text(c, right.Doc))
		})
	}
}

// An index that names no collation takes the one its collection inherits;
// one that names simple keeps the simple collation.
func TestIndexProject_InheritedCollation(t *testing.T) {
	c := testcheck.New(t)
	inherited := ejson(c, `{"locale":"fr"}`)

	takes := model.Index{Spec: ejson(c, `{"key":{"a":{"$numberInt":"1"}}}`)}.Project(inherited)
	keeps := model.Index{Spec: ejson(c, `{"key":{"a":{"$numberInt":"1"}},"collation":{"locale":"simple"}}`)}.Project(inherited)

	c.Assert(takes.Doc.Lookup("collation", "locale").StringValue(), qt.Equals, "fr")
	c.Assert(takes.CollationDefaulted, qt.Contains, "strength")
	c.Assert(text(c, keeps.Doc), qt.Equals, `{"key":{"a":{"$numberInt":"1"}}}`)
}
