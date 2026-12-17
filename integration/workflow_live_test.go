//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// schema is a database declared from nothing: every collection shape the
// provider models, views over collections and over a view, and every index
// kind and option. The time-series collection declares no index, since the
// provider does not manage those.
var schema = append(append([]declaration(nil), roundTrip...),
	declaration{kind: model.KindCollection, name: "weather", doc: `{"timeseries":{"timeField":"t","metaField":"m","granularity":"hours"},"expireAfterSeconds":{"$numberInt":"86400"}}`},
	declaration{kind: model.KindCollection, name: "clustered", doc: `{"clusteredIndex":{"key":{"_id":{"$numberInt":"1"}},"unique":true,"name":"byId"}}`},
	declaration{kind: model.KindView, name: "adult_events", doc: `{"viewOn":"events","pipeline":[{"$lookup":{"from":"adults","localField":"user","foreignField":"_id","as":"who"}}]}`},
)

// A database declared from nothing is planned, rendered and executed, and a
// second plan against it is empty: what the provider creates inspects back
// as its declaration.
func TestDeclareApplyLive(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)

	steps := h.apply(c, schema)

	c.Assert(steps, qt.HasLen, len(schema))
	h.converged(c, schema)
}

// changed is a second declaration of the database held declares: one
// change of each kind collMod and the index commands make.
var changed = []declaration{
	{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"moderate","validationAction":"warn"}`},
	{kind: model.KindCollection, name: "fixed", doc: `{"capped":true,"size":{"$numberInt":"32768"}}`},
	{kind: model.KindCollection, name: "missing", doc: `{}`},
	{kind: model.KindIndex, collection: "users", name: "by_email", doc: `{"key":{"email":{"$numberInt":"1"}},"unique":true}`},
	{kind: model.KindIndex, collection: "users", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"120"}}`},
	{kind: model.KindIndex, collection: "users", name: "seen_1", doc: `{"key":{"seen":{"$numberInt":"1"}},"hidden":true}`},
	{kind: model.KindIndex, collection: "users", name: "old_1", doc: `{"key":{"old":{"$numberInt":"-1"}}}`},
	{kind: model.KindIndex, collection: "missing", name: "k_1", doc: `{"key":{"k":{"$numberInt":"1"}}}`},
	{kind: model.KindView, name: "active", doc: `{"viewOn":"users","pipeline":[{"$match":{"active":false}}]}`},
	{kind: model.KindView, name: "recent", doc: `{"viewOn":"missing","pipeline":[{"$unionWith":{"coll":"active","pipeline":[{"$limit":{"$numberInt":"5"}}]}}]}`},
	gone(declaration{kind: model.KindCollection, name: "stale"}),
	gone(declaration{kind: model.KindIndex, collection: "users", name: "email_1"}),
}

// A database the server holds is brought to another declaration through
// collMod, index replacement and renames, a capped size lowered, views
// changed and created, and a collection dropped, in an order the server
// accepts; a second plan is empty. The objects the declaration leaves out
// are still there, unchanged. The renamed index keeps its key, so the
// old one is dropped before the new one is created (IndexOptionsConflict
// otherwise, measured on 8.0.40 and 9.0.9).
func TestChangeApplyLive(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)
	for _, d := range held {
		h.server.must(c, h.database, d.command(c))
	}

	steps := h.apply(c, changed)

	c.Assert(steps, qt.DeepEquals, []string{
		"0.0 modifyCollection DESTRUCTIVE",
		"1.0 createCollection ADDITIVE",
		"2.0 dropCollection DESTRUCTIVE",
		"3.0 modifyCollection BEHAVIORAL",
		"4.0 modifyView BEHAVIORAL",
		"5.0 createView ADDITIVE",
		"6.0 createIndex ADDITIVE",
		"7.0 modifyIndex BEHAVIORAL",
		"9.0 dropIndex BEHAVIORAL",
		"8.0 createIndex BEHAVIORAL",
		"10.0 dropIndex BEHAVIORAL",
		"10.1 createIndex ADDITIVE",
		"11.0 modifyIndex BEHAVIORAL",
	})
	h.converged(c, append(append([]declaration(nil), changed...), undeclared...))
}

