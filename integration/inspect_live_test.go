//go:build integration

package integration_test

import (
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// The server the tests run against is the one the environment names.
func TestServerMatchesEnvironmentLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	_, address := server.freshDatabase(c)

	session := openSession(c, startProvider(c), address)

	c.Assert(strings.HasPrefix(session.GetServerVersion(), server.line+"."), qt.IsTrue, qt.Commentf("server %s, line %s", session.GetServerVersion(), server.line))
	c.Assert(server.featureCompatibility(c), qt.Equals, server.line)
	c.Assert(server.replicaSet(c), qt.Equals, server.topology == "replicaset")
	c.Logf("MongoDB %s, featureCompatibilityVersion %s, %s", session.GetServerVersion(), server.featureCompatibility(c), server.topology)
}

// roundTrip is a set of objects written the way a user declares them, each
// with what the server stores for it differing only by a default the server
// writes or a field it generates.
var roundTrip = []declaration{
	{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"bsonType":"object","required":["email"],` +
		`"properties":{"email":{"bsonType":"string"},"age":{"bsonType":"int","minimum":{"$numberInt":"0"}}}}},` +
		`"validationLevel":"strict","validationAction":"error"}`},
	{kind: model.KindCollection, name: "events", doc: `{"validator":{"$or":[{"kind":{"$in":["a","b"]}},{"at":{"$type":"date"}}]},"validationLevel":"moderate"}`},
	{kind: model.KindCollection, name: "plain", doc: `{}`},
	{kind: model.KindCollection, name: "fr", doc: `{"collation":{"locale":"fr","strength":{"$numberInt":"2"}}}`},
	{kind: model.KindCollection, name: "log", doc: `{"capped":true,"size":{"$numberInt":"65536"},"max":{"$numberInt":"100"}}`},
	{kind: model.KindCollection, name: "names.with.dots", doc: `{}`},
	{kind: model.KindCollection, name: "MixedCase", doc: `{}`},
	{kind: model.KindView, name: "adults", doc: `{"viewOn":"users","pipeline":[{"$match":{"age":{"$gte":{"$numberInt":"18"}}}},{"$project":{"email":{"$numberInt":"1"}}}]}`},
	{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}},"unique":true}`},
	{kind: model.KindIndex, collection: "users", name: "age_-1_email_1", doc: `{"key":{"age":{"$numberInt":"-1"},"email":{"$numberInt":"1"}},` +
		`"partialFilterExpression":{"age":{"$gt":{"$numberInt":"0"}}},"hidden":false,"unique":false}`},
	{kind: model.KindIndex, collection: "events", name: "at_ttl", doc: `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberLong":"3600"}}`},
	{kind: model.KindIndex, collection: "events", name: "at_zero", doc: `{"key":{"at":{"$numberInt":"-1"}},"expireAfterSeconds":{"$numberInt":"0"}}`},
	{kind: model.KindIndex, collection: "events", name: "body_text", doc: `{"key":{"title":"text","body":"text"},"weights":{"title":{"$numberInt":"5"}}}`},
	{kind: model.KindIndex, collection: "events", name: "where_2dsphere", doc: `{"key":{"where":"2dsphere"}}`},
	{kind: model.KindIndex, collection: "events", name: "kind_hashed", doc: `{"key":{"kind":"hashed"}}`},
	{kind: model.KindIndex, collection: "events", name: "sparse_1", doc: `{"key":{"s":{"$numberInt":"1"}},"sparse":true}`},
	{kind: model.KindIndex, collection: "events", name: "wild", doc: `{"key":{"$**":{"$numberInt":"1"}},"wildcardProjection":{"kind":{"$numberInt":"0"}}}`},
	{kind: model.KindIndex, collection: "fr", name: "inherits", doc: `{"key":{"x":{"$numberInt":"1"}}}`},
	{kind: model.KindIndex, collection: "fr", name: "simple", doc: `{"key":{"y":{"$numberInt":"1"}},"collation":{"locale":"simple"}}`},
	{kind: model.KindIndex, collection: "names.with.dots", name: "a.b_1", doc: `{"key":{"a.b":{"$numberInt":"1"}}}`},
	{kind: model.KindIndex, collection: "MixedCase", name: "Upper_1", doc: `{"key":{"Upper":{"$numberInt":"1"}}}`},
}

