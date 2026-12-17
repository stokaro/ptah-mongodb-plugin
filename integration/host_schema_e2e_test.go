//go:build integration

package integration_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// hostSchema declares a collection with a validator, a collection with a
// TTL index, a unique index and a view, as a user writes them in HCL.
const hostSchema = `mongodb_collection "users" {
  validator         = <<-EOT
    {"$jsonSchema": {"required": ["email"]}}
  EOT
  validation_level  = "strict"
  validation_action = "error"
}

mongodb_collection "sessions" {
}

mongodb_index "email_1" {
  collection = "users"
  unique     = true

  key {
    path = "email"
    kind = "ascending"
  }
}

mongodb_index "expires_1" {
  collection  = "sessions"
  ttl_seconds = 3600

  key {
    path = "createdAt"
    kind = "ascending"
  }
}

mongodb_view "adults" {
  view_on  = "users"
  pipeline = <<-EOT
    [{"$match": {"age": {"$gte": {"$numberInt": "18"}}}}]
  EOT
}
`

// hostSchemaObjects and hostSchemaIndexes are what the server holds once
// hostSchema is applied.
var (
	hostSchemaObjects = []string{
		`collection sessions {}`,
		`collection users {"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"strict","validationAction":"error"}`,
		`view adults {"viewOn":"users","pipeline":[{"$match":{"age":{"$gte":{"$numberInt":"18"}}}}]}`,
	}
	hostUsersIndexes = []string{
		`{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`,
		`{"v":{"$numberInt":"2"},"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true}`,
	}
	hostSessionsIndexes = []string{
		`{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`,
		`{"v":{"$numberInt":"2"},"key":{"createdAt":{"$numberInt":"1"}},"name":"expires_1","expireAfterSeconds":{"$numberInt":"3600"}}`,
	}
)

// synced is what schema apply prints when the database holds the
// declaration.
const synced = "Schema is synced, no changes to be made."

// planDocument is the part of a saved schema plan that says what it does.
type planDocument struct {
	Dialect     string `json:"dialect"`
	Destructive bool   `json:"destructive"`
	Statements  []struct {
		Native struct {
			Kind    string `json:"kind"`
			Subject string `json:"subject"`
		} `json:"native"`
		Severity string `json:"severity"`
		Reason   string `json:"reason"`
	} `json:"statements"`
}

// steps renders a plan's statements as "kind subject severity: reason".
func (p planDocument) steps() []string {
	out := make([]string, 0, len(p.Statements))
	for _, statement := range p.Statements {
		kind := strings.TrimPrefix(statement.Native.Kind, "ptah.run/mongodb/")
		out = append(out, kind+" "+statement.Native.Subject+" "+statement.Severity+": "+statement.Reason)
	}
	return out
}

// blocks returns the labels of the top-level blocks of an HCL file, in the
// order the file writes them.
func blocks(hcl string) []string {
	var out []string
	for line := range strings.Lines(hcl) {
		label, opens := strings.CutSuffix(strings.TrimRight(line, "\n"), " {")
		if opens && strings.HasPrefix(label, "mongodb_") {
			out = append(out, label)
		}
	}
	return out
}

// applySchema applies the HCL file name of the working directory to address,
// approved, and fails the test when it does not complete.
func (h cli) applySchema(c *qt.C, address, name string) {
	c.Helper()
	result := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path(name), "--tx-mode", "none", "--auto-approve"}, h.provider()...)...)
	c.Assert(result.code, qt.Equals, 0)
	c.Assert(result.stdout, qt.Contains, "Schema apply completed successfully.")
}