// A collection with an index the declaration makes unique.
var beforeUnique = []declaration{
	{kind: model.KindCollection, name: "users", doc: `{}`},
	{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`},
}

var unique = []declaration{
	{kind: model.KindCollection, name: "users", doc: `{}`},
	{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}},"unique":true}`},
}

// An index is made unique by two collMod steps, prepareUnique and then
// unique. Over documents that share a key the second step is refused: the
// first stays applied, and the reason quotes no document.
func TestUniqueConversionLive(t *testing.T) {
	for _, tc := range []struct {
		name      string
		documents string
		outcome   string
	}{
		{name: "distinct keys", documents: `[{"email":"a"},{"email":"b"}]`, outcome: "APPLIED 2"},
		{name: "shared keys", documents: `[{"email":"a"},{"email":"a"}]`, outcome: `PARTIAL 1: modifyIndex of index "email_1" on collection "users": ` +
			`the server refused the command (CannotConvertIndexToUnique, 359): documents share a key; the index stays prepared and refuses new duplicates until they are resolved`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			for _, d := range beforeUnique {
				h.server.must(c, h.database, d.command(c))
			}
			h.server.insert(c, h.database, "users", tc.documents)

			steps, result := h.run(c, unique)

			c.Assert(steps, qt.DeepEquals, []string{"0.0 modifyIndex BEHAVIORAL", "0.1 modifyIndex BEHAVIORAL"})
			c.Assert(result, qt.Equals, tc.outcome)
		})
	}
}

// strictOrders is a collection with a validator at the strict level, and
// constrained the same collection at the constraint level.
var (
	strictOrders  = []declaration{{kind: model.KindCollection, name: "orders", doc: `{"validator":{"$jsonSchema":{"required":["a"]}},"validationLevel":"strict"}`}}
	constrained   = []declaration{{kind: model.KindCollection, name: "orders", doc: `{"validator":{"$jsonSchema":{"required":["a"]}},"validationLevel":"constraint"}`}}
	reconstrained = []declaration{{kind: model.KindCollection, name: "orders", doc: `{"validator":{"$jsonSchema":{"required":["a"],"properties":{"a":{"bsonType":"int"}}}},` +
		`"validationLevel":"constraint"}`}}
)

// What each line does with the constraint level: 9.0 takes it in steps, and
// 8.0 refuses the batch before its first command, so the collection keeps
// what it held.
var (
	constraintSteps = map[string][]string{
		"8.0": {"0.0 modifyCollection BEHAVIORAL", "0.1 modifyCollection BEHAVIORAL"},
		"9.0": {"0.0 modifyCollection BEHAVIORAL", "0.1 modifyCollection BEHAVIORAL"},
	}
	constraintOutcome = map[string]string{
		"8.0": `NOT_APPLIED 0: modifyCollection of collection "orders" is unavailable on this server: it needs MongoDB 9.0 or later, and the server is 8.0`,
		"9.0": "APPLIED 2",
	}
	constraintHeld = map[string][]declaration{"8.0": strictOrders, "9.0": constrained}
	// Changing the validator under the constraint level lowers the level
	// first: between that step and the last one the collection enforces
	// strict, so documents the constraint level would refuse are accepted.
	revalidateSteps = map[string][]string{
		"8.0": {"0.0 modifyCollection BEHAVIORAL", "0.1 modifyCollection BEHAVIORAL", "0.2 modifyCollection BEHAVIORAL"},
		"9.0": {"0.0 modifyCollection DESTRUCTIVE", "0.1 modifyCollection BEHAVIORAL", "0.2 modifyCollection BEHAVIORAL", "0.3 modifyCollection BEHAVIORAL"},
	}
	revalidateOutcome = map[string]string{
		"8.0": `NOT_APPLIED 0: modifyCollection of collection "orders" is unavailable on this server: it needs MongoDB 9.0 or later, and the server is 8.0`,
		"9.0": "APPLIED 4",
	}
	revalidateHeld = map[string][]declaration{"8.0": strictOrders, "9.0": reconstrained}
)

