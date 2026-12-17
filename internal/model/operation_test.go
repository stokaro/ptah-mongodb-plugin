package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

var collectionUUID = []byte("0123456789abcdef")

// An operation survives its payload whole, preconditions included.
func TestDecodeOperation_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name string
		kind string
		row  operationRow
	}{
		{name: "a collMod with the UUID and the options it expects", kind: model.KindCollection, row: operationRow{
			op: model.OpModifyCollection, collection: "users", body: `{"validationLevel":"strict"}`, was: `{"validationLevel":"constraint"}`,
			gap: true, uuid: true, options: `{"validationLevel":"constraint"}`,
		}},
		{name: "an index dropped by its specification alone", kind: model.KindIndex, row: operationRow{
			op: model.OpDropIndex, collection: "users", index: "a_1", spec: `{"key":{"a":{"$numberInt":"1"}},"name":"a_1","unique":true}`,
		}},
		{name: "the drop that starts a replacement", kind: model.KindIndex, row: operationRow{
			op: model.OpDropIndex, collection: "users", index: "a_1", rebuild: true, uuid: true, spec: `{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`,
		}},
		{name: "a rename with the UUID and options it expects", kind: model.KindCollection, row: operationRow{
			op: model.OpRenameCollection, collection: "users", to: "people", uuid: true, options: `{}`,
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			want := test.row.build(c)
			payload, err := want.Payload()
			c.Assert(err, qt.IsNil)

			got, err := model.DecodeOperation(test.kind, payload)

			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.DeepEquals, want)
		})
	}
}

// A rebuild flag that is not true is refused when the payload is read, as
// a gap flag is.
func TestDecodeOperation_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, payload, want string
	}{
		{"a false rebuild", `{"op":"dropIndex","collection":"users","index":"a_1","rebuild":false,"expect":{"index":{"key":{"a":{"$numberInt":"1"}}}}}`,
			`.*rebuild is true or absent`},
		{"a rebuild that is not a boolean", `{"op":"dropIndex","collection":"users","index":"a_1","rebuild":"yes","expect":{"index":{"key":{"a":{"$numberInt":"1"}}}}}`,
			`.*rebuild is true or absent`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			var doc bson.D
			c.Assert(bson.Unmarshal(ejson(c, test.payload), &doc), qt.IsNil)
			payload, err := codec.EncodePayload(doc)
			c.Assert(err, qt.IsNil)

			got, err := model.DecodeOperation(model.KindIndex, payload)

			c.Assert(err, qt.ErrorMatches, test.want)
			c.Assert(got, qt.DeepEquals, model.Operation{})
		})
	}
}

// The drop that starts a replacement is rated by what lapses until the
// build ends: a plain index leaves queries without it, a unique index stops
// refusing duplicates, and a TTL index stops expiring documents. A drop of
// its own is rated by what it removes for good.
func TestOperationSemantics_IndexDrop(t *testing.T) {
	plain, unique := `{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`, `{"key":{"a":{"$numberInt":"1"}},"name":"a_1","unique":true}`
	ttl := `{"key":{"a":{"$numberInt":"1"}},"name":"a_1","expireAfterSeconds":{"$numberInt":"60"}}`
	for _, test := range []struct {
		name    string
		rebuild bool
		spec    string
		want    string
	}{
		{"a plain index rebuilt", true, plain, "BEHAVIORAL drops the index to build it again: queries have neither index until the build ends"},
		{"a unique index rebuilt", true, unique, "DESTRUCTIVE drops a unique index to build it again: until the build ends the server accepts " +
			"documents that share its key, and a build over them fails"},
		{"a TTL index rebuilt", true, ttl, "DESTRUCTIVE drops a TTL index to build it again: documents do not expire until the build ends"},
		{"a plain index dropped", false, plain, "BEHAVIORAL queries lose the index; no stored document is removed"},
		{"a unique index dropped", false, unique, "DESTRUCTIVE drops a unique index: the server stops refusing documents that share its key, " +
			"and once one is written the index cannot be built again"},
		{"a TTL index dropped", false, ttl, "DESTRUCTIVE drops a TTL index: documents stop expiring, so data the retention removes is kept"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			operation := operationRow{op: model.OpDropIndex, collection: "users", index: "a_1", rebuild: test.rebuild, uuid: true, spec: test.spec}.build(c)

			semantics := operation.Semantics()

			c.Assert(semantics.GetImpact().String()+" "+semantics.GetReason(), qt.Equals, test.want)
		})
	}
}