// A user plans an HCL file of collections, indexes and a view, applies it,
// and the server holds exactly that. A second plan is empty, and so is a
// plan of the HCL that schema inspect exports from the database.
func TestHostSchemaApply(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)

	planned := h.run(c, append([]string{"schema", "plan", "--db-url", address, "--schema-file", h.path("schema.hcl"), "--dry-run"}, h.provider()...)...)

	c.Assert(planned.code, qt.Equals, 0)
	var plan planDocument
	c.Assert(json.Unmarshal([]byte(planned.stdout), &plan), qt.IsNil)
	c.Assert(plan.Dialect, qt.Equals, "mongodb")
	c.Assert(plan.Destructive, qt.IsTrue)
	c.Assert(plan.steps(), qt.DeepEquals, []string{
		"collection sessions safe: creates a namespace that does not exist",
		"collection users safe: creates a namespace that does not exist",
		`index [namespace=["sessions"]] expires_1 destructive: a TTL index deletes the documents it expires, existing ones included`,
		`index [namespace=["users"]] email_1 warning: a unique index refuses duplicate writes, and its build fails on duplicates`,
		"view adults safe: creates a namespace that does not exist",
	})
	c.Assert(server.namespaces(c, database), qt.HasLen, 0)

	h.applySchema(c, address, "schema.hcl")

	c.Assert(server.namespaces(c, database), qt.DeepEquals, hostSchemaObjects)
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostUsersIndexes)
	c.Assert(server.indexSpecs(c, database, "sessions"), qt.DeepEquals, hostSessionsIndexes)

	replanned := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("schema.hcl"), "--tx-mode", "none", "--dry-run"}, h.provider()...)...)

	c.Assert(replanned.code, qt.Equals, 0)
	c.Assert(replanned.stdout, qt.Contains, synced)

	exported := h.run(c, append([]string{"schema", "inspect", "--db-url", address}, h.provider()...)...)

	c.Assert(exported.code, qt.Equals, 0)
	c.Assert(exported.stdout, qt.Contains, "mongodb_index \"expires_1\" {\n  collection = \"sessions\"\n  ttl_seconds = 3600\n")
	c.Assert(exported.stdout, qt.Contains, "mongodb_index \"email_1\" {\n  collection = \"users\"\n  unique = true\n")
	c.Assert(exported.stdout, qt.Contains, `mongodb_view "adults" {`)
	c.Assert(blocks(exported.stdout), qt.DeepEquals, []string{
		`mongodb_collection "sessions"`, `mongodb_collection "users"`, `mongodb_index "email_1"`, `mongodb_index "expires_1"`, `mongodb_view "adults"`,
	})
	h.write(c, "exported.hcl", exported.stdout)

	reread := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("exported.hcl"), "--tx-mode", "none", "--dry-run"}, h.provider()...)...)

	c.Assert(reread.code, qt.Equals, 0)
	c.Assert(reread.stdout, qt.Contains, synced)
	c.Assert(server.namespaces(c, database), qt.DeepEquals, hostSchemaObjects)
}

// Giving an existing index a TTL deletes the documents it expires, so the
// plan rates it destructive: an operator who does not approve it changes
// nothing, and an approval applies it.
func TestHostSchemaDestructiveChange(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", strings.Replace(hostSchema, "  ttl_seconds = 3600\n", "", 1))
	h.write(c, "ttl.hcl", hostSchema)
	withoutTTL := []string{hostSessionsIndexes[0], `{"v":{"$numberInt":"2"},"key":{"createdAt":{"$numberInt":"1"}},"name":"expires_1"}`}
	h.applySchema(c, address, "schema.hcl")
	c.Assert(server.indexSpecs(c, database, "sessions"), qt.DeepEquals, withoutTTL)
	apply := append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("ttl.hcl"), "--tx-mode", "none"}, h.provider()...)

	declined := h.runWithInput(c, "no\n", apply...)

	c.Assert(declined.code, qt.Equals, 0)
	c.Assert(declined.stdout, qt.Contains, "Plan rating: destructive")
	c.Assert(declined.stdout, qt.Contains, "a new or shorter TTL deletes documents; restoring it does not bring them back (destructive)")
	c.Assert(declined.stdout, qt.Contains, "Schema apply canceled.")
	c.Assert(server.indexSpecs(c, database, "sessions"), qt.DeepEquals, withoutTTL)

	approved := h.run(c, append(apply, "--auto-approve")...)

	c.Assert(approved.code, qt.Equals, 0)
	c.Assert(approved.stdout, qt.Contains, "Schema apply completed successfully.")
	c.Assert(server.indexSpecs(c, database, "sessions"), qt.DeepEquals, hostSessionsIndexes)
}

