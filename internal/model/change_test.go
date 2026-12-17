package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

func TestDecodeChange_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	before := ejson(c, `{"options":{}}`)
	after := ejson(c, `{"options":{"validationLevel":"moderate"}}`)
	for _, test := range []struct {
		name   string
		kind   string
		change model.Change
	}{
		{"a create", model.KindCollection, model.Change{Action: model.ActionCreate, After: after}},
		{"a drop", model.KindView, model.Change{Action: model.ActionDrop, Before: before}},
		{"a modify", model.KindCollection, model.Change{Action: model.ActionModify, Before: before, After: after, Fields: []string{"validationLevel"}}},
		{"a replace of an index", model.KindIndex, model.Change{Action: model.ActionReplace, Before: before, After: after, Fields: []string{"key"}}},
		{"a rename", model.KindCollection, model.Change{Action: model.ActionRename, Before: before, After: before, From: "users", To: "people"}},
		{"a rename that changes the collection too", model.KindCollection, model.Change{Action: model.ActionRename, Before: before, After: after,
			Fields: []string{"validationLevel"}, From: "users", To: "people"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			payload, err := test.change.Payload()
			c.Assert(err, qt.IsNil)

			change, err := model.DecodeChange(test.kind, payload)

			c.Assert(err, qt.IsNil)
			c.Assert(change, qt.DeepEquals, test.change)
		})
	}
}

func TestDecodeChange_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	doc := ejson(c, `{"options":{}}`)
	encode := func(d bson.D) []byte {
		payload, err := codec.EncodePayload(d)
		c.Assert(err, qt.IsNil)
		return payload
	}
	for _, test := range []struct {
		name    string
		kind    string
		payload []byte
	}{
		{"no action", model.KindCollection, encode(bson.D{{Key: "after", Value: doc}})},
		{"an unknown action", model.KindCollection, encode(bson.D{{Key: "action", Value: "move"}, {Key: "after", Value: doc}})},
		{"a rename of a view", model.KindView, encode(bson.D{{Key: "action", Value: "rename"}, {Key: "before", Value: doc}, {Key: "after", Value: doc},
			{Key: "from", Value: "a"}, {Key: "to", Value: "b"}})},
		{"a rename without its old name", model.KindCollection, encode(bson.D{{Key: "action", Value: "rename"}, {Key: "before", Value: doc}, {Key: "after", Value: doc},
			{Key: "to", Value: "b"}})},
		{"a rename to its own name", model.KindCollection, encode(bson.D{{Key: "action", Value: "rename"}, {Key: "before", Value: doc}, {Key: "after", Value: doc},
			{Key: "from", Value: "a"}, {Key: "to", Value: "a"}})},
		{"a rename without its value before", model.KindCollection, encode(bson.D{{Key: "action", Value: "rename"}, {Key: "after", Value: doc},
			{Key: "from", Value: "a"}, {Key: "to", Value: "b"}})},
		{"names on a drop", model.KindCollection, encode(bson.D{{Key: "action", Value: "drop"}, {Key: "before", Value: doc}, {Key: "from", Value: "a"}})},
		{"a replace of a collection", model.KindCollection, encode(bson.D{{Key: "action", Value: "replace"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "fields", Value: bson.A{"x"}}})},
		{"a replace of a view", model.KindView, encode(bson.D{{Key: "action", Value: "replace"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "fields", Value: bson.A{"x"}}})},
		{"a create with a value before", model.KindView, encode(bson.D{{Key: "action", Value: "create"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}})},
		{"a drop with a value after", model.KindView, encode(bson.D{{Key: "action", Value: "drop"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}})},
		{"a modify without fields", model.KindIndex, encode(bson.D{{Key: "action", Value: "modify"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}})},
		{"fields that are not names", model.KindIndex, encode(bson.D{{Key: "action", Value: "modify"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "fields", Value: bson.A{int32(1)}}})},
		{"fields that are not an array", model.KindIndex, encode(bson.D{{Key: "action", Value: "modify"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "fields", Value: "key"}})},
		{"a value that is not a document", model.KindIndex, encode(bson.D{{Key: "action", Value: "create"}, {Key: "after", Value: "x"}})},
		{"an unknown key", model.KindIndex, encode(bson.D{{Key: "action", Value: "create"}, {Key: "after", Value: doc}, {Key: "why", Value: "x"}})},
		{"bytes that are not BSON", model.KindIndex, []byte("x")},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			change, err := model.DecodeChange(test.kind, test.payload)

			c.Assert(err, qt.ErrorIs, model.ErrPayload)
			c.Assert(change, qt.DeepEquals, model.Change{})
		})
	}
}

