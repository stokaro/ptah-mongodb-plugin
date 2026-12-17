//go:build integration

package integration_test

import (
	"encoding/base64"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// uuidJSON is a collection UUID as canonical Extended JSON.
func uuidJSON(uuid []byte) string {
	return `{"$binary": {"base64": "` + base64.StdEncoding.EncodeToString(uuid) + `", "subType": "04"}}`
}

// Each document operation applies, and the provider's record of a write in
// flight is gone once the server confirmed it.
func TestDocumentOperations_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	uuid := uuidJSON(server.collectionUUID(c, database, "users"))

	for _, text := range []string{
		`{"op": "insert", "collection": "users", "documents": [{"_id": {"$numberInt": "1"}, "name": "ann"}, {"_id": {"$numberInt": "2"}, "name": "bob"}, {"_id": {"$numberInt": "3"}, "name": "cid"}]}`,
		`{"op": "assert", "collection": "users", "collectionUUID": ` + uuid + `, "minServerVersion": "8.0", "minFeatureCompatibilityVersion": "8.0", "filter": {}, "count": {"$numberLong": "3"}}`,
		`{"op": "update", "collection": "users", "filter": {"_id": {"$numberInt": "1"}}, "update": {"$set": {"plan": "team"}}}`,
		`{"op": "update", "collection": "users", "filter": {"plan": {"$exists": false}}, "update": [{"$set": {"plan": "free", "upper": {"$toUpper": "$name"}}}], "multi": true}`,
		`{"op": "assert", "collection": "users", "filter": {"plan": "free"}, "expect": "exists"}`,
		`{"op": "delete", "collection": "users", "filter": {"plan": "free"}}`,
		`{"op": "delete", "collection": "users", "filter": {"name": {"$in": ["zed"]}}, "multi": true}`,
		`{"op": "assert", "collection": "users", "filter": {"name": "bob"}, "expect": "absent"}`,
	} {
		got := executed(c, client, session, unit(c, client, text))
		c.Assert(got, qt.DeepEquals, reported{Outcome: protocol.Execution_APPLIED, Applied: 1}, qt.Commentf("%s", text))
	}

	c.Assert(server.documents(c, database, "users"), qt.DeepEquals, []string{
		`{"name":"ann","plan":"team"}`,
		`{"name":"cid","plan":"free","upper":"CID"}`,
	})
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))
}

