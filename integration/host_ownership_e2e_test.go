//go:build integration

package integration_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// keptObjects are the namespaces the server holds once hostSchema is applied
// and a collection and a view no declaration names are created beside it.
var keptObjects = append([]string{`collection kept {}`}, append(hostSchemaObjects, `view kept_view {"viewOn":"kept","pipeline":[]}`)...)

// keptIndex is an index on a declared collection that the declaration does
// not name.
const keptIndex = `{"v":{"$numberInt":"2"},"key":{"kept":{"$numberInt":"1"}},"name":"kept_1"}`

// A collection, a view and an index the HCL does not declare survive schema
// apply: the plan is empty. Once the collection declares indexes = "all",
// its undeclared index is dropped, and the collection and the view the
// HCL leaves out still stay.
func TestHostSchemaUndeclaredObjects(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)
	h.write(c, "all.hcl", strings.Replace(hostSchema, "  validation_action = \"error\"\n", "  validation_action = \"error\"\n  indexes           = \"all\"\n", 1))
	h.applySchema(c, address, "schema.hcl")
	server.must(c, database, bson.D{{Key: "create", Value: "kept"}})
	server.must(c, database, bson.D{{Key: "create", Value: "kept_view"}, {Key: "viewOn", Value: "kept"}, {Key: "pipeline", Value: bson.A{}}})
	server.must(c, database, bson.D{{Key: "createIndexes", Value: "users"}, {Key: "indexes", Value: bson.A{bson.D{{Key: "key", Value: bson.D{{Key: "kept", Value: 1}}}, {Key: "name", Value: "kept_1"}}}}})

	kept := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("schema.hcl"), "--tx-mode", "none", "--auto-approve"}, h.provider()...)...)

	c.Assert(kept.code, qt.Equals, 0)
	c.Assert(kept.stdout, qt.Contains, synced)
	c.Assert(server.namespaces(c, database), qt.DeepEquals, keptObjects)
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, append(append([]string(nil), hostUsersIndexes...), keptIndex))

	h.applySchema(c, address, "all.hcl")

	c.Assert(server.namespaces(c, database), qt.DeepEquals, keptObjects)
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostUsersIndexes)
}

// absentSchema is hostSchema with the sessions collection and the unique
// index declared absent.
const absentSchema = `mongodb_collection "users" {
  validator         = <<-EOT
    {"$jsonSchema": {"required": ["email"]}}
  EOT
  validation_level  = "strict"
  validation_action = "error"
}

mongodb_collection "sessions" {
  absent = true
}

mongodb_index "email_1" {
  collection = "users"
  absent     = true
}

mongodb_view "adults" {
  view_on  = "users"
  pipeline = <<-EOT
    [{"$match": {"age": {"$gte": {"$numberInt": "18"}}}}]
  EOT
}
`

// Declaring objects absent drops them, under the plan policy: dropping a
// collection and a unique index is destructive, so an operator who does
// not approve it changes nothing, and an approval drops both. A second plan
// is empty while the absent blocks stay.
func TestHostSchemaAbsentObjects(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)
	h.write(c, "absent.hcl", absentSchema)
	h.applySchema(c, address, "schema.hcl")
	apply := append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("absent.hcl"), "--tx-mode", "none"}, h.provider()...)

	declined := h.runWithInput(c, "no\n", apply...)

	c.Assert(declined.code, qt.Equals, 0)
	c.Assert(declined.stdout, qt.Contains, "Plan rating: destructive")
	c.Assert(declined.stdout, qt.Contains, "drops the collection and every document in it; recreating it does not restore them (destructive)")
	c.Assert(declined.stdout, qt.Contains, "drops a unique index: the server stops refusing documents that share its key, "+
		"and once one is written the index cannot be built again (destructive)")
	c.Assert(declined.stdout, qt.Contains, "Schema apply canceled.")
	c.Assert(server.namespaces(c, database), qt.DeepEquals, hostSchemaObjects)
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostUsersIndexes)

	approved := h.run(c, append(apply, "--auto-approve")...)

	c.Assert(approved.code, qt.Equals, 0)
	c.Assert(approved.stdout, qt.Contains, "Schema apply completed successfully.")
	c.Assert(server.namespaces(c, database), qt.DeepEquals, []string{hostSchemaObjects[1], hostSchemaObjects[2]})
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostUsersIndexes[:1])

	replanned := h.run(c, append(apply, "--dry-run")...)

	c.Assert(replanned.code, qt.Equals, 0)
	c.Assert(replanned.stdout, qt.Contains, synced)
}

// renamedSchema renames users to people: the collection, its index and the
// view's source follow the new name.
var renamedSchema = strings.NewReplacer(
	`mongodb_collection "users" {`, "mongodb_collection \"people\" {\n  renamed_from      = \"users\"",
	`collection = "users"`, `collection = "people"`,
	`view_on  = "users"`, `view_on  = "people"`,
).Replace(hostSchema)

// A collection declared with renamed_from is renamed with its documents and
// indexes, and a second plan is empty while renamed_from stays and once it
// is removed.
func TestHostSchemaRename(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)
	h.write(c, "renamed.hcl", renamedSchema)
	h.write(c, "settled.hcl", strings.Replace(renamedSchema, "  renamed_from      = \"users\"\n", "", 1))
	h.applySchema(c, address, "schema.hcl")
	server.insert(c, database, "users", `[{"email":"a"},{"email":"b"}]`)
	uuid := server.collectionUUID(c, database, "users")

	planned := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("renamed.hcl"), "--tx-mode", "none", "--dry-run"}, h.provider()...)...)

	c.Assert(planned.code, qt.Equals, 0)
	c.Assert(planned.stdout, qt.Contains, "renames the collection in its database; a reader or writer of the old name finds no collection")

	h.applySchema(c, address, "renamed.hcl")

	c.Assert(server.namespaces(c, database), qt.DeepEquals, []string{
		`collection people {"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"strict","validationAction":"error"}`,
		hostSchemaObjects[0],
		`view adults {"viewOn":"people","pipeline":[{"$match":{"age":{"$gte":{"$numberInt":"18"}}}}]}`,
	})
	c.Assert(server.indexSpecs(c, database, "people"), qt.DeepEquals, hostUsersIndexes)
	c.Assert(server.collectionUUID(c, database, "people"), qt.DeepEquals, uuid)
	c.Assert(server.count(c, database, "people", bson.D{}), qt.Equals, int64(2))

	for _, file := range []string{"renamed.hcl", "settled.hcl"} {
		replanned := h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path(file), "--tx-mode", "none", "--dry-run"}, h.provider()...)...)

		c.Assert(replanned.code, qt.Equals, 0)
		c.Assert(replanned.stdout, qt.Contains, synced)
	}
}
