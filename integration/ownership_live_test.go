//go:build integration

package integration_test

import (
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// ownedHeld is what the server holds before a test of what a declaration
// owns: a collection with a unique, a TTL and a plain index, a second
// collection with an index, and a view.
var (
	ownedUsers = declaration{kind: model.KindCollection, name: "users", doc: `{}`}
	ownedEmail = declaration{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}},"unique":true}`}
	ownedAt    = declaration{kind: model.KindIndex, collection: "users", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"60"}}`}
	ownedName  = declaration{kind: model.KindIndex, collection: "users", name: "name_1", doc: `{"key":{"name":{"$numberInt":"1"}}}`}
	ownedLogs  = declaration{kind: model.KindCollection, name: "logs", doc: `{}`}
	ownedLogAt = declaration{kind: model.KindIndex, collection: "logs", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}}}`}
	ownedView  = declaration{kind: model.KindView, name: "names", doc: `{"viewOn":"users","pipeline":[]}`}
	ownedHeld  = []declaration{ownedUsers, ownedEmail, ownedAt, ownedName, ownedLogs, ownedLogAt, ownedView}
)

// A declaration changes what it declares and drops only what it declares
// absent, or the indexes of a collection that owns all of them. Dropping a
// unique index removes an integrity guarantee and dropping a TTL index
// changes how long documents are kept, so both are destructive; the _id
// index is never dropped. What the declaration leaves out stays.
func TestOwnershipLive_HappyPath(t *testing.T) {
	allIndexes := ownedUsers
	allIndexes.allIndexes = true
	for _, tc := range []struct {
		name     string
		declared []declaration
		steps    []string
		left     []declaration
	}{
		{
			name:     "absent objects",
			declared: []declaration{ownedUsers, gone(ownedEmail), gone(ownedAt), gone(ownedName), gone(ownedView)},
			steps:    []string{"0.0 dropView BEHAVIORAL", "1.0 dropIndex DESTRUCTIVE", "2.0 dropIndex DESTRUCTIVE", "3.0 dropIndex BEHAVIORAL"},
			left:     []declaration{ownedUsers, ownedLogs, ownedLogAt},
		},
		{
			name:     "an absent collection with its indexes",
			declared: []declaration{gone(ownedLogs)},
			steps:    []string{"0.0 dropCollection DESTRUCTIVE"},
			left:     []declaration{ownedUsers, ownedEmail, ownedAt, ownedName, ownedView},
		},
		{
			name:     "a collection that owns all its indexes",
			declared: []declaration{allIndexes, ownedName},
			steps:    []string{"0.0 dropIndex DESTRUCTIVE", "1.0 dropIndex DESTRUCTIVE"},
			left:     []declaration{allIndexes, ownedName, ownedLogs, ownedLogAt, ownedView},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			h.create(c, ownedHeld)

			steps := h.apply(c, tc.declared)

			c.Assert(steps, qt.DeepEquals, tc.steps)
			h.converged(c, tc.left)
		})
	}
}

// A declaration that leaves objects out, or declares absent what the
// server does not hold, plans nothing.
func TestOwnershipLive_NothingToDo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared []declaration
	}{
		{name: "objects left out", declared: []declaration{ownedUsers, ownedName}},
		{name: "absent objects the server does not hold", declared: []declaration{ownedUsers,
			gone(declaration{kind: model.KindCollection, name: "never"}),
			gone(declaration{kind: model.KindIndex, collection: "users", name: "never_1"}),
			gone(declaration{kind: model.KindView, name: "never_view"}),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			h.create(c, ownedHeld)

			changes := compareModels(c, h.client, h.database, h.declared(c, tc.declared), h.inspected(c))

			c.Assert(changes, qt.HasLen, 0)
			h.converged(c, ownedHeld)
		})
	}
}

// encrypted creates a collection with Queryable Encryption, which a client
// with the keys normally does: the server takes encryptedFields on a replica
// set without a key vault, and a standalone server refuses it. The data
// key's UUID is never read.
var (
	encrypted = bson.D{{Key: "create", Value: "secrets"}, {Key: "encryptedFields", Value: bson.D{{Key: "fields", Value: bson.A{bson.D{
		{Key: "path", Value: "ssn"}, {Key: "bsonType", Value: "string"},
		{Key: "keyId", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: []byte("0123456789abcdef")}},
	}}}}}}
	encryptedReason = "the collection uses Queryable Encryption (encryptedFields), which the provider does not model; it is never changed or dropped"
	// encryptedCode is the code the server refuses encrypted with, by
	// topology (8.0.40, 9.0.9).
	encryptedCode = map[string]int{"replicaset": 0, "standalone": 6346402}
	// encryptedChanges is what a declaration of the collection, and one
	// that declares it absent, compare to, by topology: undecided where the
	// collection exists, since the provider does not describe it, and as on
	// any server without it otherwise.
	encryptedChanges = map[string][]string{
		"replicaset": {
			"undecided collection secrets: it is declared absent, and the inspection does not describe it: " + encryptedReason,
			"undecided collection secrets: the inspection does not describe it: " + encryptedReason,
		},
		"standalone": {"create collection secrets"},
	}
)

// A collection with Queryable Encryption is inspected as one the provider
// cannot describe, with the reason, so a declaration of it, or of its
// absence, is undecided, and one that leaves it out leaves it alone with
// the state collections beside it.
func TestQueryableEncryptionLive(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)
	h.create(c, []declaration{ownedUsers})
	_, err := h.server.run(c, h.database, encrypted)
	c.Assert(commandCode(err), qt.Equals, encryptedCode[h.server.topology])
	before := h.server.collections(c, h.database)
	secrets := declaration{kind: model.KindCollection, name: "secrets", doc: `{}`}

	declared := compareModels(c, h.client, h.database, h.declared(c, []declaration{ownedUsers, secrets}), h.inspected(c))
	absent := compareModels(c, h.client, h.database, h.declared(c, []declaration{ownedUsers, gone(secrets)}), h.inspected(c))
	left := compareModels(c, h.client, h.database, h.declared(c, []declaration{ownedUsers}), h.inspected(c))

	c.Assert(merged(declared, absent), qt.DeepEquals, encryptedChanges[h.server.topology])
	c.Assert(left, qt.HasLen, 0)
	c.Assert(h.server.collections(c, h.database), qt.ContentEquals, before)
}

// commandCode returns the code a server refused a command with, 0 when it
// ran, and -1 when it failed without a code.
func commandCode(err error) int {
	var server mongo.ServerError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &server) && len(server.ErrorCodes()) != 0:
		return server.ErrorCodes()[0]
	default:
		return -1
	}
}
