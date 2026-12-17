//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// rekeyed are the indexes of ownedHeld with another key pattern, which
// collMod cannot change: a plain, a unique and a TTL index.
var (
	rekeyedName  = declaration{kind: model.KindIndex, collection: "users", name: "name_1", doc: `{"key":{"name":{"$numberInt":"1"},"at":{"$numberInt":"-1"}}}`}
	rekeyedEmail = declaration{kind: model.KindIndex, collection: "users", name: "email_1",
		doc: `{"key":{"email":{"$numberInt":"1"},"tenant":{"$numberInt":"1"}},"unique":true}`}
	rekeyedAt     = declaration{kind: model.KindIndex, collection: "users", name: "at_1", doc: `{"key":{"at":{"$numberInt":"-1"}},"expireAfterSeconds":{"$numberInt":"60"}}`}
	rekeyedTenant = declaration{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"tenant":{"$numberInt":"1"}},"unique":true}`}
	// rekeyedUsers are two users of one tenant, with distinct emails.
	rekeyedUsers = `[{"_id":"a","email":"a@example.com","tenant":"x"},{"_id":"b","email":"b@example.com","tenant":"x"}]`
)

// An index whose key pattern changes is replaced under its name: the drop
// runs first, since the server holds one index of a name, and the creation
// follows. The drop is rated by what lapses until the build ends: queries
// lose a plain index, a unique index stops refusing duplicates, and a TTL
// index stops expiring documents, so the last two are destructive. The
// documents stay.
func TestIndexReplacementLive_HappyPath(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared []declaration
		steps    []string
	}{
		{
			name:     "a plain index",
			declared: []declaration{ownedUsers, ownedEmail, ownedAt, rekeyedName},
			steps:    []string{"0.0 dropIndex BEHAVIORAL", "0.1 createIndex ADDITIVE"},
		},
		{
			name:     "a unique index",
			declared: []declaration{ownedUsers, rekeyedEmail, ownedAt, ownedName},
			steps:    []string{"0.0 dropIndex DESTRUCTIVE", "0.1 createIndex BEHAVIORAL"},
		},
		{
			name:     "a TTL index",
			declared: []declaration{ownedUsers, ownedEmail, rekeyedAt, ownedName},
			steps:    []string{"0.0 dropIndex DESTRUCTIVE", "0.1 createIndex DESTRUCTIVE"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			h.create(c, ownedHeld)
			h.server.insert(c, h.database, "users", rekeyedUsers)

			steps := h.apply(c, tc.declared)

			c.Assert(steps, qt.DeepEquals, tc.steps)
			h.converged(c, append(tc.declared, ownedLogs, ownedLogAt, ownedView))
			c.Assert(h.server.count(c, h.database, "users", bson.D{}), qt.Equals, int64(2))
		})
	}
}

// A unique index rebuilt on a key its documents share: the drop applies,
// the server refuses the build, and the collection is left without the
// index. Once the documents are corrected, the plan creates it.
func TestIndexReplacementLive_Duplicates(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)
	h.create(c, ownedHeld)
	h.server.insert(c, h.database, "users", rekeyedUsers)
	declared := []declaration{ownedUsers, rekeyedTenant, ownedAt, ownedName}

	steps, result := h.run(c, declared)

	c.Assert(steps, qt.DeepEquals, []string{"0.0 dropIndex DESTRUCTIVE", "0.1 createIndex BEHAVIORAL"})
	c.Assert(result, qt.Equals, `PARTIAL 1: createIndex of index "email_1" on collection "users": the server refused the command (DuplicateKey, 11000): `+
		`documents share the index's key, so it is not built; resolve them and plan again`)
	c.Assert(h.server.indexNames(c, h.database, "users"), qt.DeepEquals, []string{"_id_", "at_1", "name_1"})

	h.server.must(c, h.database, bson.D{{Key: "update", Value: "users"}, {Key: "updates", Value: bson.A{
		bson.D{{Key: "q", Value: bson.D{{Key: "_id", Value: "b"}}}, {Key: "u", Value: bson.D{{Key: "$set", Value: bson.D{{Key: "tenant", Value: "y"}}}}}},
	}}})
	steps = h.apply(c, declared)

	c.Assert(steps, qt.DeepEquals, []string{"0.0 createIndex BEHAVIORAL"})
	h.converged(c, append(declared, ownedLogs, ownedLogAt, ownedView))
}
