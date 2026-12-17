//go:build integration && unix

package integration_test

import (
	"syscall"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// A lock whose owner stopped answering is not taken over: another process
// finds it busy for as long as it is there. Once an operator removes it by
// its name and owner token, as docs/usage.md describes under "Recover a
// stale lock owner", the other process
// takes it, and the former owner, resumed, finds its lock lost: its release
// deletes nothing and it runs nothing more.
func TestLocks_PausedOwner(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	former := startMigrationProvider(c)
	other := startMigrationProvider(c)
	formerSession := openSession(c, former, address)
	otherSession := openSession(c, other, address)
	c.Assert(lockCall(c, former, provider.LockTry, formerSession, "f1"), qt.DeepEquals, acquired)
	held := server.lockDocument(c, database)
	pid := int(held.Lookup("holder", "pid").Int64())
	token := held.Lookup("owner").StringValue()

	c.Assert(syscall.Kill(pid, syscall.SIGSTOP), qt.IsNil)
	c.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGCONT) })

	c.Assert(lockCall(c, other, provider.LockTry, otherSession, "o1"), qt.DeepEquals, busy)
	c.Assert(lockCall(c, other, provider.LockTry, otherSession, "o2"), qt.DeepEquals, busy)
	c.Assert(server.lockDocument(c, database).Lookup("owner").StringValue(), qt.Equals, token)

	removed, err := server.client.Database(database).Collection(model.LockCollection).DeleteOne(c.Context(), bson.D{{Key: "_id", Value: lockName}, {Key: "owner", Value: token}})
	c.Assert(err, qt.IsNil)
	c.Assert(removed.DeletedCount, qt.Equals, int64(1))
	c.Assert(lockCall(c, other, provider.LockTry, otherSession, "o3"), qt.DeepEquals, acquired)
	taken := server.lockDocument(c, database).Lookup("owner").StringValue()

	c.Assert(syscall.Kill(pid, syscall.SIGCONT), qt.IsNil)

	c.Assert(lockCall(c, former, provider.LockRelease, formerSession, "f1"), qt.DeepEquals, lost)
	c.Assert(lockCall(c, former, provider.LockCheck, formerSession, "f1"), qt.DeepEquals, lost)
	c.Assert(server.lockDocument(c, database).Lookup("owner").StringValue(), qt.Equals, taken)
	c.Assert(executed(c, former, formerSession, unit(c, former, `{"op": "insert", "collection": "users", "documents": [{}]}`)), qt.DeepEquals, reported{
		Outcome: protocol.Execution_NOT_APPLIED, Reason: "the session runs nothing more: the lock document is gone or names another owner",
	})
	c.Assert(lockCall(c, other, provider.LockCheck, otherSession, "o3"), qt.DeepEquals, acquired)
	c.Assert(server.count(c, database, "users", bson.D{}), qt.Equals, int64(0))
}
