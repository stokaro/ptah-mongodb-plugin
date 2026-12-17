//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// generated is a collection of 400000 documents the server writes itself,
// on which a text index takes seconds to build: 6.7 s on 8.0.40.
var generated = bson.D{
	{Key: "aggregate", Value: 1},
	{Key: "pipeline", Value: bson.A{
		bson.D{{Key: "$documents", Value: bson.A{bson.D{{Key: "x", Value: bson.D{{Key: "$range", Value: bson.A{0, 400000}}}}}}}},
		bson.D{{Key: "$unwind", Value: "$x"}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "s", Value: bson.D{{Key: "$concat", Value: bson.A{
			bson.D{{Key: "$toString", Value: "$x"}}, " alpha beta gamma delta ",
			bson.D{{Key: "$toString", Value: bson.D{{Key: "$multiply", Value: bson.A{"$x", 7919}}}}}, " epsilon zeta eta theta",
		}}}}}}},
		bson.D{{Key: "$out", Value: "big"}},
	}},
	{Key: "cursor", Value: bson.D{}},
}

var bigText = []declaration{
	{kind: model.KindCollection, name: "big", doc: `{}`},
	{kind: model.KindIndex, collection: "big", name: "s_text", doc: `{"key":{"s":"text"}}`},
}

// afterCancel is a context canceled a second after the call starts, and
// afterDeadline one whose deadline ends then.
func afterCancel(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(time.Second, cancel)
	return ctx, cancel
}

func afterDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Second)
}

// A command the provider sent and whose answer it did not receive has an
// outcome nobody knows, so a call that ends while createIndexes builds is
// UNKNOWN, never NOT_APPLIED, and the provider sends the command once. What
// the server does depends on how the call ended. A canceled call closes the
// connection and the build goes on to completion. A deadline reaches the
// server as maxTimeMS, which the driver derives from it, and the server
// aborts the build with MaxTimeMSExpired. Measured on 8.0.40 and 9.0.9.
func TestUnknownOutcomeLive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		bound   func(context.Context) (context.Context, context.CancelFunc)
		indexes []string
	}{
		{name: "canceled", bound: afterCancel, indexes: []string{"_id_", "s_text"}},
		{name: "deadline", bound: afterDeadline, indexes: []string{"_id_"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			h.server.must(c, h.database, generated)
			units := h.render(c, h.plan(c, h.declared(c, bigText)))
			p := backend.New()
			session, err := p.Open(c.Context(), &protocol.OpenRequest{Engine: model.Engine, Address: h.address})
			c.Assert(err, qt.IsNil)
			c.Cleanup(func() { _ = p.Close(context.Background(), &protocol.CloseRequest{SessionId: session.GetId()}) })
			ctx, cancel := tc.bound(c.Context())
			defer cancel()

			execution, err := p.Execute(ctx, &protocol.ExecuteRequest{SessionId: session.GetId(), RequestId: tc.name, Units: units})

			c.Assert(err, qt.IsNil)
			c.Assert(execution.GetOutcome(), qt.Equals, protocol.Execution_UNKNOWN)
			c.Assert(execution.GetAppliedCount(), qt.Equals, uint32(0))
			c.Assert(execution.GetDiagnostic().GetReason(), qt.Equals,
				`createIndex of index "s_text" on collection "big": the command was sent and its outcome is unknown; inspect the database before going on`)
			c.Assert(h.server.settledIndexes(c, h.database, "big", 2*time.Minute), qt.DeepEquals, tc.indexes)
		})
	}
}
