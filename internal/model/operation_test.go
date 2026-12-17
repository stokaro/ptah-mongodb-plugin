package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

var collectionUUID = []byte("0123456789abcdef")

// An operation survives its payload whole, preconditions included.
func TestDecodeOperation_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	want := model.Operation{
		Op: model.OpModifyCollection, Collection: "users", Body: ejson(c, `{"validationLevel":"strict"}`), Was: ejson(c, `{"validationLevel":"constraint"}`),
		Gap: true, Expect: model.Expectation{UUID: collectionUUID},
	}
	payload, err := want.Payload()
	c.Assert(err, qt.IsNil)

	got, err := model.DecodeOperation(model.KindCollection, payload)

	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, want)
}

// operationRow describes an operation as data: the documents as canonical
// Extended JSON, empty when absent.
type operationRow struct {
	name                    string
	op                      model.Op
	collection, index, body string
	uuid, fresh, gap        bool
	view, key               string
	want                    string
}

func (r operationRow) build(c *qt.C) model.Operation {
	c.Helper()
	document := func(text string) bson.Raw {
		if text == "" {
			return nil
		}
		return ejson(c, text)
	}
	o := model.Operation{Op: r.op, Collection: r.collection, Index: r.index, Body: document(r.body), Gap: r.gap,
		Expect: model.Expectation{Fresh: r.fresh, View: document(r.view), Key: document(r.key)}}
	if r.uuid {
		o.Expect.UUID = collectionUUID
	}
	return o
}

// The operation vocabulary is closed and every operation is checked before
// it is planned or run: no protected namespace, no _id index, no
// precondition missing, no field its command would not take.
func TestOperationValidate_FailurePath(t *testing.T) {
	idKey, aKey := `{"_id":{"$numberInt":"1"}}`, `{"a":{"$numberInt":"1"}}`
	for _, test := range []operationRow{
		{name: "a collection MongoDB owns", op: model.OpCreateCollection, collection: "system.profile", body: `{}`,
			want: `.*collection "system.profile" is managed by MongoDB, not by a schema`},
		{name: "a time-series bucket collection", op: model.OpDropCollection, collection: "system.buckets.weather", uuid: true,
			want: `.*collection "system.buckets.weather" is managed by MongoDB, not by a schema`},
		{name: "the provider's checkpoint collection", op: model.OpCreateCollection, collection: "ptah.checkpoints", body: `{}`,
			want: `.*collection "ptah.checkpoints" holds the provider's migration state, not a schema`},
		{name: "the _id index dropped", op: model.OpDropIndex, collection: "users", index: "_id_", uuid: true, key: idKey,
			want: `.*the _id_ index belongs to its collection; it is never dropped or changed`},
		{name: "the _id index hidden", op: model.OpModifyIndex, collection: "users", index: "_id_", body: `{"hidden":true}`, uuid: true, key: idKey,
			want: `.*the _id_ index belongs to its collection; it is never dropped or changed`},
		{name: "a change to an existing collection without its UUID", op: model.OpModifyCollection, collection: "users", body: `{"validationLevel":"off"}`,
			want: `.*an operation on an existing collection, and only one, expects its UUID`},
		{name: "a UUID and a fresh collection at once", op: model.OpCreateIndex, collection: "users", index: "a_1",
			body: `{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`, uuid: true, fresh: true,
			want: `.*a precondition names a UUID or a collection the plan creates, not both`},
		{name: "a view dropped without its definition", op: model.OpDropView, collection: "adults",
			want: `.*a change or drop of a view, and only one, expects the view's definition`},
		{name: "an index dropped without its key pattern", op: model.OpDropIndex, collection: "users", index: "a_1", uuid: true,
			want: `.*a change or drop of an index, and only one, expects the index's key pattern`},
		{name: "a collMod field the provider does not set", op: model.OpModifyCollection, collection: "users", body: `{"viewOn":"other"}`, uuid: true,
			want: `.*"viewOn" is not a field the modification sets`},
		{name: "an empty collMod", op: model.OpModifyCollection, collection: "users", body: `{}`, uuid: true,
			want: `.*a modification sets a field`},
		{name: "an index made non-unique", op: model.OpModifyIndex, collection: "users", index: "a_1", body: `{"unique":false}`, uuid: true, key: aKey,
			want: `.*collMod converts an index to unique and never back`},
		{name: "a view's collation changed in place", op: model.OpModifyView, collection: "adults",
			body: `{"viewOn":"users","pipeline":[],"collation":{"locale":"fr"}}`, view: `{"viewOn":"users","pipeline":[]}`,
			want: `.*a view's collation cannot change in place`},
		{name: "a view that writes", op: model.OpCreateView, collection: "adults", body: `{"viewOn":"users","pipeline":[{"$out":"copy"}]}`,
			want: `.*a view cannot hold the stage \$out, which writes.*`},
		{name: "a drop with a body", op: model.OpDropCollection, collection: "users", body: `{"a":true}`, uuid: true,
			want: `.*a drop carries no body`},
		{name: "a gap outside a collection change", op: model.OpModifyIndex, collection: "users", index: "a_1", body: `{"hidden":true}`, gap: true, uuid: true, key: aKey,
			want: `.*only a collection modification lowers the validation level`},
		{name: "an index specification without its name", op: model.OpCreateIndex, collection: "users", index: "a_1", body: `{"key":{"a":{"$numberInt":"1"}}}`, uuid: true,
			want: `.*an index specification names its index`},
		{name: "a capped limit removed", op: model.OpModifyCollection, collection: "logs", body: `{"cappedMax":{"$numberInt":"0"}}`, uuid: true,
			want: `.*cappedMax is a positive integer`},
		{name: "a capped size below one byte", op: model.OpModifyCollection, collection: "logs", body: `{"cappedSize":{"$numberLong":"-1"}}`, uuid: true,
			want: `.*cappedSize is a positive integer`},
		{name: "a gap on a created collection", op: model.OpCreateCollection, collection: "users", body: `{}`, gap: true,
			want: `.*only a collection modification lowers the validation level`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			err := test.build(c).Validate()

			c.Assert(err, qt.ErrorMatches, test.want)
		})
	}
}
