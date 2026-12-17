package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

var users = model.Subject{Kind: model.KindCollection, Database: "app", Name: "users"}

// declared encodes options as a desired collection's payload and reads it
// back as a declaration.
func declared(c *qt.C, options string) (model.Object, error) {
	c.Helper()
	payload, err := model.Collection{Options: ejson(c, options)}.Payload()
	c.Assert(err, qt.IsNil)
	return model.DecodeObject(users, payload, model.Desired)
}

func TestCollectionDeclaration_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name    string
		options string
		shape   model.Shape
	}{
		{"no options", `{}`, model.ShapeStandard},
		{"a $jsonSchema validator", `{"validator":{"$jsonSchema":{"bsonType":"object","required":["email"],"properties":{"email":{"bsonType":"string"}}}}}`, model.ShapeStandard},
		{"a query expression validator", `{"validator":{"$or":[{"phone":{"$type":"string"}},{"email":{"$regex":{"$regularExpression":{"pattern":"@","options":""}}}}]}}`, model.ShapeStandard},
		{"validation off", `{"validator":{"a":{"$exists":true}},"validationLevel":"off"}`, model.ShapeStandard},
		{"moderate validation that warns", `{"validator":{"a":{"$exists":true}},"validationLevel":"moderate","validationAction":"warn"}`, model.ShapeStandard},
		{"strict validation that logs its errors", `{"validator":{"a":{"$exists":true}},"validationLevel":"strict","validationAction":"errorAndLog"}`, model.ShapeStandard},
		{"constraint validation", `{"validator":{"a":{"$exists":true}},"validationLevel":"constraint"}`, model.ShapeStandard},
		{"constraint validation that errors", `{"validator":{"a":{"$exists":true}},"validationLevel":"constraint","validationAction":"error"}`, model.ShapeStandard},
		{"a collation", `{"collation":{"locale":"fr","strength":{"$numberInt":"2"}}}`, model.ShapeStandard},
		{"pre- and post-images", `{"changeStreamPreAndPostImages":{"enabled":true}}`, model.ShapeStandard},
		{"capped", `{"capped":true,"size":{"$numberLong":"1048576"},"max":{"$numberInt":"1000"}}`, model.ShapeCapped},
		{"not capped", `{"capped":false}`, model.ShapeStandard},
		{"clustered", `{"clusteredIndex":{"key":{"_id":{"$numberInt":"1"}},"unique":true},"expireAfterSeconds":{"$numberInt":"3600"}}`, model.ShapeClustered},
		{"time series", `{"timeseries":{"timeField":"t","metaField":"m","granularity":"hours"}}`, model.ShapeTimeSeries},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			object, err := declared(c, test.options)

			c.Assert(err, qt.IsNil)
			c.Assert(object.Collection.Shape(), qt.Equals, test.shape)
			c.Assert(object.Collection.Observed, qt.IsNil)
		})
	}
}

