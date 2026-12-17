//go:build integration

package integration_test

import (
	"context"
	"crypto/rand"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	providerruntime "ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

const lockName = "ptah-migrate"

// receipt is what a lock call reported: its outcome and reason.
type receipt struct {
	Outcome protocol.LockResult_Outcome
	Reason  string
}

// lockCall runs one lock operation for the lock ID of session.
func lockCall(c *qt.C, client *providerruntime.Client, operation provider.LockOperation, session *protocol.Session, lockID string) receipt {
	c.Helper()
	request := &protocol.LockRequest{Scope: &protocol.LockScope{SessionId: session.GetId(), LockId: lockID, Name: lockName}, RequestId: rand.Text()}
	calls := map[provider.LockOperation]func() (*protocol.LockResult, error){
		provider.LockTry:     func() (*protocol.LockResult, error) { return client.TryLock(c.Context(), request) },
		provider.LockCheck:   func() (*protocol.LockResult, error) { return client.CheckLock(c.Context(), request) },
		provider.LockRelease: func() (*protocol.LockResult, error) { return client.ReleaseLock(c.Context(), request) },
	}
	result, err := calls[operation]()
	c.Assert(err == nil || result != nil, qt.IsTrue, qt.Commentf("%v", err))
	return receipt{Outcome: result.GetOutcome(), Reason: result.GetDiagnostic().GetReason()}
}

// lockDocument returns the stored lock document.
func (s server) lockDocument(c *qt.C, database string) bson.Raw {
	c.Helper()
	raw, err := s.client.Database(database).Collection(model.LockCollection).FindOne(c.Context(), bson.D{{Key: "_id", Value: lockName}}).Raw()
	c.Assert(err, qt.IsNil)
	return raw
}

var (
	acquired = receipt{Outcome: protocol.LockResult_ACQUIRED}
	busy     = receipt{Outcome: protocol.LockResult_BUSY, Reason: "another owner holds the lock, and the provider never takes it over; once that owner no longer runs, an operator deletes the lock document by its _id and owner in ptah.locks"}
	released = receipt{Outcome: protocol.LockResult_RELEASED}
	lost     = receipt{Outcome: protocol.LockResult_LOST, Reason: "the lock document is gone or names another owner"}
)

// Of two provider processes, the one that holds the lock keeps it until it
// releases it; the other finds it busy, then takes it. The lock document
// names its owner's process.
func TestLocks_Contention(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	a := startMigrationProvider(c)
	b := startMigrationProvider(c)
	sessionA := openSession(c, a, address)
	sessionB := openSession(c, b, address)

	c.Assert(lockCall(c, a, provider.LockTry, sessionA, "a1"), qt.DeepEquals, acquired)
	c.Assert(lockCall(c, b, provider.LockTry, sessionB, "b1"), qt.DeepEquals, busy)
	c.Assert(lockCall(c, a, provider.LockCheck, sessionA, "a1"), qt.DeepEquals, acquired)
	stored := server.lockDocument(c, database)
	c.Assert(stored.Lookup("holder", "provider").StringValue(), qt.Equals, backend.ProviderID)
	c.Assert(stored.Lookup("holder", "pid").Int64() > 0, qt.IsTrue)
	c.Assert(stored.Lookup("owner").StringValue(), qt.Not(qt.Equals), "")
	c.Assert(stored.Lookup("acquiredAt").Type, qt.Equals, bson.TypeDateTime)

	c.Assert(lockCall(c, a, provider.LockRelease, sessionA, "a1"), qt.DeepEquals, released)
	c.Assert(lockCall(c, a, provider.LockRelease, sessionA, "a1"), qt.DeepEquals, released)
	c.Assert(lockCall(c, b, provider.LockTry, sessionB, "b1").Outcome, qt.Equals, protocol.LockResult_NOT_ACQUIRED)
	c.Assert(lockCall(c, b, provider.LockTry, sessionB, "b2"), qt.DeepEquals, acquired)
	c.Assert(lockCall(c, a, provider.LockTry, sessionA, "a2"), qt.DeepEquals, busy)
}

// A host checks the lock it holds every second while a unit runs on the
// same session, and takes a check that does not answer in time for a lost
// lock. So a check answers while an execution of the session is in flight:
// it finds the backfill still running and its record in place.
func TestLocks_CheckedWhileExecuting(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.insertNumbered(c, database, "items", 5000)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	c.Assert(lockCall(c, client, provider.LockTry, session, "a1"), qt.DeepEquals, acquired)
	backfill := unit(c, client, `{"op": "backfill", "collection": "items", "filter": {"done": {"$exists": false}}, "update": {"$set": {"done": true}}, `+
		`"batchSize": {"$numberInt": "1"}, "converges": true}`)
	ctx, cancel := context.WithCancel(c.Context())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = execute(ctx, client, session, backfill)
	}()
	c.Cleanup(func() {
		cancel()
		<-finished
	})
	server.waitForBatches(c, database, 2)

	checked := lockCall(c, client, provider.LockCheck, session, "a1")

	c.Assert(checked, qt.DeepEquals, acquired)
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(1))
	c.Assert(server.count(c, database, "items", bson.D{{Key: "done", Value: true}}) < 5000, qt.IsTrue)
}