// A migration file holds an operation without the UUID of the collection
// the plan read, and with every definition it expects.
func TestOperationPortable_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	planned := operationRow{op: model.OpDropCollection, collection: "users", uuid: true, options: `{"validationLevel":"moderate"}`}.build(c)
	want := operationRow{op: model.OpDropCollection, collection: "users", options: `{"validationLevel":"moderate"}`}.build(c)

	got := planned.Portable()

	c.Assert(got, qt.DeepEquals, want)
	c.Assert(got.Validate(), qt.IsNil)
	c.Assert(planned.Expect.UUID, qt.DeepEquals, collectionUUID)
}

// operationRow describes an operation as data: the documents as canonical
// Extended JSON, empty when absent, and spec the index specification the
// operation expects.
type operationRow struct {
	name                         string
	op                           model.Op
	collection, index, body, was string
	to                           string
	uuid, gap, rebuild           bool
	options, view, spec          string
	want                         string
}

func (r operationRow) build(c *qt.C) model.Operation {
	c.Helper()
	document := func(text string) bson.Raw {
		if text == "" {
			return nil
		}
		return ejson(c, text)
	}
	o := model.Operation{Op: r.op, Collection: r.collection, To: r.to, Index: r.index, Body: document(r.body), Was: document(r.was), Gap: r.gap, Rebuild: r.rebuild,
		Expect: model.Expectation{Options: document(r.options), View: document(r.view), Index: document(r.spec)}}
	if r.uuid {
		o.Expect.UUID = collectionUUID
	}
	return o
}

