//go:build integration

package integration_test

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	providerruntime "ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// migrationHost lists what a host of contract 26.8 that runs versioned
// migrations in the provider's format lists.
var migrationHost = []string{
	provider.ErrorReasonsFeature, provider.ExecuteFeature, provider.TransactionsFeature, provider.HistoryFeature,
	provider.LocksFeature, provider.MigrationSplitFeature, provider.MigrationFormatFeature,
}

// startMigrationProvider starts a provider process for a host that runs
// versioned migrations.
func startMigrationProvider(c *qt.C) *providerruntime.Client {
	c.Helper()
	binary, digest := providerBinary(c)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := providerruntime.Start(ctx, providerruntime.Options{
		Executable: binary, SHA256: digest, ProviderID: backend.ProviderID, HostFeatures: migrationHost,
		RequiredFeatures: []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature, provider.HistoryFeature, provider.LocksFeature, provider.MigrationFormatFeature},
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(client.Close)
	return client
}

// file is a mongodb.json body holding units, each canonical Extended JSON.
func file(units ...string) string {
	return "{\"formatVersion\": {\"$numberInt\": \"1\"}, \"provider\": \"" + backend.ProviderID + "\", \"units\": [\n" + strings.Join(units, ",\n") + "\n]}"
}

// splitUnits splits body through the provider and returns its units as a
// host executes them, the change ID of each its position.
func splitUnits(c *qt.C, client *providerruntime.Client, body string) []*protocol.Unit {
	c.Helper()
	split, err := client.SplitMigration(c.Context(), &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: body})
	c.Assert(err, qt.IsNil)
	c.Assert(split.GetRefusal(), qt.IsNil)
	units := make([]*protocol.Unit, 0, len(split.GetUnits()))
	for i, unit := range split.GetUnits() {
		c.Assert(unit.GetPlacement(), qt.Equals, protocol.MigrationUnit_OUTSIDE)
		units = append(units, &protocol.Unit{ChangeId: strconv.Itoa(i), Body: &protocol.Unit_Native{Native: unit.GetNative()}})
	}
	return units
}

// unit splits a file of one unit and returns it, as a host executes a unit
// alone: with change ID 0.
func unit(c *qt.C, client *providerruntime.Client, text string) *protocol.Unit {
	c.Helper()
	units := splitUnits(c, client, file(text))
	c.Assert(units, qt.HasLen, 1)
	return units[0]
}

// execute runs units in the session as one request and returns the reply
// and the outcome the SDK reads from it: nil for APPLIED, an
// *provider.ExecutionError otherwise.
func execute(ctx context.Context, client *providerruntime.Client, session *protocol.Session, units ...*protocol.Unit) (*protocol.Execution, error) {
	return client.Execute(ctx, &protocol.ExecuteRequest{SessionId: session.GetId(), RequestId: rand.Text(), Units: units})
}

// reported is what an execution reported: its outcome, the units it applied
// and its reason.
type reported struct {
	Outcome protocol.Execution_Outcome
	Applied uint32
	Reason  string
}

// executed runs units in the session as one request and returns its
// outcome as the SDK reads it.
func executed(c *qt.C, client *providerruntime.Client, session *protocol.Session, units ...*protocol.Unit) reported {
	c.Helper()
	result, err := execute(c.Context(), client, session, units...)
	failed := &provider.ExecutionError{Outcome: protocol.Execution_APPLIED, Applied: uint32(len(units))} // #nosec G115 -- a few units
	c.Assert(err == nil || errors.As(err, &failed), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(result, qt.IsNotNil)
	return reported{Outcome: failed.Outcome, Applied: failed.Applied, Reason: failed.Reason}
}

// documents returns the documents of collection in _id order, as canonical
// Extended JSON, without their _id.
func (s server) documents(c *qt.C, database, collection string) []string {
	c.Helper()
	cursor, err := s.client.Database(database).Collection(collection).Find(c.Context(), bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	c.Assert(err, qt.IsNil)
	var docs []bson.Raw
	c.Assert(cursor.All(c.Context(), &docs), qt.IsNil)
	out := make([]string, 0, len(docs))
	for _, doc := range docs {
		elements, err := doc.Elements()
		c.Assert(err, qt.IsNil)
		trimmed := bson.D{}
		for _, element := range elements[1:] {
			trimmed = append(trimmed, bson.E{Key: element.Key(), Value: element.Value()})
		}
		text, err := bson.MarshalExtJSON(trimmed, true, false)
		c.Assert(err, qt.IsNil)
		out = append(out, string(text))
	}
	return out
}

// count returns how many documents of collection filter matches.
func (s server) count(c *qt.C, database, collection string, filter bson.D) int64 {
	c.Helper()
	n, err := s.client.Database(database).Collection(collection).CountDocuments(c.Context(), filter)
	c.Assert(err, qt.IsNil)
	return n
}

// collections returns the names of the database's collections.
func (s server) collections(c *qt.C, database string) []string {
	c.Helper()
	names, err := s.client.Database(database).ListCollectionNames(c.Context(), bson.D{})
	c.Assert(err, qt.IsNil)
	return names
}

// insertNumbered inserts n documents {_id: i, n: i} into collection, for i
// from 0.
func (s server) insertNumbered(c *qt.C, database, collection string, n int) {
	c.Helper()
	docs := make([]any, 0, n)
	for i := range n {
		docs = append(docs, bson.D{{Key: "_id", Value: int32(i)}, {Key: "n", Value: int32(i)}}) // #nosec G115 -- a test's few thousand documents
	}
	_, err := s.client.Database(database).Collection(collection).InsertMany(c.Context(), docs)
	c.Assert(err, qt.IsNil)
}