// A rename moves a collection between two names a schema may hold, and the
// change says which name is not one.
func TestDecodeChange_RenameNames(t *testing.T) {
	c := testcheck.New(t)
	doc := ejson(c, `{"options":{}}`)
	for _, test := range []struct {
		name, from, to, want string
	}{
		{"to a namespace MongoDB manages", "a", "system.views", `.*"system.views" is a namespace MongoDB manages; no rename moves it`},
		{"from the provider's storage", "ptah.history", "b", `.*"ptah.history" holds the provider's migration state; no rename moves it`},
		{"to a name that is no collection name", "a", "b$c", `.*collection name "b\$c" contains a character MongoDB refuses`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			payload, err := codec.EncodePayload(bson.D{{Key: "action", Value: "rename"}, {Key: "before", Value: doc}, {Key: "after", Value: doc},
				{Key: "from", Value: test.from}, {Key: "to", Value: test.to}})
			c.Assert(err, qt.IsNil)

			change, err := model.DecodeChange(model.KindCollection, payload)

			c.Assert(err, qt.ErrorMatches, test.want)
			c.Assert(change, qt.DeepEquals, model.Change{})
		})
	}
}

// Dropping a collection removes its documents, and so may a lower limit on
// a capped collection; nothing else the provider plans removes stored
// data, and nothing changes a privilege.
func TestChangeSemantics(t *testing.T) {
	const (
		strict     = `{"options":{"validator":{"a":{"$exists":true}}}}`
		constraint = `{"options":{"validator":{"a":{"$exists":true}},"validationLevel":"constraint"}}`
		tightened  = `{"options":{"validator":{"b":{"$exists":true}},"validationLevel":"constraint"}}`
		capped     = `{"options":{"capped":true,"size":{"$numberInt":"4096"},"max":{"$numberInt":"10"}}}`
		smaller    = `{"options":{"capped":true,"size":{"$numberInt":"2048"},"max":{"$numberInt":"10"}}}`
		larger     = `{"options":{"capped":true,"size":{"$numberInt":"8192"}}}`
		fewer      = `{"options":{"capped":true,"size":{"$numberInt":"4096"},"max":{"$numberInt":"5"}}}`
		plain      = `{"spec":{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}}`
		ttl        = `{"spec":{"key":{"a":{"$numberInt":"1"}},"name":"a_1","expireAfterSeconds":{"$numberInt":"60"}}}`
		longer     = `{"spec":{"key":{"a":{"$numberInt":"1"}},"name":"a_1","expireAfterSeconds":{"$numberInt":"120"}}}`
		unique     = `{"spec":{"key":{"a":{"$numberInt":"1"}},"name":"a_1","unique":true}}`
		hidden     = `{"spec":{"key":{"a":{"$numberInt":"1"}},"name":"a_1","hidden":true}}`
	)
	for _, test := range []struct {
		name          string
		kind, action  string
		before, after string
		impact        protocol.ChangeSemantics_Impact
		replaces, rem bool
	}{
		{"creating a collection", model.KindCollection, model.ActionCreate, "", strict, protocol.ChangeSemantics_ADDITIVE, false, false},
		{"dropping a collection", model.KindCollection, model.ActionDrop, strict, "", protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"changing a validator", model.KindCollection, model.ActionModify, strict, constraint, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"changing a constrained validator", model.KindCollection, model.ActionModify, constraint, tightened, protocol.ChangeSemantics_DESTRUCTIVE, false, false},
		{"lowering the constraint level", model.KindCollection, model.ActionModify, constraint, strict, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"shrinking a capped collection", model.KindCollection, model.ActionModify, capped, smaller, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"lowering a capped document limit", model.KindCollection, model.ActionModify, capped, fewer, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"limiting an unlimited capped collection", model.KindCollection, model.ActionModify, larger, capped, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"growing a capped collection", model.KindCollection, model.ActionModify, capped, larger, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"creating an index", model.KindIndex, model.ActionCreate, "", plain, protocol.ChangeSemantics_ADDITIVE, false, false},
		{"creating a TTL index", model.KindIndex, model.ActionCreate, "", ttl, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"creating a unique index", model.KindIndex, model.ActionCreate, "", unique, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"adding a TTL to an index", model.KindIndex, model.ActionModify, plain, ttl, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"shortening a TTL", model.KindIndex, model.ActionModify, longer, ttl, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"lengthening a TTL", model.KindIndex, model.ActionModify, ttl, longer, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"hiding an index", model.KindIndex, model.ActionModify, plain, hidden, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"dropping a view", model.KindView, model.ActionDrop, `{"options":{"viewOn":"a","pipeline":[]}}`, "", protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"dropping an index", model.KindIndex, model.ActionDrop, plain, "", protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"dropping a unique index", model.KindIndex, model.ActionDrop, unique, "", protocol.ChangeSemantics_DESTRUCTIVE, false, false},
		{"dropping a TTL index", model.KindIndex, model.ActionDrop, ttl, "", protocol.ChangeSemantics_DESTRUCTIVE, false, false},
		{"renaming a collection", model.KindCollection, model.ActionRename, strict, strict, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"renaming a capped collection and shrinking it", model.KindCollection, model.ActionRename, capped, smaller, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"replacing an index", model.KindIndex, model.ActionReplace, plain, unique, protocol.ChangeSemantics_BEHAVIORAL, true, false},
		{"replacing an index with a TTL one", model.KindIndex, model.ActionReplace, unique, ttl, protocol.ChangeSemantics_DESTRUCTIVE, true, true},
		{"replacing a unique index", model.KindIndex, model.ActionReplace, unique, plain, protocol.ChangeSemantics_DESTRUCTIVE, true, false},
		{"replacing a TTL index with one without a TTL", model.KindIndex, model.ActionReplace, ttl, plain, protocol.ChangeSemantics_DESTRUCTIVE, true, false},
		{"replacing a TTL index with one of a longer TTL", model.KindIndex, model.ActionReplace, ttl, longer, protocol.ChangeSemantics_DESTRUCTIVE, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			change := model.Change{Action: test.action, Before: optionalEJSON(c, test.before), After: optionalEJSON(c, test.after)}

			semantics := change.Semantics(test.kind)

			c.Assert(semantics.GetImpact(), qt.Equals, test.impact)
			c.Assert(semantics.GetReplacesOwner(), qt.Equals, test.replaces)
			c.Assert(semantics.GetRemovesState(), qt.Equals, test.rem)
			c.Assert(semantics.GetAccess(), qt.Equals, protocol.ChangeSemantics_UNCHANGED)
			c.Assert(semantics.GetReason(), qt.Not(qt.Equals), "")
		})
	}
}

