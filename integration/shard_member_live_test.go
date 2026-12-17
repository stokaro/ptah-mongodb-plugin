//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// reasonShardMember is why the provider changes nothing on a shard member.
const reasonShardMember = "the session is connected to a member of a shard or of the config servers; the provider changes no sharded cluster"

// A member of a shard's replica set says what it is in hello, which any
// client may run. The provider inspects it and changes nothing there: a
// batch of a planned operation and a document operation, the history's
// preparation and a lock are each refused before a write, and the database
// stays empty.
func TestShardMember_Refused(t *testing.T) {
	c := testcheck.New(t)
	shard := shardMember(c)
	database, address := shard.freshDatabase(c)
	client := startMigrationProvider(c)
	session := openSession(c, client, address)
	hello, err := shard.run(c, "admin", bson.D{{Key: "hello", Value: 1}})
	c.Assert(err, qt.IsNil)
	rendered, err := backend.New().Render(c.Context(), &protocol.RenderRequest{Engine: model.Engine, Changes: []*protocol.Change{
		operationChange(c, "0.0 createCollection", model.Operation{Op: model.OpCreateCollection, Collection: "users", Body: ejson(c, `{}`)}),
	}})
	c.Assert(err, qt.IsNil)
	units := append(rendered.GetUnits(), unit(c, client, `{"op": "insert", "collection": "users", "documents": [{}]}`))

	batch := executed(c, client, session, units...)
	prepared, message := prepareHistory(c, client, session)
	lock := lockCall(c, client, provider.LockTry, session, "lock-0")
	schema, inspectErr := client.Inspect(c.Context(), &protocol.InspectRequest{SessionId: session.GetId()})

	c.Assert(hello.Lookup("isImplicitDefaultMajorityWC").Type, qt.Equals, bson.TypeBoolean)
	c.Assert(batch, qt.DeepEquals, reported{Outcome: protocol.Execution_NOT_APPLIED, Reason: reasonShardMember})
	c.Assert(prepared, qt.Equals, protocol.HistoryResult_REFUSED)
	c.Assert(message, qt.Equals, reasonShardMember)
	c.Assert(lock, qt.DeepEquals, receipt{Outcome: protocol.LockResult_NOT_ACQUIRED, Reason: reasonShardMember})
	c.Assert(inspectErr, qt.IsNil)
	c.Assert(schema.GetComplete(), qt.IsTrue)
	c.Assert(schema.GetNativeObjects(), qt.HasLen, 0)
	c.Assert(shard.collections(c, database), qt.HasLen, 0)
}
