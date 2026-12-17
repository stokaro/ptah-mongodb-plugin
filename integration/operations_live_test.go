//go:build integration

package integration_test

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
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
		`{"op": "update", "collection": "users", "filter": {"plan": {"$exists": false}}, "update": [{"$set": {"plan": "free", "upper": {"$toUpper": "$name"}}}], "multi": true, "expectedAtMost": {"$numberLong": "2"}}`,
		`{"op": "assert", "collection": "users", "filter": {"plan": "free"}, "expect": "exists"}`,
		`{"op": "delete", "collection": "users", "filter": {"plan": "free"}}`,
		`{"op": "delete", "collection": "users", "filter": {"name": {"$in": ["zed"]}}, "multi": true, "expectedAtMost": {"$numberLong": "1"}, "maxTime": "30s"}`,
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
		{"a filter the server refuses in a multi update", `{"op": "update", "collection": "users", "filter": {"$bogus": {"$numberInt": "1"}}, "update": {"$set": {"a": true}}, "multi": true, "expectedAtMost": {"$numberLong": "5"}}`, `the server refused the filter: the MongoDB server refused the read`},
		{"an update operator the server does not know", `{"op": "update", "collection": "users", "filter": {}, "update": {"$sett": {"a": true}}, "multi": true, "expectedAtMost": {"$numberLong": "5"}}`, `the server refused the write, and nothing changed: the MongoDB server refused the write`},
		{"more documents than an update's bound", `{"op": "update", "collection": "users", "filter": {}, "update": {"$set": {"a": true}}, "multi": true, "expectedAtMost": {"$numberLong": "1"}}`,
			`the filter matches more documents than the unit's expectedAtMost \(1\); nothing was written`},
		{"more documents than a delete's bound", `{"op": "delete", "collection": "users", "filter": {"_id": {"$gte": {"$numberInt": "1"}}}, "multi": true, "expectedAtMost": {"$numberLong": "1"}}`,
			`the filter matches more documents than the unit's expectedAtMost \(1\); nothing was written`},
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
	update := unit(c, client, `{"op": "update", "collection": "bounded", "filter": {}, "update": {"$inc": {"n": {"$numberInt": "25"}}}, "multi": true, "expectedAtMost": {"$numberLong": "50"}}`)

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

// costly is an expression the server evaluates for each document, at a cost
// of an array of about 200000 numbers, so that a command over a few hundred
// documents runs for hundreds of milliseconds. It reads the document's n, so
// the server cannot evaluate it once for every document.
const costly = `{"$size": {"$range": [{"$numberInt": "0"}, {"$add": [{"$numberInt": "200000"}, "$n"]}]}}`

// A count or a write that runs out of the unit's maxTime stops. A count
// stops before the write, so nothing changed; a write of many documents the
// server stopped may have changed some, so its record stays.
func TestDocumentOperations_TimeLimit(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "slow"}})
	server.insertNumbered(c, database, "slow", 400)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	deletion := unit(c, client, `{"op": "delete", "collection": "slow", "filter": {"$expr": {"$gt": [`+costly+`, {"$numberInt": "0"}]}}, `+
		`"multi": true, "expectedAtMost": {"$numberLong": "1000"}, "maxTime": "100ms"}`)
	update := unit(c, client, `{"op": "update", "collection": "slow", "filter": {}, "update": [{"$set": {"size": `+costly+`}}], `+
		`"multi": true, "expectedAtMost": {"$numberLong": "1000"}, "maxTime": "100ms"}`)

	counted := executed(c, client, session, deletion)

	c.Assert(counted, qt.DeepEquals, reported{Outcome: protocol.Execution_NOT_APPLIED, Reason: "the count before the write reached the unit's maxTime; nothing was written"})
	c.Assert(server.count(c, database, "slow", bson.D{}), qt.Equals, int64(400))
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))

	written := executed(c, client, session, update)

	c.Assert(written, qt.DeepEquals, reported{Outcome: protocol.Execution_UNKNOWN, Reason: "the write has no confirmed outcome: the server stopped a write of " +
		"several documents part of the way: the command reached the unit's maxTime; its record stays in ptah.checkpoints, and a rerun is refused until " +
		"an operator checks what it changed and deletes the record"})
	c.Assert(server.count(c, database, "slow", bson.D{{Key: "size", Value: bson.D{{Key: "$exists", Value: true}}}}), qt.Not(qt.Equals), int64(400))
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{{Key: "op", Value: "update"}}), qt.Equals, int64(1))
}

// The count before a write of many documents does not stop a concurrent
// writer. Documents inserted while the update runs match its filter too, and
// the outcome says that the write matched more than the unit's bound.
func TestDocumentOperations_BoundOutgrown(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "grow"}})
	server.insertNumbered(c, database, "grow", 300)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	update := unit(c, client, `{"op": "update", "collection": "grow", "filter": {}, "update": [{"$set": {"size": `+costly+`}}], `+
		`"multi": true, "expectedAtMost": {"$numberLong": "300"}}`)
	inserted := make(chan error, 1)
	go func() { inserted <- server.insertDuringUpdate(c.Context(), database, "grow", 1000, 20) }()

	result, err := execute(c.Context(), client, session, update)

	c.Assert(err, qt.IsNil)
	c.Assert(<-inserted, qt.IsNil)
	c.Assert(result.GetMessage(), qt.Equals, "matched 320 documents and modified 320, more than the unit's expectedAtMost (300): "+
		"documents came to match the filter between the count and the write; the count does not stop concurrent writers")
	c.Assert(server.count(c, database, "grow", bson.D{{Key: "size", Value: bson.D{{Key: "$exists", Value: true}}}}), qt.Equals, int64(320))
}

// insertDuringUpdate waits until the server runs an update of collection,
// then inserts n documents {_id: i, n: i} for i from first, which a scan of
// the collection reaches after the documents before them.
func (s server) insertDuringUpdate(ctx context.Context, database, collection string, first, n int) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	running := mongo.Pipeline{{{Key: "$currentOp", Value: bson.D{}}}, {{Key: "$match", Value: bson.D{{Key: "ns", Value: database + "." + collection}, {Key: "op", Value: "update"}}}}}
	for {
		cursor, err := s.client.Database("admin").Aggregate(ctx, running)
		if err != nil {
			return err
		}
		found := cursor.Next(ctx)
		if err := cursor.Close(ctx); err != nil {
			return err
		}
		if found {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	docs := make([]any, 0, n)
	for i := first; i < first+n; i++ {
		docs = append(docs, bson.D{{Key: "_id", Value: int32(i)}, {Key: "n", Value: int32(i)}}) // #nosec G115 -- a few documents
	}
	_, err := s.client.Database(database).Collection(collection).InsertMany(ctx, docs)
	return err
}