// A host replaces a collection or a view as a leaf object: an index names
// its collection by namespace path, not as its parent, so replacing a
// collection would lose its indexes unless the plan created them again.
// Only an index is replaced: every change of another kind that would
// replace its object is refused, and none accepted replaces it.
func TestChangeSemantics_ReplacesOnlyAnIndex(t *testing.T) {
	c := testcheck.New(t)
	doc := ejson(c, `{"options":{}}`)
	payloads := map[string]bson.D{
		model.ActionCreate:  {{Key: "action", Value: model.ActionCreate}, {Key: "after", Value: doc}},
		model.ActionDrop:    {{Key: "action", Value: model.ActionDrop}, {Key: "before", Value: doc}},
		model.ActionModify:  {{Key: "action", Value: model.ActionModify}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "fields", Value: bson.A{"x"}}},
		model.ActionReplace: {{Key: "action", Value: model.ActionReplace}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "fields", Value: bson.A{"x"}}},
		model.ActionRename:  {{Key: "action", Value: model.ActionRename}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "from", Value: "a"}, {Key: "to", Value: "b"}},
	}
	got, want := make(map[string]bool), make(map[string]bool)
	for _, kind := range model.ObjectKinds {
		for action, payload := range payloads {
			encoded, err := codec.EncodePayload(payload)
			c.Assert(err, qt.IsNil)

			change, err := model.DecodeChange(kind, encoded)

			got[kind+" "+action] = err == nil && change.Semantics(kind).GetReplacesOwner()
			want[kind+" "+action] = kind == model.KindIndex && action == model.ActionReplace
		}
	}
	c.Assert(got, qt.DeepEquals, want)
}

// optionalEJSON parses text, and returns nil for the empty text of an
// absent operand.
func optionalEJSON(c *qt.C, text string) bson.Raw {
	c.Helper()
	if text == "" {
		return nil
	}
	return ejson(c, text)
}

// Each object kind has a desired and an observed model and a change model,
// each with a definition digest that matches its definition.
func TestValueModels(t *testing.T) {
	c := testcheck.New(t)

	models := model.ValueModels()

	var got []string
	for _, m := range models {
		got = append(got, m.GetKind()+" "+m.GetRepresentation().String())
	}
	c.Assert(got, qt.DeepEquals, []string{
		model.KindCollection + " DESIRED", model.KindCollection + " OBSERVED",
		model.KindView + " DESIRED", model.KindView + " OBSERVED",
		model.KindIndex + " DESIRED", model.KindIndex + " OBSERVED",
		model.ChangeCollection + " CHANGE", model.ChangeView + " CHANGE", model.ChangeIndex + " CHANGE",
		model.KindCollection + " OPERATION", model.KindView + " OPERATION", model.KindIndex + " OPERATION",
	})
	models[0].Kind = "changed"
	c.Assert(model.Model(model.KindCollection, protocol.ValueInput_DESIRED), qt.CmpEquals(protocmp.Transform()), model.ValueModels()[0])
	c.Assert(model.Model(model.KindCollection, protocol.ValueInput_CHANGE), qt.IsNil)
}
