//go:build integration

package integration_test

import (
	"crypto/rand"
	"strconv"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	providerruntime "ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

const historyTable = "ptah_schema_migrations"

func historyScope(session *protocol.Session, transaction string) *protocol.HistoryScope {
	return &protocol.HistoryScope{SessionId: session.GetId(), TransactionId: transaction, Table: historyTable, Format: protocol.HistoryScope_NATIVE}
}

func pendingRevision(version string) *protocol.HistoryRevision {
	return &protocol.HistoryRevision{
		Version: version, Description: "plans", State: protocol.HistoryRevision_PENDING, Direction: protocol.HistoryRevision_UP,
		Total: 3, Checksum: "sum", AppliedAtSeconds: 1767225600, OperatorVersion: "test",
	}
}

func appliedRevision(version string) *protocol.HistoryRevision {
	revision := pendingRevision(version)
	revision.State, revision.Applied, revision.ExecutionNanoseconds = protocol.HistoryRevision_APPLIED, 3, 41
	return revision
}

// readHistory reads the history of the session, in transaction when it is
// not empty.
func readHistory(c *qt.C, client *providerruntime.Client, session *protocol.Session, transaction string) *protocol.HistorySnapshot {
	c.Helper()
	snapshot, err := client.ReadHistory(c.Context(), &protocol.ReadHistoryRequest{Scope: historyScope(session, transaction), MaxRevisions: 100})
	c.Assert(err, qt.IsNil)
	return snapshot
}

// mutate applies one compare-and-swap and returns its outcome and message.
// The SDK reports an outcome other than APPLIED as an error beside the
// result, which the outcome already says.
func mutate(c *qt.C, client *providerruntime.Client, session *protocol.Session, transaction string, expected, replacement *protocol.HistoryRevision) (protocol.HistoryResult_Outcome, string) {
	c.Helper()
	result, err := client.MutateHistory(c.Context(), &protocol.MutateHistoryRequest{
		Scope: historyScope(session, transaction), RequestId: rand.Text(), Expected: expected, Replacement: replacement,
	})
	c.Assert(err == nil || result != nil, qt.IsTrue, qt.Commentf("%v", err))
	return result.GetOutcome(), result.GetMessage()
}

func prepareHistory(c *qt.C, client *providerruntime.Client, session *protocol.Session) (protocol.HistoryResult_Outcome, string) {
	c.Helper()
	result, err := client.PrepareHistory(c.Context(), &protocol.PrepareHistoryRequest{Scope: historyScope(session, ""), RequestId: rand.Text()})
	c.Assert(err == nil || result != nil, qt.IsTrue, qt.Commentf("%v", err))
	return result.GetOutcome(), result.GetMessage()
}

// finish finishes the session's transaction t and returns the result.
func finish(c *qt.C, client *providerruntime.Client, session *protocol.Session, action protocol.FinishTransactionRequest_Action) *protocol.TransactionResult {
	c.Helper()
	result, err := client.FinishTransaction(c.Context(), &protocol.FinishTransactionRequest{SessionId: session.GetId(), TransactionId: "t", Action: action})
	c.Assert(err == nil || result != nil, qt.IsTrue, qt.Commentf("%v", err))
	return result
}

// begin begins the session's transaction t.
func begin(c *qt.C, client *providerruntime.Client, session *protocol.Session) {
	c.Helper()
	_, err := client.BeginTransaction(c.Context(), &protocol.BeginTransactionRequest{SessionId: session.GetId(), TransactionId: "t", Isolation: protocol.TransactionIsolation_SERIALIZABLE})
	c.Assert(err, qt.IsNil)
}

func revisionVersions(snapshot *protocol.HistorySnapshot) []string {
	var out []string
	for _, revision := range snapshot.GetRevisions() {
		out = append(out, revision.GetVersion()+" "+revision.GetState().String())
	}
	return out
}

// Reading a history creates nothing; the prepare step creates it, a
// compare-and-swap changes it only from the revision it expects, and
// inspection reports its collection as reserved rather than as an object to
// drop.
func TestHistory_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)

	before := readHistory(c, client, session, "")
	c.Assert(before.GetExists(), qt.IsFalse)
	c.Assert(server.collections(c, database), qt.DeepEquals, []string{"users"})

	got, message := prepareHistory(c, client, session)
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED, qt.Commentf("%s", message))
	got, _ = prepareHistory(c, client, session)
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	c.Assert(readHistory(c, client, session, "").GetExists(), qt.IsTrue)

	got, _ = mutate(c, client, session, "", nil, pendingRevision("20260101000000"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	got, _ = mutate(c, client, session, "", nil, pendingRevision("20260101000000"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_CONFLICT)
	got, _ = mutate(c, client, session, "", pendingRevision("20260101000000"), appliedRevision("20260101000000"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	got, _ = mutate(c, client, session, "", pendingRevision("20260101000000"), appliedRevision("20260101000000"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_CONFLICT)
	got, _ = mutate(c, client, session, "", nil, pendingRevision("20260102000000"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	got, _ = mutate(c, client, session, "", pendingRevision("20260102000000"), nil)
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)

	after := readHistory(c, client, session, "")
	c.Assert(after.GetRevisions(), qt.CmpEquals(protocmp.Transform()), []*protocol.HistoryRevision{appliedRevision("20260101000000")})
	stored, err := server.client.Database(database).Collection(model.HistoryCollection).FindOne(c.Context(), bson.D{{Key: "_id", Value: historyTable}}).Raw()
	c.Assert(err, qt.IsNil)
	c.Assert(stored.Lookup("version").Int64(), qt.Equals, int64(4))

	schema, err := client.Inspect(c.Context(), &protocol.InspectRequest{SessionId: session.GetId()})
	c.Assert(err, qt.IsNil)
	var objects []string
	for _, object := range schema.GetNativeObjects() {
		objects = append(objects, object.GetOwner().GetName())
	}
	c.Assert(objects, qt.DeepEquals, []string{"users", "_id_"})
	c.Assert(schema.GetReservedObjects(), qt.HasLen, 1)
	c.Assert(schema.GetReservedObjects()[0].GetObject().GetName(), qt.Equals, model.HistoryCollection)
	c.Assert(schema.GetReservedObjects()[0].GetPurpose(), qt.Equals, protocol.ReservedObject_HISTORY)
}

// Two transactions that read one history and both write it: the first
// commit writes, the second writes nothing and reports the transaction
// rolled back and aborted, so the host retries it from a fresh read.
func TestHistory_TransactionConflict(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	_, address := server.freshDatabase(c)
	client := startMigrationProvider(c)
	first := openSession(c, client, address)
	second := openSession(c, client, address)
	got, _ := prepareHistory(c, client, first)
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	for _, session := range []*protocol.Session{first, second} {
		begin(c, client, session)
		c.Assert(readHistory(c, client, session, "t").GetRevisions(), qt.HasLen, 0)
	}
	got, _ = mutate(c, client, first, "t", nil, pendingRevision("1"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	got, _ = mutate(c, client, second, "t", nil, pendingRevision("2"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	c.Assert(revisionVersions(readHistory(c, client, first, "")), qt.HasLen, 0)

	committed := finish(c, client, first, protocol.FinishTransactionRequest_COMMIT)
	lost := finish(c, client, second, protocol.FinishTransactionRequest_COMMIT)
	again := finish(c, client, second, protocol.FinishTransactionRequest_COMMIT)

	c.Assert(committed.GetOutcome(), qt.Equals, protocol.TransactionResult_COMMITTED)
	c.Assert(lost.GetOutcome(), qt.Equals, protocol.TransactionResult_ROLLED_BACK)
	c.Assert(lost.GetAborted(), qt.IsTrue)
	c.Assert(lost.GetDiagnostic().GetReason(), qt.Equals, "another session changed the history while the transaction was open; nothing was written")
	c.Assert(again, qt.CmpEquals(protocmp.Transform()), lost)
	c.Assert(revisionVersions(readHistory(c, client, second, "")), qt.DeepEquals, []string{"1 PENDING"})
}

// A rolled-back transaction writes nothing.
func TestHistory_Rollback(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	_, address := server.freshDatabase(c)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	got, _ := prepareHistory(c, client, session)
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	begin(c, client, session)
	got, _ = mutate(c, client, session, "t", nil, pendingRevision("1"))
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	c.Assert(revisionVersions(readHistory(c, client, session, "t")), qt.DeepEquals, []string{"1 PENDING"})

	result := finish(c, client, session, protocol.FinishTransactionRequest_ROLLBACK)

	c.Assert(result.GetOutcome(), qt.Equals, protocol.TransactionResult_ROLLED_BACK)
	c.Assert(revisionVersions(readHistory(c, client, session, "")), qt.HasLen, 0)
}

// A collection of the history's name that the provider did not create is
// neither read nor written as history.
func TestHistory_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: model.HistoryCollection}})
	client := startMigrationProvider(c)
	session := openSession(c, client, address)

	got, message := prepareHistory(c, client, session)
	snapshot, err := client.ReadHistory(c.Context(), &protocol.ReadHistoryRequest{Scope: historyScope(session, ""), MaxRevisions: 100})
	mutated, mutateMessage := mutate(c, client, session, "", nil, pendingRevision("1"))

	c.Assert(got, qt.Equals, protocol.HistoryResult_REFUSED)
	c.Assert(message, qt.Equals, "a collection named ptah.history exists and was not created by the provider")
	c.Assert(err, qt.ErrorMatches, `.*\(FailedPrecondition\): a collection named ptah.history exists and was not created by the provider`)
	c.Assert(snapshot, qt.IsNil)
	c.Assert(mutated, qt.Equals, protocol.HistoryResult_REFUSED)
	c.Assert(mutateMessage, qt.Equals, "a collection named ptah.history exists and was not created by the provider")
	c.Assert(server.count(c, database, model.HistoryCollection, bson.D{}), qt.Equals, int64(0))
}

// Writers outside transactions in two processes, each inserting its own
// revisions at once, lose none: a write replaces the history only from the
// version it read, and reads again when another writer moved it.
func TestHistory_ConcurrentWriters(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	_, address := server.freshDatabase(c)
	clients := []*providerruntime.Client{startMigrationProvider(c), startMigrationProvider(c)}
	sessions := []*protocol.Session{openSession(c, clients[0], address), openSession(c, clients[1], address)}
	got, _ := prepareHistory(c, clients[0], sessions[0])
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)

	outcomes := make(chan protocol.HistoryResult_Outcome, 40)
	var writers sync.WaitGroup
	for writer := range 2 {
		writers.Go(func() {
			for i := range 20 {
				result, _ := clients[writer].MutateHistory(c.Context(), &protocol.MutateHistoryRequest{
					Scope: historyScope(sessions[writer], ""), RequestId: rand.Text(), Replacement: pendingRevision(strconv.Itoa(writer*100 + i + 1)),
				})
				outcomes <- result.GetOutcome()
			}
		})
	}
	writers.Wait()
	close(outcomes)

	var applied int
	for outcome := range outcomes {
		c.Assert(outcome, qt.Equals, protocol.HistoryResult_APPLIED)
		applied++
	}
	c.Assert(applied, qt.Equals, 40)
	c.Assert(readHistory(c, clients[0], sessions[0], "").GetRevisions(), qt.HasLen, 40)
}

// race runs one compare-and-swap from 16 writers in two processes at once
// and counts the outcomes; change makes writer i's replacement.
func race(c *qt.C, clients []*providerruntime.Client, sessions []*protocol.Session, expected *protocol.HistoryRevision, change func(int) *protocol.HistoryRevision) map[protocol.HistoryResult_Outcome]int {
	c.Helper()
	outcomes := make(chan protocol.HistoryResult_Outcome, 16)
	var writers sync.WaitGroup
	for writer := range 16 {
		writers.Go(func() {
			result, _ := clients[writer%2].MutateHistory(c.Context(), &protocol.MutateHistoryRequest{
				Scope: historyScope(sessions[writer%2], ""), RequestId: rand.Text(), Expected: expected, Replacement: change(writer),
			})
			outcomes <- result.GetOutcome()
		})
	}
	writers.Wait()
	close(outcomes)
	counted := make(map[protocol.HistoryResult_Outcome]int)
	for outcome := range outcomes {
		counted[outcome]++
	}
	return counted
}

// Writers in two processes that each insert one revision, then each
// replace it from the same expected state, then each replace or delete it:
// one swap applies and every other one conflicts, so no writer overwrites
// or deletes a revision it did not read.
func TestHistory_ConcurrentSwaps(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	_, address := server.freshDatabase(c)
	clients := []*providerruntime.Client{startMigrationProvider(c), startMigrationProvider(c)}
	sessions := []*protocol.Session{openSession(c, clients[0], address), openSession(c, clients[1], address)}
	got, _ := prepareHistory(c, clients[0], sessions[0])
	c.Assert(got, qt.Equals, protocol.HistoryResult_APPLIED)
	once := map[protocol.HistoryResult_Outcome]int{protocol.HistoryResult_APPLIED: 1, protocol.HistoryResult_CONFLICT: 15}

	inserted := race(c, clients, sessions, nil, func(writer int) *protocol.HistoryRevision {
		revision := pendingRevision("1")
		revision.ExecutionNanoseconds = int64(writer + 1)
		return revision
	})
	stored := readHistory(c, clients[0], sessions[0], "").GetRevisions()
	c.Assert(stored, qt.HasLen, 1)
	replaced := race(c, clients, sessions, stored[0], func(writer int) *protocol.HistoryRevision {
		revision := appliedRevision("1")
		revision.ExecutionNanoseconds = int64(writer + 1)
		return revision
	})

	replacedOnce := readHistory(c, clients[0], sessions[0], "").GetRevisions()
	c.Assert(revisionVersions(&protocol.HistorySnapshot{Revisions: replacedOnce}), qt.DeepEquals, []string{"1 APPLIED"})
	mixed := race(c, clients, sessions, replacedOnce[0], func(writer int) *protocol.HistoryRevision {
		revision := appliedRevision("1")
		revision.ExecutionNanoseconds = int64(100 + writer)
		return []*protocol.HistoryRevision{revision, nil}[writer%2]
	})

	c.Assert(inserted, qt.DeepEquals, once)
	c.Assert(replaced, qt.DeepEquals, once)
	c.Assert(mixed, qt.DeepEquals, once)
}
