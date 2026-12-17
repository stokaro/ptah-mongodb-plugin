//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// record returns the provider's record of the one unit in flight.
func (s server) record(c *qt.C, database string) bson.Raw {
	c.Helper()
	raw, err := s.client.Database(database).Collection(model.CheckpointCollection).FindOne(c.Context(), bson.D{}).Raw()
	c.Assert(err, qt.IsNil)
	return raw
}

// savedBatches returns how many batches the record of the unit in flight
// saved, or 0 while there is no record.
func (s server) savedBatches(ctx context.Context, database string) int64 {
	raw, err := s.client.Database(database).Collection(model.CheckpointCollection).FindOne(ctx, bson.D{}).Raw()
	if err != nil {
		return 0
	}
	n, _ := raw.Lookup("batches").Int64OK()
	return n
}

// waitForBatches waits until the unit in flight saved at least n batches.
func (s server) waitForBatches(c *qt.C, database string, n int64) {
	c.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for s.savedBatches(c.Context(), database) < n && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	c.Assert(s.savedBatches(c.Context(), database) >= n, qt.IsTrue, qt.Commentf("the backfill saved fewer than %d batches in time", n))
}

// A converging backfill canceled between batches keeps its progress and
// resumes after it: a document inserted behind the saved _id is not
// reached, so the final check finds the filter still matching and the
// outcome UNKNOWN, and the next run sweeps from the first _id and
// completes.
func TestBackfill_ResumesAfterCancel(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.insertNumbered(c, database, "users", 1000)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	backfill := unit(c, client, `{"op": "backfill", "collection": "users", "filter": {"done": {"$exists": false}}, "update": {"$set": {"done": true}}, `+
		`"batchSize": {"$numberInt": "10"}, "converges": true}`)

	ctx, cancel := context.WithCancel(c.Context())
	interrupted := make(chan error, 1)
	go func() {
		_, err := execute(ctx, client, session, backfill)
		interrupted <- err
	}()
	server.waitForBatches(c, database, 3)
	cancel()
	err := <-interrupted

	var failed *provider.ExecutionError
	c.Assert(err, qt.ErrorAs, &failed)
	c.Assert(failed.Outcome, qt.Equals, protocol.Execution_UNKNOWN)
	// The provider saves the progress of a batch before it looks at the
	// call again, so once a later call of the session runs, the record
	// holds the last batch the canceled call finished.
	c.Assert(executed(c, client, session, unit(c, client, `{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberLong": "1000"}}`)).Outcome,
		qt.Equals, protocol.Execution_APPLIED)
	record := server.record(c, database)
	after, ok := record.Lookup("resumeAfter").Int32OK()
	c.Assert(ok, qt.IsTrue)
	c.Assert(after > 0 && after < 999, qt.IsTrue, qt.Commentf("resumeAfter %d", after))
	c.Assert(server.count(c, database, "users", bson.D{{Key: "done", Value: true}, {Key: "_id", Value: bson.D{{Key: "$gt", Value: after}}}}) <= 10, qt.IsTrue)
	server.must(c, database, bson.D{{Key: "insert", Value: "users"}, {Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: int32(-1)}}}}})

	resumed := executed(c, client, session, backfill)

	c.Assert(resumed.Outcome, qt.Equals, protocol.Execution_UNKNOWN)
	c.Assert(resumed.Reason, qt.Equals, "the backfill went through every batch and its filter still matches a document, so it did not converge; "+
		"its record stays in ptah.checkpoints, and a rerun sweeps again from the first _id")
	c.Assert(server.count(c, database, "users", bson.D{{Key: "done", Value: true}}), qt.Equals, int64(1000))
	c.Assert(server.count(c, database, "users", bson.D{{Key: "_id", Value: int32(-1)}, {Key: "done", Value: true}}), qt.Equals, int64(0))
	_, err = server.record(c, database).LookupErr("resumeAfter")
	c.Assert(err, qt.ErrorIs, bsoncore.ErrElementNotFound)

	completed := executed(c, client, session, backfill)

	c.Assert(completed, qt.DeepEquals, reported{Outcome: protocol.Execution_APPLIED, Applied: 1})
	c.Assert(server.count(c, database, "users", bson.D{{Key: "done", Value: true}}), qt.Equals, int64(1001))
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))
}