// The constraint level of MongoDB 9.0 is reached through
// prepareConstraintValidationLevel, and a validator under it changes
// through the strict level and back. The plan is the same on both lines;
// execution checks the server's version and feature compatibility version
// before the first command.
func TestConstraintLevelLive(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)
	h.server.must(c, h.database, strictOrders[0].command(c))
	h.server.insert(c, h.database, "orders", `[{"a":{"$numberInt":"1"}}]`)

	steps, result := h.run(c, constrained)

	c.Assert(steps, qt.DeepEquals, constraintSteps[h.server.line])
	c.Assert(result, qt.Equals, constraintOutcome[h.server.line])
	h.converged(c, constraintHeld[h.server.line])

	steps, result = h.run(c, reconstrained)

	c.Assert(steps, qt.DeepEquals, revalidateSteps[h.server.line])
	c.Assert(result, qt.Equals, revalidateOutcome[h.server.line])
	h.converged(c, revalidateHeld[h.server.line])
}

// staleHeld is what the server holds when a plan is made, and again after
// the collection is dropped and created anew before the plan executes.
var staleHeld = []declaration{
	{kind: model.KindCollection, name: "users", doc: `{"validator":{"email":{"$exists":true}}}`},
	{kind: model.KindIndex, collection: "users", name: "old_1", doc: `{"key":{"old":{"$numberInt":"1"}}}`},
}

// A unit that targets a collection carries the UUID the plan read. When the
// collection is dropped and created again between plan and execution, the
// server refuses the command and nothing changes.
func TestStaleCollectionLive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared []declaration
		outcome  string
	}{
		{
			name: "collMod",
			declared: []declaration{
				{kind: model.KindCollection, name: "users", doc: `{"validator":{"email":{"$type":"string"}}}`},
				staleHeld[1],
			},
			outcome: `NOT_APPLIED 0: modifyCollection of collection "users": the server refused the command (CollectionUUIDMismatch, 361): ` +
				`the collection was dropped or replaced since the plan read it (CollectionUUIDMismatch); plan again`,
		},
		{
			name:     "createIndexes",
			declared: append(append([]declaration(nil), staleHeld...), declaration{kind: model.KindIndex, collection: "users", name: "new_1", doc: `{"key":{"new":{"$numberInt":"1"}}}`}),
			outcome: `NOT_APPLIED 0: createIndex of index "new_1" on collection "users": the server refused the command (CollectionUUIDMismatch, 361): ` +
				`the collection was dropped or replaced since the plan read it (CollectionUUIDMismatch); plan again`,
		},
		{
			name:     "dropIndexes",
			declared: []declaration{staleHeld[0], gone(staleHeld[1])},
			outcome: `NOT_APPLIED 0: dropIndex of index "old_1" on collection "users": the server refused the command (CollectionUUIDMismatch, 361): ` +
				`the collection was dropped or replaced since the plan read it (CollectionUUIDMismatch); plan again`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			for _, d := range staleHeld {
				h.server.must(c, h.database, d.command(c))
			}
			planned := h.plan(c, h.declared(c, tc.declared))
			units := h.render(c, planned)
			h.server.must(c, h.database, bson.D{{Key: "drop", Value: "users"}})
			for _, d := range staleHeld {
				h.server.must(c, h.database, d.command(c))
			}

			execution, err := h.execute(c.Context(), units)

			c.Assert(outcome(c, execution, err), qt.Equals, tc.outcome)
			h.converged(c, staleHeld)
		})
	}
}