// The operation vocabulary is closed and every operation is checked before
// it is planned or run: no protected namespace, no _id index, no
// precondition missing, no field its command would not take.
func TestOperationValidate_FailurePath(t *testing.T) {
	idKey, aKey := `{"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`, `{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`
	for _, test := range []operationRow{
		{name: "a collection MongoDB owns", op: model.OpCreateCollection, collection: "system.profile", body: `{}`,
			want: `.*collection "system.profile" is managed by MongoDB, not by a schema`},
		{name: "a time-series bucket collection", op: model.OpDropCollection, collection: "system.buckets.weather", uuid: true,
			want: `.*collection "system.buckets.weather" is managed by MongoDB, not by a schema`},
		{name: "the provider's checkpoint collection", op: model.OpCreateCollection, collection: "ptah.checkpoints", body: `{}`,
			want: `.*collection "ptah.checkpoints" holds the provider's migration state, not a schema`},
		{name: "the _id index dropped", op: model.OpDropIndex, collection: "users", index: "_id_", uuid: true, spec: idKey,
			want: `.*the _id_ index belongs to its collection; it is never dropped or changed`},
		{name: "the _id index hidden", op: model.OpModifyIndex, collection: "users", index: "_id_", body: `{"hidden":true}`, uuid: true, spec: idKey,
			want: `.*the _id_ index belongs to its collection; it is never dropped or changed`},
		{name: "a change of a collection that expects neither its options nor its UUID", op: model.OpModifyCollection, collection: "users",
			body: `{"validationLevel":"off"}`, want: `.*a change, rename or drop of a collection expects the collection's options, its UUID or both`},
		{name: "a drop of a collection that expects neither its options nor its UUID", op: model.OpDropCollection, collection: "users",
			want: `.*a change, rename or drop of a collection expects the collection's options, its UUID or both`},
		{name: "a UUID on a collection the operation creates", op: model.OpCreateCollection, collection: "users", body: `{}`, uuid: true,
			want: `.*only an operation on an existing collection expects its UUID`},
		{name: "a collection's options expected by an index operation", op: model.OpCreateIndex, collection: "users", index: "a_1",
			body: `{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`, options: `{}`,
			want: `.*only a change, rename or drop of a collection expects the collection's options`},
		{name: "an expected index specification without a key pattern", op: model.OpDropIndex, collection: "users", index: "a_1", spec: `{"name":"a_1"}`,
			want: `.*the expected index specification has a nonempty key pattern`},
		{name: "a view dropped without its definition", op: model.OpDropView, collection: "adults",
			want: `.*a change or drop of a view, and only one, expects the view's definition`},
		{name: "an index dropped without its key pattern", op: model.OpDropIndex, collection: "users", index: "a_1", uuid: true,
			want: `.*a change or drop of an index, and only one, expects the index's specification`},
		{name: "a collMod field the provider does not set", op: model.OpModifyCollection, collection: "users", body: `{"viewOn":"other"}`, uuid: true,
			want: `.*"viewOn" is not a field the modification sets`},
		{name: "an empty collMod", op: model.OpModifyCollection, collection: "users", body: `{}`, uuid: true,
			want: `.*a modification sets a field`},
		{name: "an index made non-unique", op: model.OpModifyIndex, collection: "users", index: "a_1", body: `{"unique":false}`, uuid: true, spec: aKey,
			want: `.*collMod converts an index to unique and never back`},
		{name: "a view's collation changed in place", op: model.OpModifyView, collection: "adults",
			body: `{"viewOn":"users","pipeline":[],"collation":{"locale":"fr"}}`, view: `{"viewOn":"users","pipeline":[]}`,
			want: `.*a view's collation cannot change in place`},
		{name: "a view that writes", op: model.OpCreateView, collection: "adults", body: `{"viewOn":"users","pipeline":[{"$out":"copy"}]}`,
			want: `.*a view cannot hold the stage \$out, which writes.*`},
		{name: "a drop with a body", op: model.OpDropCollection, collection: "users", body: `{"a":true}`, uuid: true,
			want: `.*a drop or a rename carries no body`},
		{name: "a rename with a body", op: model.OpRenameCollection, collection: "users", to: "people", body: `{"a":true}`, uuid: true,
			want: `.*a drop or a rename carries no body`},
		{name: "a rename without its new name", op: model.OpRenameCollection, collection: "users", uuid: true,
			want: `.*a rename, and only one, names the collection's new name`},
		{name: "a new name on a drop", op: model.OpDropCollection, collection: "users", to: "people", uuid: true,
			want: `.*a rename, and only one, names the collection's new name`},
		{name: "a rename to its own name", op: model.OpRenameCollection, collection: "users", to: "users", uuid: true,
			want: `.*a rename names another name than the collection's`},
		{name: "a rename to a protected name", op: model.OpRenameCollection, collection: "users", to: "system.js", uuid: true,
			want: `.*"system.js" is a namespace MongoDB manages; no rename moves it`},
		{name: "a rename to a storage name", op: model.OpRenameCollection, collection: "users", to: "ptah.locks", uuid: true,
			want: `.*"ptah.locks" holds the provider's migration state; no rename moves it`},
		{name: "a rename that expects neither options nor a UUID", op: model.OpRenameCollection, collection: "users", to: "people",
			want: `.*a change, rename or drop of a collection expects the collection's options, its UUID or both`},
		{name: "a gap outside a collection change", op: model.OpModifyIndex, collection: "users", index: "a_1", body: `{"hidden":true}`, gap: true, uuid: true, spec: aKey,
			want: `.*only a collection modification lowers the validation level`},
		{name: "an index specification without its name", op: model.OpCreateIndex, collection: "users", index: "a_1", body: `{"key":{"a":{"$numberInt":"1"}}}`, uuid: true,
			want: `.*an index specification names its index`},
		{name: "a capped limit removed", op: model.OpModifyCollection, collection: "logs", body: `{"cappedMax":{"$numberInt":"0"}}`, uuid: true,
			want: `.*cappedMax is a positive integer`},
		{name: "a capped size below one byte", op: model.OpModifyCollection, collection: "logs", body: `{"cappedSize":{"$numberLong":"-1"}}`, uuid: true,
			want: `.*cappedSize is a positive integer`},
		{name: "a gap on a created collection", op: model.OpCreateCollection, collection: "users", body: `{}`, gap: true,
			want: `.*only a collection modification lowers the validation level`},
		{name: "a rebuild that starts with a creation", op: model.OpCreateIndex, collection: "users", index: "a_1", body: aKey, rebuild: true, uuid: true,
			want: `.*only an index drop is the first step of a rebuild`},
		{name: "a rebuild of a collection", op: model.OpDropCollection, collection: "users", rebuild: true, uuid: true,
			want: `.*only an index drop is the first step of a rebuild`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			err := test.build(c).Validate()

			c.Assert(err, qt.ErrorMatches, test.want)
		})
	}
}