// A backfill without converges that stops part of the way is not run
// again: a rerun is refused and changes nothing.
func TestBackfill_NonConvergingRefusedOnRerun(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.insertNumbered(c, database, "users", 2000)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	backfill := unit(c, client, `{"op": "backfill", "collection": "users", "filter": {"n": {"$gte": {"$numberInt": "0"}}}, "update": {"$inc": {"hits": {"$numberInt": "1"}}}, `+
		`"batchSize": {"$numberInt": "1"}, "timeBudget": "1s"}`)

	first := executed(c, client, session, backfill)
	touched := server.count(c, database, "users", bson.D{{Key: "hits", Value: 1}})
	second := executed(c, client, session, backfill)

	c.Assert(first.Outcome, qt.Equals, protocol.Execution_UNKNOWN)
	c.Assert(first.Reason, qt.Matches, `the backfill reached its time budget after \d+ batches; the backfill does not declare converges, so a rerun is refused until an operator `+
		`checks what it changed and deletes its record from ptah.checkpoints`)
	c.Assert(touched > 0 && touched < 2000, qt.IsTrue, qt.Commentf("%d documents", touched))
	c.Assert(second.Outcome, qt.Equals, protocol.Execution_NOT_APPLIED)
	c.Assert(second.Reason, qt.Equals, "an earlier run of this unit has no confirmed outcome, so it is not run again: check what it changed, then delete its record from ptah.checkpoints")
	c.Assert(server.count(c, database, "users", bson.D{{Key: "hits", Value: bson.D{{Key: "$exists", Value: true}}}}), qt.Equals, touched)
	c.Assert(server.count(c, database, "users", bson.D{{Key: "hits", Value: 2}}), qt.Equals, int64(0))
}

// A backfill that declares converges and whose update leaves documents in
// its filter, as $inc on {active: true} does, stops after its first batch
// rather than run the update again on a resume. Its record is marked as not
// resumable, so a rerun is refused and changes nothing.
func TestBackfill_FalseConvergesStops(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.insertNumbered(c, database, "users", 50)
	_, err := server.client.Database(database).Collection("users").UpdateMany(c.Context(), bson.D{}, bson.D{{Key: "$set", Value: bson.D{{Key: "active", Value: true}}}})
	c.Assert(err, qt.IsNil)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	backfill := unit(c, client, `{"op": "backfill", "collection": "users", "filter": {"active": true}, "update": {"$inc": {"hits": {"$numberInt": "1"}}}, `+
		`"batchSize": {"$numberInt": "10"}, "converges": true}`)

	first := executed(c, client, session, backfill)
	second := executed(c, client, session, backfill)

	c.Assert(first, qt.DeepEquals, reported{Outcome: protocol.Execution_UNKNOWN, Reason: `the backfill of collection "users" declares converges, and it stopped after ` +
		`batch 1: documents of the batch still match its filter after the update, so the update does not take a document out of the filter and a resumed ` +
		`or repeated run would apply it again; its record stays in ptah.checkpoints, marked as not resumable, and a rerun is refused until an operator ` +
		`checks what it changed and deletes the record`})
	c.Assert(second, qt.DeepEquals, reported{Outcome: protocol.Execution_NOT_APPLIED, Reason: "an earlier run of this backfill found documents its update did not " +
		"take out of its filter, so it is not run again: check what it changed, correct the unit, then delete its record from ptah.checkpoints"})
	c.Assert(server.count(c, database, "users", bson.D{{Key: "hits", Value: 1}}), qt.Equals, int64(10))
	c.Assert(server.count(c, database, "users", bson.D{{Key: "hits", Value: bson.D{{Key: "$gt", Value: 1}}}}), qt.Equals, int64(0))
	record := server.record(c, database)
	c.Assert(record.Lookup("resumable").Boolean(), qt.IsFalse)
	c.Assert(record.Lookup("batches").Int64(), qt.Equals, int64(1))
	_, missing := record.LookupErr("resumeAfter")
	c.Assert(missing, qt.IsNotNil)
}

// A backfill walks the _id index across BSON types, so documents whose
// _ids are of several types are all reached, and a converging backfill
// that completes leaves no record.
func TestBackfill_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.insertNumbered(c, database, "users", 25)
	server.must(c, database, bson.D{{Key: "insert", Value: "users"}, {Key: "documents", Value: bson.A{
		bson.D{{Key: "_id", Value: "a"}}, bson.D{{Key: "_id", Value: "b"}}, bson.D{{Key: "_id", Value: bson.NewObjectID()}},
		bson.D{{Key: "_id", Value: bson.D{{Key: "k", Value: 1}}}}, bson.D{{Key: "_id", Value: 2.5}},
	}}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)

	got := executed(c, client, session, unit(c, client, `{"op": "backfill", "collection": "users", "filter": {"v": {"$exists": false}}, `+
		`"update": [{"$set": {"v": {"$numberInt": "2"}}}], "batchSize": {"$numberInt": "4"}, "converges": true}`))

	c.Assert(got, qt.DeepEquals, reported{Outcome: protocol.Execution_APPLIED, Applied: 1})
	c.Assert(server.count(c, database, "users", bson.D{{Key: "v", Value: 2}}), qt.Equals, int64(30))
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))
}
