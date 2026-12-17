//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// lowered is the feature compatibility version below each line's own, which
// setFeatureCompatibilityVersion takes with confirm (8.0.40, 9.0.9).
var lowered = map[string]string{"8.0": "7.0", "9.0": "8.0"}

// lowerFeatureCompatibility sets the server's feature compatibility version
// to the one below its line, and sets it back when the test ends. It
// changes the whole server, so no other test may run beside it; the live
// suite runs its tests one at a time.
func (s server) lowerFeatureCompatibility(c *qt.C) {
	c.Helper()
	set := func(version string) bson.D {
		return bson.D{{Key: "setFeatureCompatibilityVersion", Value: version}, {Key: "confirm", Value: true}}
	}
	s.must(c, "admin", set(lowered[s.line]))
	c.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c.Check(s.client.Database("admin").RunCommand(ctx, set(s.line)).Err(), qt.IsNil)
	})
}

// loweredRefusal is why a batch that needs 9.0 is refused on each line with
// its feature compatibility version lowered: 8.0 is too old whatever its
// version, and 9.0 refuses at 8.0.
var loweredRefusal = map[string]string{
	"8.0": " is unavailable on this server: it needs MongoDB 9.0 or later, and the server is 8.0",
	"9.0": " is unavailable at this server's feature compatibility version: it needs 9.0, and the server's is 8.0",
}

// A declaration that needs 9.0, on a 9.0 server whose feature compatibility
// version is 8.0, is refused before the first command: MongoDB would refuse
// the constraint level and the errorAndLog action with InvalidOptions, and
// a batch must not stop part way for it. Nothing changes.
func TestFeatureCompatibilityLive(t *testing.T) {
	audit := declaration{kind: model.KindCollection, name: "audit", doc: `{"validator":{"$jsonSchema":{"required":["a"]}},"validationAction":"errorAndLog"}`}
	for _, tc := range []struct {
		name      string
		declared  []declaration
		operation string
	}{
		{name: "the constraint level", declared: constrained, operation: `modifyCollection of collection "orders"`},
		{
			name:      "the errorAndLog action",
			declared:  []declaration{{kind: model.KindCollection, name: "orders", doc: `{"validator":{"$jsonSchema":{"required":["a"]}},"validationLevel":"strict","validationAction":"errorAndLog"}`}},
			operation: `modifyCollection of collection "orders"`,
		},
		{name: "a new collection with the errorAndLog action", declared: append([]declaration{audit}, strictOrders...), operation: `createCollection of collection "audit"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			h.create(c, strictOrders)
			h.server.lowerFeatureCompatibility(c)

			_, result := h.run(c, tc.declared)

			c.Assert(result, qt.Equals, "NOT_APPLIED 0: "+tc.operation+loweredRefusal[h.server.line])
			c.Assert(h.server.featureCompatibility(c), qt.Equals, lowered[h.server.line])
			h.converged(c, strictOrders)
		})
	}
}

// What a validator change under the constraint level does over a document
// the new validator refuses, by line: 9.0 lowers the level, changes the
// validator and prepares, and the last step fails, leaving the collection
// at the strict level, prepared, with the new validator; 8.0 runs nothing.
// Once the document is corrected, a plan from that state finishes the
// change.
var (
	invalidOutcome = map[string]string{
		"8.0": `NOT_APPLIED 0: modifyCollection of collection "orders" is unavailable on this server: it needs MongoDB 9.0 or later, and the server is 8.0`,
		"9.0": `PARTIAL 3: modifyCollection of collection "orders": the server refused the command (Location12370902, 12370902): ` +
			`documents do not satisfy the validator; the collection stays at the strict level, prepared, with the validator the plan set, until they are corrected`,
	}
	invalidLeft = map[string]string{
		"8.0": `{"validator":{"$jsonSchema":{"required":["a"]}},"validationLevel":"strict","validationAction":"error"}`,
		"9.0": `{"validator":{"$jsonSchema":{"required":["a"],"properties":{"a":{"bsonType":"int"}}}},"validationLevel":"strict","validationAction":"error","prepareConstraintValidationLevel":true}`,
	}
	correctedSteps = map[string][]string{
		"8.0": {"0.0 modifyCollection BEHAVIORAL", "0.1 modifyCollection BEHAVIORAL"},
		"9.0": {"0.0 modifyCollection BEHAVIORAL"},
	}
	correctedOutcome = map[string]string{
		"8.0": invalidOutcome["8.0"],
		"9.0": "APPLIED 1",
	}
)

// A validator change under the constraint level meets a document the new
// validator refuses. The steps before the failing one stay applied, the
// state they leave is the one the documentation names, and the reason
// quotes no document.
func TestConstraintLevelLive_InvalidDocuments(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)
	h.create(c, strictOrders)
	h.server.insert(c, h.database, "orders", `[{"a":{"$numberInt":"1"}}]`)
	h.run(c, constrained)
	h.server.insert(c, h.database, "orders", `[{"_id":"text","a":"text"}]`)

	steps, result := h.run(c, reconstrained)

	c.Assert(steps, qt.DeepEquals, revalidateSteps[h.server.line])
	c.Assert(result, qt.Equals, invalidOutcome[h.server.line])
	c.Assert(h.server.collectionOptions(c, h.database, "orders"), qt.Equals, invalidLeft[h.server.line])

	h.server.must(c, h.database, bson.D{{Key: "delete", Value: "orders"}, {Key: "deletes", Value: bson.A{bson.D{{Key: "q", Value: bson.D{{Key: "_id", Value: "text"}}}, {Key: "limit", Value: 0}}}}})
	steps, result = h.run(c, reconstrained)

	c.Assert(steps, qt.DeepEquals, correctedSteps[h.server.line])
	c.Assert(result, qt.Equals, correctedOutcome[h.server.line])
}

// collectionOptions returns the options listCollections reports for a
// collection, as relaxed Extended JSON.
func (s server) collectionOptions(c *qt.C, database, collection string) string {
	c.Helper()
	specs, err := s.client.Database(database).ListCollectionSpecifications(c.Context(), bson.D{{Key: "name", Value: collection}})
	c.Assert(err, qt.IsNil)
	c.Assert(specs, qt.HasLen, 1)
	text, err := bson.MarshalExtJSON(specs[0].Options, false, false)
	c.Assert(err, qt.IsNil)
	return string(text)
}