// An index whose key pattern changes is replaced through ptah: the provider
// plans the drop and the creation, ordered, and the drop of a unique index
// lifts its guarantee until the build ends, so the plan is destructive. An
// operator who does not approve it changes nothing; an approval rebuilds
// the index under its name, and the documents stay.
func TestHostSchemaIndexReplacement(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)
	h.write(c, "rekeyed.hcl", strings.Replace(hostSchema, "    path = \"email\"\n    kind = \"ascending\"\n  }\n",
		"    path = \"email\"\n    kind = \"ascending\"\n  }\n  key {\n    path = \"tenant\"\n    kind = \"ascending\"\n  }\n", 1))
	h.applySchema(c, address, "schema.hcl")
	server.insert(c, database, "users", `[{"_id":"a","email":"a@example.com","tenant":"x"},{"_id":"b","email":"b@example.com","tenant":"x"}]`)
	rekeyed := []string{hostUsersIndexes[0], `{"v":{"$numberInt":"2"},"key":{"email":{"$numberInt":"1"},"tenant":{"$numberInt":"1"}},"name":"email_1","unique":true}`}
	apply := append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("rekeyed.hcl"), "--tx-mode", "none"}, h.provider()...)

	declined := h.runWithInput(c, "no\n", apply...)

	c.Assert(declined.code, qt.Equals, 0)
	c.Assert(declined.stdout, qt.Contains, "Plan rating: destructive")
	c.Assert(declined.stdout, qt.Contains, "drops a unique index to build it again: until the build ends the server accepts "+
		"documents that share its key, and a build over them fails (destructive)")
	c.Assert(declined.stdout, qt.Contains, "a unique index refuses duplicate writes, and its build fails on duplicates (warning)")
	c.Assert(declined.stdout, qt.Contains, "Schema apply canceled.")
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostUsersIndexes)

	approved := h.run(c, append(apply, "--auto-approve")...)

	c.Assert(approved.code, qt.Equals, 0)
	c.Assert(approved.stdout, qt.Contains, "Schema apply completed successfully.")
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, rekeyed)
	c.Assert(server.count(c, database, "users", bson.D{}), qt.Equals, int64(2))

	replanned := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("rekeyed.hcl"), "--tx-mode", "none", "--dry-run"}, h.provider()...)...)

	c.Assert(replanned.code, qt.Equals, 0)
	c.Assert(replanned.stdout, qt.Contains, synced)
}

// A saved plan carries the UUID of each collection it changes. Applied after
// the collection was dropped and created again under its name, it is
// refused as not applied and changes nothing, rather than changing a
// collection it never read.
func TestHostSchemaSavedPlanAfterDrift(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)
	h.write(c, "more.hcl", hostSchema+`
mongodb_index "name_1" {
  collection = "users"

  key {
    path = "name"
    kind = "ascending"
  }
}
`)
	h.applySchema(c, address, "schema.hcl")
	saved := h.run(c, append([]string{"schema", "plan", "--db-url", address, "--schema-file", h.path("more.hcl"), "--output", h.path("plan.json")}, h.provider()...)...)
	c.Assert(saved.code, qt.Equals, 0)
	_, err := os.Stat(h.path("plan.json"))
	c.Assert(err, qt.IsNil)
	server.must(c, database, bson.D{{Key: "drop", Value: "users"}})
	server.must(c, database, bson.D{{Key: "create", Value: "users"}, {Key: "validator", Value: bson.D{{Key: "$jsonSchema", Value: bson.D{{Key: "required", Value: bson.A{"email"}}}}}},
		{Key: "validationLevel", Value: "strict"}, {Key: "validationAction", Value: "error"}})
	server.must(c, database, bson.D{{Key: "createIndexes", Value: "users"}, {Key: "indexes", Value: bson.A{
		bson.D{{Key: "key", Value: bson.D{{Key: "email", Value: 1}}}, {Key: "name", Value: "email_1"}, {Key: "unique", Value: true}},
	}}})

	applied := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--plan", h.path("plan.json"), "--tx-mode", "none", "--auto-approve"}, h.provider()...)...)

	c.Assert(applied.code, qt.Not(qt.Equals), 0)
	c.Assert(applied.stderr, qt.Contains, "NOT_APPLIED (0 units confirmed applied)")
	c.Assert(applied.stderr, qt.Contains, `createIndex of index "name_1" on collection "users": the server refused the command (CollectionUUIDMismatch, 361): `+
		"the collection was dropped or replaced since the plan read it (CollectionUUIDMismatch); plan again")
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostUsersIndexes)
}