func TestCollectionDeclaration_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name    string
		options string
	}{
		{"an unknown option", `{"autoIndexId":false}`},
		{"a view's viewOn", `{"viewOn":"users"}`},
		{"a view's pipeline", `{"pipeline":[]}`},
		{"a UUID", `{"uuid":{"$binary":{"base64":"ASNFZ4mrze8BI0VniavN7w==","subType":"04"}}}`},
		{"the constraint preparation step", `{"prepareConstraintValidationLevel":true}`},
		{"encrypted fields", `{"encryptedFields":{}}`},
		{"constraint validation that warns", `{"validator":{"a":{"$exists":true}},"validationLevel":"constraint","validationAction":"warn"}`},
		{"an unknown validation level", `{"validationLevel":"lenient"}`},
		{"an unknown validation action", `{"validationAction":"ignore"}`},
		{"a validator that is not a document", `{"validator":"a"}`},
		{"a capped flag that is not a boolean", `{"capped":"yes"}`},
		{"a negative size", `{"capped":true,"size":{"$numberInt":"-1"}}`},
		{"a fractional size", `{"capped":true,"size":{"$numberDouble":"1.5"}}`},
		{"a collation version", `{"collation":{"locale":"fr","version":"57.1"}}`},
		{"a collation without a locale", `{"collation":{"strength":{"$numberInt":"2"}}}`},
		{"a collation strength out of range", `{"collation":{"locale":"fr","strength":{"$numberInt":"6"}}}`},
		{"an unknown collation field", `{"collation":{"locale":"fr","sensitivity":"base"}}`},
		{"pre- and post-images that are not a flag", `{"changeStreamPreAndPostImages":{"enabled":"yes"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			object, err := declared(c, test.options)

			c.Assert(err, qt.ErrorIs, model.ErrDeclaration)
			c.Assert(object, qt.DeepEquals, model.Object{})
		})
	}
}

// A collection UUID is observed identity: a desired value that carries an
// observation is refused, and an observed value keeps it.
func TestDecodeCollection_Observation(t *testing.T) {
	c := testcheck.New(t)
	uuid := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	payload, err := model.Collection{Options: ejson(c, `{}`), Observed: &model.CollectionObservation{Type: "collection", UUID: uuid}}.Payload()
	c.Assert(err, qt.IsNil)

	observed, err := model.DecodeCollection(payload, model.Observed)
	c.Assert(err, qt.IsNil)
	c.Assert(observed.Observed, qt.DeepEquals, &model.CollectionObservation{Type: "collection", UUID: uuid})

	desired, err := model.DecodeCollection(payload, model.Desired)
	c.Assert(err, qt.ErrorIs, model.ErrDeclaration)
	c.Assert(desired, qt.DeepEquals, model.Collection{})
}

// Index ownership and a rename are declarations: a desired collection
// keeps them, and an observed value that carries either is refused, since
// the server reports neither.
func TestDecodeCollection_Ownership(t *testing.T) {
	for _, test := range []struct {
		name, payload string
		want          model.Collection
	}{
		{"all indexes", `{"options":{},"indexes":"all"}`, model.Collection{AllIndexes: true}},
		{"a rename", `{"options":{},"renamedFrom":"people"}`, model.Collection{RenamedFrom: "people"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			payload := ejson(c, test.payload)

			desired, err := model.DecodeCollection(payload, model.Desired)

			c.Assert(err, qt.IsNil)
			c.Assert(desired.AllIndexes, qt.Equals, test.want.AllIndexes)
			c.Assert(desired.RenamedFrom, qt.Equals, test.want.RenamedFrom)

			observed, err := model.DecodeCollection(payload, model.Observed)

			c.Assert(err, qt.ErrorMatches, `.*an observed collection carries no index ownership or rename; both are declarations`)
			c.Assert(observed, qt.DeepEquals, model.Collection{})
		})
	}
}

// Options that MongoDB treats alike project alike: the server's defaults,
// whether written or not, the option order, and a collation written in full
// by the server or briefly by an author.
func TestCollectionProject_Equivalent(t *testing.T) {
	for _, test := range []struct {
		name        string
		left, right string
	}{
		{"an empty validator", `{}`, `{"validator":{}}`},
		{"the default level and action", `{"validator":{"a":{"$exists":true}}}`, `{"validator":{"a":{"$exists":true}},"validationLevel":"strict","validationAction":"error"}`},
		{"capped false", `{}`, `{"capped":false}`},
		{"pre- and post-images disabled", `{}`, `{"changeStreamPreAndPostImages":{"enabled":false}}`},
		{"the constraint preparation flag cleared", `{}`, `{"prepareConstraintValidationLevel":false}`},
		{"the simple collation", `{}`, `{"collation":{"locale":"simple"}}`},
		{"the option order", `{"validationLevel":"moderate","validator":{"a":{"$exists":true}}}`, `{"validator":{"a":{"$exists":true}},"validationLevel":"moderate"}`},
		{
			"a collation the server wrote in full",
			`{"collation":{"locale":"fr"}}`,
			`{"collation":{"locale":"fr","caseLevel":false,"caseFirst":"off","strength":{"$numberInt":"3"},"numericOrdering":false,"alternate":"non-ignorable","maxVariable":"punct","normalization":false,"backwards":false,"version":"57.1"}}`,
		},
		{"a collation strength of another number type", `{"collation":{"locale":"fr","strength":{"$numberLong":"2"}}}`, `{"collation":{"locale":"fr","strength":{"$numberInt":"2"}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			left := model.Collection{Options: ejson(c, test.left)}.Project()
			right := model.Collection{Options: ejson(c, test.right)}.Project()

			c.Assert(text(c, left), qt.Equals, text(c, right))
		})
	}
}

// What MongoDB tells apart stays apart: the validator is compared as
// written, with its key order and its number types, because no equivalence
// inside a query expression is proven.
func TestCollectionProject_Distinct(t *testing.T) {
	for _, test := range []struct {
		name        string
		left, right string
	}{
		{"a validator number type", `{"validator":{"a":{"$numberInt":"1"}}}`, `{"validator":{"a":{"$numberLong":"1"}}}`},
		{"a validator key order", `{"validator":{"a":null,"b":null}}`, `{"validator":{"b":null,"a":null}}`},
		{"a validation level", `{}`, `{"validationLevel":"moderate"}`},
		{"a validation action", `{}`, `{"validationAction":"errorAndLog"}`},
		{"capped", `{}`, `{"capped":true,"size":{"$numberInt":"4096"}}`},
		{"a collation strength", `{"collation":{"locale":"fr"}}`, `{"collation":{"locale":"fr","strength":{"$numberInt":"2"}}}`},
		{"a collation locale", `{"collation":{"locale":"fr"}}`, `{"collation":{"locale":"de"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			left := model.Collection{Options: ejson(c, test.left)}.Project()
			right := model.Collection{Options: ejson(c, test.right)}.Project()

			c.Assert(text(c, left), qt.Not(qt.Equals), text(c, right))
		})
	}
}

// The projection of a time-series collection says so, whether the shape
// came from its options or from what listCollections reported.
func TestCollectionProject_Shape(t *testing.T) {
	c := testcheck.New(t)
	observed := model.Collection{Options: ejson(c, `{}`), Observed: &model.CollectionObservation{Type: "timeseries"}}

	c.Assert(text(c, observed.Project()), qt.Equals,
		`{"changeStreamPreAndPostImages":{"enabled":false},"prepareConstraintValidationLevel":false,"shape":"timeseries",`+
			`"validationAction":"error","validationLevel":"strict","validator":{}}`)
}
