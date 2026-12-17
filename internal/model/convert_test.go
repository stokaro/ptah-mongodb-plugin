package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// observedPayload builds the observed payload of subject from what
// listCollections or listIndexes reports for it.
func observedPayload(c *qt.C, subject model.Subject, text string) []byte {
	c.Helper()
	doc := ejson(c, text)
	var payload []byte
	var err error
	switch subject.Kind {
	case model.KindCollection:
		payload, err = model.Collection{Options: doc, Observed: &model.CollectionObservation{Type: "collection", UUID: make([]byte, 16), ReadOnly: true}}.Payload()
	case model.KindView:
		payload, err = model.View{Options: doc}.Payload()
	default:
		payload, err = model.Index{Spec: doc}.Payload()
	}
	c.Assert(err, qt.IsNil)
	return payload
}

// declaration returns the options or specification of a desired payload as
// relaxed Extended JSON.
func declaration(c *qt.C, subject model.Subject, payload []byte) string {
	c.Helper()
	object, err := model.DecodeObject(subject, payload, model.Desired)
	c.Assert(err, qt.IsNil)
	var doc bson.Raw
	switch {
	case object.Collection != nil:
		c.Assert(object.Collection.Observed, qt.IsNil)
		doc = object.Collection.Options
	case object.View != nil:
		doc = object.View.Options
	default:
		doc = object.Index.Spec
	}
	text, err := bson.MarshalExtJSON(doc, false, false)
	c.Assert(err, qt.IsNil)
	return string(text)
}

// An observed object converts to the declaration that produces it: what the
// server generates or holds as state is left out.
func TestDesiredPayload_HappyPath(t *testing.T) {
	collection := model.Subject{Kind: model.KindCollection, Database: "app", Name: "c"}
	index := model.Subject{Kind: model.KindIndex, Database: "app", Collection: "c", Name: "i"}
	view := model.Subject{Kind: model.KindView, Database: "app", Name: "v"}
	for _, tc := range []struct {
		name     string
		subject  model.Subject
		observed string
		want     string
	}{
		{
			name: "a collation's ICU version and a prepared constraint level", subject: collection,
			observed: `{"collation": {"locale": "fr", "version": "57.1"}, "validationLevel": "strict", "prepareConstraintValidationLevel": true}`,
			want:     `{"collation":{"locale":"fr"},"validationLevel":"strict"}`,
		},
		{
			name: "a clustered index's version", subject: collection,
			observed: `{"clusteredIndex": {"v": {"$numberInt": "2"}, "key": {"_id": {"$numberInt": "1"}}, "name": "_id_", "unique": true}}`,
			want:     `{"clusteredIndex":{"key":{"_id":1},"name":"_id_","unique":true}}`,
		},
		{
			name: "the span of a granularity and fixed bucketing as 9.0 writes them", subject: collection,
			observed: `{"timeseries": {"timeField": "t", "metaField": "m", "granularity": "hours", "bucketMaxSpanSeconds": {"$numberInt": "2592000"}, "fixedBucketing": true}}`,
			want:     `{"timeseries":{"timeField":"t","metaField":"m","granularity":"hours"}}`,
		},
		{
			name: "the default granularity as 8.0 writes it", subject: collection,
			observed: `{"timeseries": {"timeField": "t", "granularity": "seconds", "bucketMaxSpanSeconds": {"$numberInt": "3600"}}}`,
			want:     `{"timeseries":{"timeField":"t","granularity":"seconds"}}`,
		},
		{
			name: "custom bucketing keeps its span", subject: collection,
			observed: `{"timeseries": {"timeField": "t", "bucketMaxSpanSeconds": {"$numberInt": "120"}, "bucketRoundingSeconds": {"$numberInt": "120"}, "fixedBucketing": true}}`,
			want:     `{"timeseries":{"timeField":"t","bucketMaxSpanSeconds":120,"bucketRoundingSeconds":120}}`,
		},
		{
			name: "fixed bucketing turned off stays", subject: collection,
			observed: `{"timeseries": {"timeField": "t", "granularity": "minutes", "bucketMaxSpanSeconds": {"$numberInt": "86400"}, "fixedBucketing": false}}`,
			want:     `{"timeseries":{"timeField":"t","granularity":"minutes","fixedBucketing":false}}`,
		},
		{
			name: "an index's versions and a pending conversion", subject: index,
			observed: `{"v": {"$numberInt": "2"}, "key": {"a": {"$numberInt": "1"}}, "name": "i", "prepareUnique": true, "collation": {"locale": "en", "version": "57.1"}}`,
			want:     `{"key":{"a":1},"name":"i","collation":{"locale":"en"}}`,
		},
		{
			name: "a view's collation version", subject: view,
			observed: `{"viewOn": "c", "pipeline": [], "collation": {"locale": "en", "version": "57.1"}}`,
			want:     `{"viewOn":"c","pipeline":[],"collation":{"locale":"en"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)

			payload, err := model.DesiredPayload(tc.subject, observedPayload(c, tc.subject, tc.observed))

			c.Assert(err, qt.IsNil)
			c.Assert(declaration(c, tc.subject, payload), qt.Equals, tc.want)
		})
	}
}
