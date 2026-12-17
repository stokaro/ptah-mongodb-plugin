//go:build integration

package integration_test

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// login is a user the test creates in its database, with the privileges
// its role grants.
type login struct {
	user       string
	privileges func(database string) bson.A
}

var logins = []login{
	{"lister", func(database string) bson.A {
		return bson.A{bson.D{{Key: "resource", Value: bson.D{{Key: "db", Value: database}, {Key: "collection", Value: ""}}}, {Key: "actions", Value: bson.A{"listCollections"}}}}
	}},
	{"partial", func(database string) bson.A {
		return bson.A{
			bson.D{{Key: "resource", Value: bson.D{{Key: "db", Value: database}, {Key: "collection", Value: ""}}}, {Key: "actions", Value: bson.A{"listCollections"}}},
			bson.D{{Key: "resource", Value: bson.D{{Key: "db", Value: database}, {Key: "collection", Value: "users"}}}, {Key: "actions", Value: bson.A{"listIndexes"}}},
		}
	}},
	{"outsider", func(string) bson.A { return bson.A{} }},
}

// coverageByAuth is what each login's inspection knows, by whether the
// server checks privileges: a refused listIndexes leaves that collection's
// indexes uninspected, a refused listCollections leaves the database
// uninspected, and nothing is reported as an empty database.
var coverageByAuth = map[string][][]string{
	"enforced": {
		{
			"collection [] COMPLETE", "index [] COMPLETE", "index [orders] UNINSPECTED", "index [users] UNINSPECTED", "view [] COMPLETE",
			"collection orders COMPLETE", "collection users COMPLETE",
		},
		{
			"collection [] COMPLETE", "index [] COMPLETE", "index [orders] UNINSPECTED", "view [] COMPLETE",
			"collection orders COMPLETE", "collection users COMPLETE", "index users/_id_ COMPLETE", "index users/email_1 COMPLETE",
		},
		{"collection [] UNINSPECTED", "index [] UNINSPECTED", "view [] UNINSPECTED"},
	},
	"none": {
		{
			"collection [] COMPLETE", "index [] COMPLETE", "view [] COMPLETE",
			"collection orders COMPLETE", "collection users COMPLETE", "index orders/_id_ COMPLETE", "index users/_id_ COMPLETE", "index users/email_1 COMPLETE",
		},
		{
			"collection [] COMPLETE", "index [] COMPLETE", "view [] COMPLETE",
			"collection orders COMPLETE", "collection users COMPLETE", "index orders/_id_ COMPLETE", "index users/_id_ COMPLETE", "index users/email_1 COMPLETE",
		},
		{
			"collection [] COMPLETE", "index [] COMPLETE", "view [] COMPLETE",
			"collection orders COMPLETE", "collection users COMPLETE", "index orders/_id_ COMPLETE", "index users/_id_ COMPLETE", "index users/email_1 COMPLETE",
		},
	},
}

// unauthenticatedByAuth is whether a client without a login may list the
// server's databases.
var unauthenticatedByAuth = map[string]string{"enforced": "refused", "none": "allowed"}

// Inspection under a login that may not read part of the catalog reports
// what it could not read as uninspected, with the reason, and never as an
// empty database. A login the server refuses opens no session.
func TestPrivilegesLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, _ := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "users"}})
	server.must(c, database, bson.D{{Key: "create", Value: "orders"}})
	server.must(c, database, declaration{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`}.command(c))
	c.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c.Check(server.client.Database(database).RunCommand(ctx, bson.D{{Key: "dropAllUsersFromDatabase", Value: 1}}).Err(), qt.IsNil)
		c.Check(server.client.Database(database).RunCommand(ctx, bson.D{{Key: "dropAllRolesFromDatabase", Value: 1}}).Err(), qt.IsNil)
	})
	for _, l := range logins {
		server.must(c, database, bson.D{{Key: "createRole", Value: l.user + "Role"}, {Key: "privileges", Value: l.privileges(database)}, {Key: "roles", Value: bson.A{}}})
		server.must(c, database, bson.D{{Key: "createUser", Value: l.user}, {Key: "pwd", Value: "ptah-live-password-0d9e"}, {Key: "roles", Value: bson.A{l.user + "Role"}}})
	}
	client := startProvider(c)

	var got [][]string
	for _, l := range logins {
		session := openSession(c, client, server.addressWithLogin(c, database, l.user, "ptah-live-password-0d9e"))
		schema, err := client.Inspect(c.Context(), &protocol.InspectRequest{SessionId: session.GetId()})
		c.Assert(err, qt.IsNil)
		c.Assert(schema.GetComplete(), qt.IsTrue)
		got = append(got, coverageLines(c, schema))
	}
	refused, err := client.Open(c.Context(), &protocol.OpenRequest{Engine: model.Engine, Address: server.addressWithLogin(c, database, "lister", "wrong-password-4205")})

	c.Assert(got, qt.DeepEquals, coverageByAuth[server.auth])
	c.Assert(err, qt.IsNotNil)
	c.Assert(err.Error(), qt.Equals, "provider open session failed (Unauthenticated): the MongoDB server refused the credentials")
	c.Assert(refused, qt.IsNil)
	c.Assert(unauthenticated(c, server), qt.Equals, unauthenticatedByAuth[server.auth])
}

// coverageLines renders each kind's regions as "kind [path] STATE" and each
// subject as "kind collection/name STATE", in the order the reply gives
// them.
func coverageLines(c *qt.C, schema *protocol.Schema) []string {
	c.Helper()
	var out []string
	for _, kind := range schema.GetCoverage().GetKinds() {
		for _, region := range kind.GetRegions() {
			path := "["
			for _, part := range region.GetScope().GetPathPrefix() {
				path += part.GetNormalized()
			}
			out = append(out, strings.TrimPrefix(kind.GetModel().GetKind(), "ptah.run/mongodb/")+" "+path+"] "+region.GetKnowledge().GetState().String())
		}
	}
	return append(slices.Sorted(slices.Values(out)), subjects(c, schema)...)
}

// unauthenticated reports whether the server lets a client without a login
// list its databases.
func unauthenticated(c *qt.C, server server) string {
	c.Helper()
	parsed, err := url.Parse(server.uri)
	c.Assert(err, qt.IsNil)
	parsed.User = nil
	client, err := mongo.Connect(options.Client().ApplyURI(parsed.String()).SetTimeout(30 * time.Second))
	c.Assert(err, qt.IsNil)
	defer func() { _ = client.Disconnect(context.Background()) }()
	_, err = client.ListDatabaseNames(c.Context(), bson.D{})
	return map[bool]string{true: "allowed", false: "refused"}[err == nil]
}