// A unit proven to change nothing is NOT_APPLIED with its reason, and leaves
// no record behind.
func TestDocumentOperations_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	server.must(c, database, bson.D{{Key: "create", Value: "strict"}, {Key: "validator", Value: bson.D{{Key: "n", Value: bson.D{{Key: "$lt", Value: 10}}}}}})
	server.must(c, database, bson.D{{Key: "create", Value: "active"}, {Key: "viewOn", Value: "users"}, {Key: "pipeline", Value: bson.A{}}})
	server.must(c, database, bson.D{{Key: "create", Value: "readings"}, {Key: "timeseries", Value: bson.D{{Key: "timeField", Value: "at"}}}})
	server.must(c, database, bson.D{{Key: "insert", Value: "users"}, {Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}}, bson.D{{Key: "_id", Value: 2}}}}})
	server.must(c, database, bson.D{{Key: "insert", Value: "strict"}, {Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: 1}, {Key: "n", Value: 1}}}}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	before := server.documents(c, database, "users")

	tests := []struct {
		name   string
		unit   string
		reason string
	}{
		{"a collection that does not exist", `{"op": "insert", "collection": "absent", "documents": [{}]}`, `the collection does not exist; a document operation never creates a collection, the schema does`},
		{"a view", `{"op": "update", "collection": "active", "filter": {}, "update": {"$set": {"a": true}}}`, `the collection is a view; documents are written to and counted in collections`},
		{"a backfill of a time-series collection", `{"op": "backfill", "collection": "readings", "filter": {"v": {"$exists": false}}, "update": {"$set": {"v": true}}, "batchSize": {"$numberInt": "10"}}`,
			`a backfill walks the _id index, which a time-series collection does not have`},
		{"another collection UUID", `{"op": "delete", "collection": "users", "collectionUUID": {"$binary": {"base64": "AAECAwQFBgcICQoLDA0ODw==", "subType": "04"}}, "filter": {}}`, `the collection's UUID is not the one the unit names; .*`},
		{"a newer server", `{"op": "delete", "collection": "users", "minServerVersion": "99.0", "filter": {}}`, `the server is older than the unit's minServerVersion`},
		{"a newer feature compatibility version", `{"op": "delete", "collection": "users", "minFeatureCompatibilityVersion": "99.0", "filter": {}}`, `the server's feature compatibility version is older than the unit's minFeatureCompatibilityVersion`},
		{"fewer documents than the count", `{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberLong": "3"}}`, `the assertion does not hold: the filter matches fewer documents than the unit's count`},
		{"more documents than the count", `{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberLong": "1"}}`, `the assertion does not hold: the filter matches more documents than the unit's count`},
		{"no document that should exist", `{"op": "assert", "collection": "users", "filter": {"_id": {"$numberInt": "9"}}, "expect": "exists"}`, `the assertion does not hold: the filter matches no document, and the unit expects one to exist`},
		{"a document that should be absent", `{"op": "assert", "collection": "users", "filter": {"_id": {"$numberInt": "1"}}, "expect": "absent"}`, `the assertion does not hold: the filter matches a document, and the unit expects none`},
		{"a filter the server refuses in a count", `{"op": "assert", "collection": "users", "filter": {"$bogus": {"$numberInt": "1"}}, "expect": "absent"}`, `the assertion's count could not be read: the MongoDB server refused the read`},
		{"a duplicate key in an insert of one document", `{"op": "insert", "collection": "users", "documents": [{"_id": {"$numberInt": "1"}}]}`, `the server refused the write, and nothing changed: a document repeats a unique key`},
		{"a duplicate key at an insert's first document", `{"op": "insert", "collection": "users", "documents": [{"_id": {"$numberInt": "2"}}, {"_id": {"$numberInt": "3"}}]}`, `the server refused the write, and nothing changed: a document repeats a unique key`},
		{"a validation failure of a single update", `{"op": "update", "collection": "strict", "filter": {}, "update": {"$set": {"n": {"$numberInt": "50"}}}}`, `the server refused the write, and nothing changed: a document failed the collection's validation`},
		{"a filter the server refuses in a multi update", `{"op": "update", "collection": "users", "filter": {"$bogus": {"$numberInt": "1"}}, "update": {"$set": {"a": true}}, "multi": true}`, `the server refused the filter: the MongoDB server refused the read`},
		{"an update operator the server does not know", `{"op": "update", "collection": "users", "filter": {}, "update": {"$sett": {"a": true}}, "multi": true}`, `the server refused the write, and nothing changed: the MongoDB server refused the write`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			got := executed(c, client, session, unit(c, client, tc.unit))
			c.Assert(got.Outcome, qt.Equals, protocol.Execution_NOT_APPLIED)
			c.Assert(got.Applied, qt.Equals, uint32(0))
			c.Assert(got.Reason, qt.Matches, tc.reason)
		})
	}

	c.Assert(server.documents(c, database, "users"), qt.DeepEquals, before)
	c.Assert(server.documents(c, database, "strict"), qt.DeepEquals, []string{`{"n":{"$numberInt":"1"}}`})
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))
}

// A unit that does not apply after one that did stops the request at it:
// PARTIAL, with the units before it applied.
func TestDocumentOperations_Partial(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	units := splitUnits(c, client, file(
		`{"op": "insert", "collection": "users", "documents": [{"_id": "a"}]}`,
		`{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberLong": "2"}}`,
		`{"op": "insert", "collection": "users", "documents": [{"_id": "b"}]}`,
	))

	got := executed(c, client, session, units...)

	c.Assert(got, qt.DeepEquals, reported{
		Outcome: protocol.Execution_PARTIAL, Applied: 1, Reason: "the assertion does not hold: the filter matches fewer documents than the unit's count",
	})
	c.Assert(server.documents(c, database, "users"), qt.DeepEquals, []string{`{}`})
}

