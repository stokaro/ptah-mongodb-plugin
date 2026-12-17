//go:build integration

package integration_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// The password of the canary login holds characters a URI escapes, and the
// word canary-secret, which no output of Ptah may contain, raw or escaped.
const (
	canaryUser     = "canary"
	canaryPassword = "canary-secret:7/@x"
	canarySecret   = "canary-secret"
)

// createCanary creates the canary login in database with the dbOwner role
// and removes it when the test ends: dropping a database keeps its users.
func createCanary(c *qt.C, s server, database string) {
	c.Helper()
	s.must(c, database, bson.D{{Key: "createUser", Value: canaryUser}, {Key: "pwd", Value: canaryPassword}, {Key: "roles", Value: bson.A{"dbOwner"}}})
	c.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c.Check(s.client.Database(database).RunCommand(ctx, bson.D{{Key: "dropUser", Value: canaryUser}}).Err(), qt.IsNil)
	})
}

// seedList returns an address of database whose seed list names first,
// then the server's own host, with the canary login authenticated in
// database.
func (s server) seedList(c *qt.C, database, first string) string {
	c.Helper()
	parsed, err := url.Parse(s.address(c, database))
	c.Assert(err, qt.IsNil)
	parsed.User = url.UserPassword(canaryUser, canaryPassword)
	parsed.Host = first + "," + parsed.Host
	query := parsed.Query()
	query.Set("authSource", database)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// seedListOutcome is what a migration and an inspection through a seed
// list of an unreachable host and the server's own host report, and the
// notes the database then holds. On a replica set the driver finds the
// set's primary through the second seed. A standalone server found through
// a seed list of several hosts is removed from the topology, as MongoDB's
// server discovery specification says, so no server is ever selected and
// Ptah's connect timeout ends the command.
type seedListOutcome struct {
	code             int
	migrated, schema string
	notes            []string
}

var seedListOutcomes = map[string]seedListOutcome{
	"replicaset": {
		code: 0, migrated: `msg="All migrations applied successfully"`, schema: `mongodb_collection "notes" {`,
		notes: []string{`{"text":"through a seed list"}`},
	},
	"standalone": {
		code: 2, migrated: "error: error connecting to database: context deadline exceeded", schema: "error: connect to --url: context deadline exceeded",
		notes: make([]string, 0),
	},
}

// A seed list whose first host is an IPv6 literal, with a login whose
// password a URI has to escape, reaches the server through Ptah and the
// provider: a migration runs, and schema inspect reads the database. Nothing
// Ptah prints contains the password, raw or escaped.
func TestHostAddressesIPv6SeedListWithPassword(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, _ := server.freshDatabase(c)
	createCanary(c, server, database)
	server.must(c, database, bson.D{{Key: "create", Value: "notes"}})
	address := server.seedList(c, database, "[::1]:1")
	h := newCLI(c)
	h.writeMigration(c, "migrations", "notes",
		migrationFile(`{"op": "insert", "collection": "notes", "documents": [{"_id": "n1", "text": "through a seed list"}]}`),
		migrationFile(`{"op": "delete", "collection": "notes", "filter": {"_id": "n1"}, "multi": false}`),
	)
	want := seedListOutcomes[server.topology]

	migrated := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive", "--connect-timeout", "3s")...)
	inspected := h.run(c, append([]string{"schema", "inspect", "--db-url", address, "--format", "hcl", "--connect-timeout", "3s"}, h.provider()...)...)

	c.Assert(migrated.code, qt.Equals, want.code)
	c.Assert(migrated.stderr, qt.Contains, want.migrated)
	c.Assert(migrated.output(), qt.Not(qt.Contains), canarySecret)
	c.Assert(server.documents(c, database, "notes"), qt.DeepEquals, want.notes)
	c.Assert(inspected.code, qt.Equals, want.code)
	c.Assert(inspected.output(), qt.Contains, want.schema)
	c.Assert(inspected.output(), qt.Not(qt.Contains), canarySecret)
}

// A wrong password is refused by the server, and neither password appears
// in what Ptah prints.
func TestHostAddressesWrongPassword(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, _ := server.freshDatabase(c)
	createCanary(c, server, database)
	parsed, err := url.Parse(server.address(c, database))
	c.Assert(err, qt.IsNil)
	parsed.User = url.UserPassword(canaryUser, "canary-wrong:9/@y")
	query := parsed.Query()
	query.Set("authSource", database)
	parsed.RawQuery = query.Encode()
	h := newCLI(c)

	inspected := h.run(c, append([]string{"schema", "inspect", "--db-url", parsed.String(), "--format", "hcl"}, h.provider()...)...)

	c.Assert(inspected.code, qt.Equals, 2)
	c.Assert(inspected.stderr, qt.Contains, "error: connect to --url: provider open session failed (Unauthenticated): the MongoDB server refused the credentials")
	c.Assert(inspected.output(), qt.Not(qt.Contains), "canary-wrong")
	c.Assert(inspected.output(), qt.Not(qt.Contains), canarySecret)
}

// A mongodb+srv address selects the provider by the engine's alias, with or
// without --provider-engine. The SRV lookup of a name that does not exist
// fails, and the refusal is the provider's, without the password.
func TestHostAddressesSRV(t *testing.T) {
	address := "mongodb+srv://" + url.UserPassword(canaryUser, canaryPassword).String() + "@ptah-e2e.invalid/app"
	for _, test := range []struct {
		name  string
		flags []string
	}{
		{name: "with --provider-engine", flags: []string{"--provider-engine", model.Engine}},
		{name: "without --provider-engine", flags: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newCLI(c)

			inspected := h.run(c, append([]string{"schema", "inspect", "--db-url", address, "--format", "hcl", "--provider-config", h.manifest}, test.flags...)...)

			c.Assert(inspected.code, qt.Equals, 2)
			c.Assert(inspected.stderr, qt.Equals,
				"error: connect to --url: provider open session failed (Unavailable): the SRV record of the address could not be resolved\n")
			c.Assert(inspected.output(), qt.Not(qt.Contains), canarySecret)
		})
	}
}