// Closing the session that holds the lock releases it.
func TestLocks_CloseReleases(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	a := startMigrationProvider(c)
	b := startMigrationProvider(c)
	sessionA := openSession(c, a, address)
	sessionB := openSession(c, b, address)
	c.Assert(lockCall(c, a, provider.LockTry, sessionA, "a1"), qt.DeepEquals, acquired)

	c.Assert(a.CloseSession(c.Context(), sessionA.GetId()), qt.IsNil)

	c.Assert(server.count(c, database, model.LockCollection, bson.D{}), qt.Equals, int64(0))
	c.Assert(lockCall(c, b, provider.LockTry, sessionB, "b1"), qt.DeepEquals, acquired)
}

// A session whose lock document is gone or names another owner has lost
// the lock: it runs no unit, writes no history and commits nothing, and
// its release deletes nothing.
func TestLocks_Lost(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	got, _ := prepareHistory(c, client, session)
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	c.Assert(lockCall(c, client, provider.LockTry, session, "l1"), qt.DeepEquals, acquired)
	begin(c, client, session)
	got, _ = mutate(c, client, session, "t", nil, pendingRevision("1"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	_, err := server.client.Database(database).Collection(model.LockCollection).UpdateOne(c.Context(), bson.D{{Key: "_id", Value: lockName}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "owner", Value: "someone else"}}}})
	c.Assert(err, qt.IsNil)

	commit := finish(c, client, session, protocol.FinishTransactionRequest_COMMIT)
	execution := executed(c, client, session, unit(c, client, `{"op": "insert", "collection": "users", "documents": [{}]}`))
	mutated, message := mutate(c, client, session, "", nil, pendingRevision("2"))

	c.Assert(commit.GetOutcome(), qt.Equals, protocol.TransactionResult_ROLLED_BACK)
	c.Assert(commit.GetDiagnostic().GetReason(), qt.Equals, "the session lost its migration lock: the lock document is gone or names another owner")
	c.Assert(execution, qt.DeepEquals, reported{Outcome: protocol.Execution_NOT_APPLIED, Reason: "the session runs nothing more: the lock document is gone or names another owner"})
	c.Assert(mutated, qt.Equals, protocol.HistoryResult_REFUSED)
	c.Assert(message, qt.Equals, "the session runs nothing more: the lock document is gone or names another owner")
	c.Assert(lockCall(c, client, provider.LockCheck, session, "l1"), qt.DeepEquals, lost)
	c.Assert(lockCall(c, client, provider.LockRelease, session, "l1"), qt.DeepEquals, lost)
	c.Assert(server.lockDocument(c, database).Lookup("owner").StringValue(), qt.Equals, "someone else")
	c.Assert(server.count(c, database, "users", bson.D{}), qt.Equals, int64(0))
	c.Assert(revisionVersions(readHistory(c, client, session, "")), qt.HasLen, 0)
}