// Objects created from their declarations inspect back as those
// declarations: compared through the provider, nothing changes and nothing
// is undecided. The provider created nothing on the server.
func TestInspectRoundTripLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	for _, d := range roundTrip {
		server.must(c, database, d.command(c))
	}
	client := startProvider(c)
	session := openSession(c, client, address)
	before := catalog(c, server, database)

	current, schema := currentState(c, client, session)
	changes := compareModels(c, client, database, desiredState(c, client, database, roundTrip), current)

	c.Assert(changes, qt.DeepEquals, []string(nil))
	c.Assert(schema.GetComplete(), qt.IsTrue)
	c.Assert(catalog(c, server, database), qt.DeepEquals, before)
	c.Assert(subjects(c, schema), qt.DeepEquals, []string{
		"collection MixedCase COMPLETE",
		"collection events COMPLETE",
		"collection fr COMPLETE",
		"collection log COMPLETE",
		"collection names.with.dots COMPLETE",
		"collection plain COMPLETE",
		"collection system.views UNREPRESENTABLE",
		"collection users COMPLETE",
		"index MixedCase/Upper_1 COMPLETE",
		"index MixedCase/_id_ COMPLETE",
		"index events/_id_ COMPLETE",
		"index events/at_ttl COMPLETE",
		"index events/at_zero COMPLETE",
		"index events/body_text COMPLETE",
		"index events/kind_hashed COMPLETE",
		"index events/sparse_1 COMPLETE",
		"index events/where_2dsphere COMPLETE",
		"index events/wild COMPLETE",
		"index fr/_id_ COMPLETE",
		"index fr/inherits COMPLETE",
		"index fr/simple COMPLETE",
		"index log/_id_ COMPLETE",
		"index names.with.dots/_id_ COMPLETE",
		"index names.with.dots/a.b_1 COMPLETE",
		"index plain/_id_ COMPLETE",
		"index users/_id_ COMPLETE",
		"index users/age_-1_email_1 COMPLETE",
		"index users/email_1 COMPLETE",
		"view adults COMPLETE",
	})
}

// catalog is what listCollections and listIndexes report for database, as
// canonical Extended JSON, to show inspection changed nothing.
func catalog(c *qt.C, server server, database string) []string {
	c.Helper()
	cursor, err := server.client.Database(database).ListCollections(c.Context(), bson.D{})
	c.Assert(err, qt.IsNil)
	var collections []bson.Raw
	c.Assert(cursor.All(c.Context(), &collections), qt.IsNil)
	var out []string
	for _, collection := range collections {
		out = append(out, collection.String())
		if collection.Lookup("type").StringValue() != "collection" {
			continue
		}
		indexes, err := server.client.Database(database).Collection(collection.Lookup("name").StringValue()).Indexes().List(c.Context())
		c.Assert(err, qt.IsNil)
		var specs []bson.Raw
		c.Assert(indexes.All(c.Context(), &specs), qt.IsNil)
		for _, spec := range specs {
			out = append(out, spec.String())
		}
	}
	slices.Sort(out)
	return out
}

// subjects renders the subject coverage of an inspection, sorted.
func subjects(c *qt.C, schema *protocol.Schema) []string {
	c.Helper()
	var out []string
	for _, subject := range schema.GetCoverage().GetSubjects() {
		parsed, err := model.ParseReference(subject.GetNormalizedSubject())
		c.Assert(err, qt.IsNil)
		out = append(out, label(parsed)+" "+subject.GetKnowledge().GetState().String())
	}
	slices.Sort(out)
	return out
}

// A session and its inspection name the target profile the host negotiated:
// the engine's features less the two-way ones the host does not list. A host
// binds a declared value to that profile and compares values of one profile
// only, and it refuses an inspection whose profile differs from its
// session's.
func TestSessionTargetFeaturesLive(t *testing.T) {
	for _, test := range []struct {
		name         string
		hostFeatures []string
		hcl          bool
	}{
		{name: "a host listing errors.reasons", hostFeatures: []string{provider.ErrorReasonsFeature}, hcl: false},
		{name: "a host listing HCL source", hostFeatures: []string{provider.ErrorReasonsFeature, provider.HCLSourceFeature, provider.HCLNumbersFeature}, hcl: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			server := liveServer(c)
			_, address := server.freshDatabase(c)
			client := startProviderListing(c, test.hostFeatures)
			session := openSession(c, client, address)

			schema, err := client.Inspect(c.Context(), &protocol.InspectRequest{SessionId: session.GetId()})

			c.Assert(err, qt.IsNil)
			negotiated := provider.NegotiatedDescription(backend.Description(), test.hostFeatures).GetEngines()[0].GetFeatures()
			c.Assert(session.GetFeatures(), qt.DeepEquals, negotiated)
			c.Assert(schema.GetTargetFeatures(), qt.DeepEquals, negotiated)
			c.Assert(slices.Contains(session.GetFeatures(), provider.HCLSourceFeature), qt.Equals, test.hcl)
			c.Assert(session.GetFeatures(), qt.Contains, provider.LocksFeature)
		})
	}
}

// Inspecting a database the server does not hold reports it empty and
// complete, and does not create it.
func TestInspectAbsentDatabaseLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	client := startProvider(c)
	session := openSession(c, client, address)

	schema, err := client.Inspect(c.Context(), &protocol.InspectRequest{SessionId: session.GetId()})

	c.Assert(err, qt.IsNil)
	c.Assert(schema.GetComplete(), qt.IsTrue)
	c.Assert(schema.GetNativeObjects(), qt.HasLen, 0)
	names, err := server.client.ListDatabaseNames(c.Context(), bson.D{{Key: "name", Value: database}})
	c.Assert(err, qt.IsNil)
	c.Assert(names, qt.HasLen, 0)
}
