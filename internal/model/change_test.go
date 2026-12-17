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
		{"an unknown action", model.KindCollection, encode(bson.D{{Key: "action", Value: "rename"}, {Key: "after", Value: doc}})},
		{"a replace of a collection", model.KindCollection, encode(bson.D{{Key: "action", Value: "replace"}, {Key: "before", Value: doc}, {Key: "after", Value: doc}, {Key: "fields", Value: bson.A{"x"}}})},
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

// Dropping a collection removes its documents, and so may a lower limit on
// a capped collection; nothing else the provider plans removes stored
// data, and nothing changes a privilege.
func TestChangeSemantics(t *testing.T) {
	for _, test := range []struct {
		name          string
		kind, action  string
		fields        []string
		impact        protocol.ChangeSemantics_Impact
		replaces, rem bool
	}{
		{"creating a collection", model.KindCollection, model.ActionCreate, nil, protocol.ChangeSemantics_ADDITIVE, false, false},
		{"dropping a collection", model.KindCollection, model.ActionDrop, nil, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"modifying a collection", model.KindCollection, model.ActionModify, []string{"validator"}, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"resizing a capped collection", model.KindCollection, model.ActionModify, []string{"validator", "size"}, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"limiting a capped collection", model.KindCollection, model.ActionModify, []string{"max"}, protocol.ChangeSemantics_DESTRUCTIVE, false, true},
		{"modifying an index", model.KindIndex, model.ActionModify, []string{"max"}, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"dropping a view", model.KindView, model.ActionDrop, nil, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"dropping an index", model.KindIndex, model.ActionDrop, nil, protocol.ChangeSemantics_BEHAVIORAL, false, false},
		{"replacing an index", model.KindIndex, model.ActionReplace, nil, protocol.ChangeSemantics_BEHAVIORAL, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			semantics := model.Change{Action: test.action, Fields: test.fields}.Semantics(test.kind)

			c.Assert(semantics.GetImpact(), qt.Equals, test.impact)
			c.Assert(semantics.GetReplacesOwner(), qt.Equals, test.replaces)
			c.Assert(semantics.GetRemovesState(), qt.Equals, test.rem)
			c.Assert(semantics.GetAccess(), qt.Equals, protocol.ChangeSemantics_UNCHANGED)
			c.Assert(semantics.GetReason(), qt.Not(qt.Equals), "")
		})
	}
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
	})
	models[0].Kind = "changed"
	c.Assert(model.Model(model.KindCollection, protocol.ValueInput_DESIRED), qt.CmpEquals(protocmp.Transform()), model.ValueModels()[0])
	c.Assert(model.Model(model.KindCollection, protocol.ValueInput_CHANGE), qt.IsNil)
}