// A write that may have changed some documents is UNKNOWN and is never run
// again blindly: its record stays, a rerun is refused, and the unit runs
// again only after an operator deletes the record.
func TestDocumentOperations_Unknown(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "bounded"}, {Key: "validator", Value: bson.D{{Key: "n", Value: bson.D{{Key: "$lt", Value: 50}}}}}})
	server.insertNumbered(c, database, "bounded", 50)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	update := unit(c, client, `{"op": "update", "collection": "bounded", "filter": {}, "update": {"$inc": {"n": {"$numberInt": "25"}}}, "multi": true}`)

	first := executed(c, client, session, update)

	c.Assert(first, qt.DeepEquals, reported{Outcome: protocol.Execution_UNKNOWN, Reason: "the write has no confirmed outcome: the server stopped a write of several documents part of the way: a document failed the collection's validation; " +
		"its record stays in ptah.checkpoints, and a rerun is refused until an operator checks what it changed and deletes the record"})
	// The server stopped at the first document the validator refused, after
	// it had changed the 25 before it, and reported nModified 0.
	c.Assert(server.count(c, database, "bounded", bson.D{{Key: "n", Value: bson.D{{Key: "$gte", Value: 25}}}}), qt.Equals, int64(50))
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{{Key: "changeId", Value: "0"}, {Key: "op", Value: "update"}}), qt.Equals, int64(1))

	second := executed(c, client, session, update)

	c.Assert(second.Outcome, qt.Equals, protocol.Execution_NOT_APPLIED)
	c.Assert(second.Reason, qt.Equals, "an earlier run of this unit has no confirmed outcome, so it is not run again: check what it changed, then delete its record from ptah.checkpoints")
	c.Assert(server.count(c, database, "bounded", bson.D{{Key: "n", Value: bson.D{{Key: "$gte", Value: 50}}}}), qt.Equals, int64(0))

	// The recovery docs/usage.md describes under "Recover a unit with an
	// unknown outcome": the operator relaxes the validator, deletes the
	// record and runs the unit again.
	server.must(c, database, bson.D{{Key: "collMod", Value: "bounded"}, {Key: "validator", Value: bson.D{}}})
	_, err := server.client.Database(database).Collection(model.CheckpointCollection).DeleteMany(c.Context(), bson.D{{Key: "changeId", Value: "0"}})
	c.Assert(err, qt.IsNil)

	third := executed(c, client, session, update)

	c.Assert(third, qt.DeepEquals, reported{Outcome: protocol.Execution_APPLIED, Applied: 1})
	c.Assert(server.count(c, database, "bounded", bson.D{{Key: "n", Value: bson.D{{Key: "$gte", Value: 50}}}}), qt.Equals, int64(50))
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))
}

// An insert stopped after its first document is UNKNOWN: the documents
// before the failure were inserted.
func TestDocumentOperations_UnknownInsert(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	server.must(c, database, bson.D{{Key: "insert", Value: "users"}, {Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: "b"}}}}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	insert := unit(c, client, `{"op": "insert", "collection": "users", "documents": [{"_id": "a"}, {"_id": "b"}, {"_id": "c"}]}`)

	first := executed(c, client, session, insert)
	second := executed(c, client, session, insert)

	c.Assert(first.Outcome, qt.Equals, protocol.Execution_UNKNOWN)
	c.Assert(first.Reason, qt.Matches, `the write has no confirmed outcome: the server stopped a write of several documents part of the way: a document repeats a unique key; .*`)
	c.Assert(second.Outcome, qt.Equals, protocol.Execution_NOT_APPLIED)
	c.Assert(second.Reason, qt.Equals, "an earlier run of this unit has no confirmed outcome, so it is not run again: check what it changed, then delete its record from ptah.checkpoints")
	c.Assert(server.count(c, database, "users", bson.D{}), qt.Equals, int64(2))
}

// Every unit of the format runs outside a host transaction: a batch sent
// inside one runs nothing and says why, and the transaction stays open.
func TestDocumentOperations_RefusedInTransaction(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	insert := unit(c, client, `{"op": "insert", "collection": "users", "documents": [{}]}`)
	begin(c, client, session)

	result, err := client.Execute(c.Context(), &protocol.ExecuteRequest{SessionId: session.GetId(), RequestId: "in-transaction", TransactionId: "t", Units: []*protocol.Unit{insert}})

	var failed *provider.ExecutionError
	c.Assert(err, qt.ErrorAs, &failed)
	c.Assert(result.GetOutcome(), qt.Equals, protocol.Execution_NOT_APPLIED)
	c.Assert(failed.Reason, qt.Equals, "the provider runs every unit outside a transaction; its migration format places each unit OUTSIDE")
	c.Assert(server.documents(c, database, "users"), qt.HasLen, 0)
	c.Assert(finish(c, client, session, protocol.FinishTransactionRequest_ROLLBACK).GetOutcome(), qt.Equals, protocol.TransactionResult_ROLLED_BACK)
}
