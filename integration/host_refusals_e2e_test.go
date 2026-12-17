//go:build integration

package integration_test

import (
	"net/url"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// A member of a shard's replica set is read and never changed: schema
// inspect reads it, while schema apply and migrations up are refused with
// the provider's reason before anything is written.
func TestHostRefusalsShardMember(t *testing.T) {
	c := testcheck.New(t)
	shard := shardMember(c)
	database, address := shard.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", notesSchema)
	h.writeMigration(c, "migrations", "plans", plansUp, plansDown)

	inspected := h.run(c, append([]string{"schema", "inspect", "--db-url", address, "--format", "hcl"}, h.provider()...)...)
	applied := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("schema.hcl"), "--tx-mode", "none",
		"--auto-approve"}, h.provider()...)...)
	migrated := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive")...)

	c.Assert(inspected.code, qt.Equals, 0)
	c.Assert(applied.code, qt.Equals, 2)
	c.Assert(applied.stderr, qt.Contains, "provider lock outcome is NOT_ACQUIRED: "+reasonShardMember)
	c.Assert(migrated.code, qt.Equals, 2)
	c.Assert(migrated.stderr, qt.Contains, reasonShardMember)
	c.Assert(shard.collections(c, database), qt.HasLen, 0)
}

// notesSchema declares one collection.
const notesSchema = `mongodb_collection "notes" {
}
`

// documentDBHost is a host name of an Amazon DocumentDB cluster that does
// not resolve.
const documentDBHost = "ptah-e2e.cluster-c0abcdef.us-east-1.docdb.amazonaws.com:27017"

// productRefusals is what schema apply reports for a seed list naming an
// Amazon DocumentDB host and the server's own, by topology. On a replica set
// the provider connects through the second seed and refuses by the first
// host's name; a standalone server is never selected through a seed list
// of several hosts (see seedListOutcome).
var productRefusals = map[string]string{
	"replicaset": "error: acquire schema apply lock: provider lock outcome is NOT_ACQUIRED: the address names Amazon DocumentDB, " +
		"which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only",
	"standalone": "error: connect to --db-url: context deadline exceeded",
}

// An address that names a product implementing the MongoDB protocol on
// another engine is refused before anything is written.
func TestHostRefusalsProduct(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	parsed, err := url.Parse(address)
	c.Assert(err, qt.IsNil)
	parsed.Host = documentDBHost + "," + parsed.Host
	h := newCLI(c)
	h.write(c, "schema.hcl", notesSchema)

	applied := h.run(c, append([]string{"schema", "apply", "--db-url", parsed.String(), "--schema-file", h.path("schema.hcl"), "--tx-mode", "none",
		"--auto-approve", "--connect-timeout", "3s"}, h.provider()...)...)

	c.Assert(applied.code, qt.Equals, 2)
	c.Assert(applied.stderr, qt.Contains, productRefusals[server.topology])
	c.Assert(server.collections(c, database), qt.HasLen, 0)
}
