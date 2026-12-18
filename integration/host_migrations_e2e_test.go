//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// migrationFile is a mongodb.json file of units, each one line.
func migrationFile(units ...string) string {
	return "{\n  \"formatVersion\": {\"$numberInt\": \"1\"},\n  \"provider\": \"github.com/stokaro/ptah-mongodb-plugin\",\n  \"units\": [\n    " +
		strings.Join(units, ",\n    ") + "\n  ]\n}\n"
}

// The files of a directory with one authored migration: it checks a
// precondition, inserts plans, gives every user the free plan, backfills a
// lowercase email in batches of two, and checks the result. The down file
// undoes it.
var (
	plansUp = migrationFile(
		`{"op": "assert", "collection": "users", "filter": {"status": "legacy"}, "expect": "absent"}`,
		`{"op": "insert", "collection": "plans", "documents": [{"_id": "free", "seats": {"$numberInt": "1"}}, {"_id": "team", "seats": {"$numberInt": "10"}}]}`,
		`{"op": "update", "collection": "users", "filter": {"plan": {"$exists": false}}, "update": {"$set": {"plan": "free"}}, "multi": true, "expectedAtMost": {"$numberLong": "100"}}`,
		`{"op": "backfill", "collection": "users", "filter": {"emailLower": {"$exists": false}}, "update": [{"$set": {"emailLower": {"$toLower": "$email"}}}], `+
			`"batchSize": {"$numberInt": "2"}, "converges": true}`,
		`{"op": "assert", "collection": "plans", "filter": {}, "count": {"$numberLong": "2"}}`,
	)
	plansDown = migrationFile(
		`{"op": "update", "collection": "users", "filter": {}, "update": {"$unset": {"plan": "", "emailLower": ""}}, "multi": true, "expectedAtMost": {"$numberLong": "100"}}`,
		`{"op": "delete", "collection": "plans", "filter": {}, "multi": true, "expectedAtMost": {"$numberLong": "10"}}`,
	)
)

// seedUsers creates users with five documents and an empty plans
// collection: a document operation never creates a collection.
func seedUsers(c *qt.C, s server, database string) {
	c.Helper()
	docs := bson.A{}
	for i := range 5 {
		docs = append(docs, bson.D{{Key: "_id", Value: int32(i)}, {Key: "email", Value: "User" + strconv.Itoa(i) + "@Example.COM"}}) // #nosec G115 -- five documents
	}
	s.must(c, database, bson.D{{Key: "insert", Value: "users"}, {Key: "documents", Value: docs}})
	s.must(c, database, bson.D{{Key: "create", Value: "plans"}})
}

// seededUsers is users as seedUsers leaves it, and migratedUsers as plansUp
// leaves it.
var (
	seededUsers = []string{
		`{"email":"User0@Example.COM"}`, `{"email":"User1@Example.COM"}`, `{"email":"User2@Example.COM"}`,
		`{"email":"User3@Example.COM"}`, `{"email":"User4@Example.COM"}`,
	}
	migratedUsers = []string{
		`{"email":"User0@Example.COM","plan":"free","emailLower":"user0@example.com"}`,
		`{"email":"User1@Example.COM","plan":"free","emailLower":"user1@example.com"}`,
		`{"email":"User2@Example.COM","plan":"free","emailLower":"user2@example.com"}`,
		`{"email":"User3@Example.COM","plan":"free","emailLower":"user3@example.com"}`,
		`{"email":"User4@Example.COM","plan":"free","emailLower":"user4@example.com"}`,
	}
)

// migrations returns the arguments of a migrations verb against address
// with the directory dir of the working directory and the provider.
func (h cli) migrations(verb, address, dir string, extra ...string) []string {
	args := []string{"migrations", verb, "--db-url", address, "--migrations-dir", h.path(dir)}
	return append(append(args, extra...), h.provider()...)
}

// writeMigration writes an up and a down file of version 1 named name to
// dir and hashes the directory.
func (h cli) writeMigration(c *qt.C, dir, name, up, down string) {
	c.Helper()
	h.write(c, dir+"/0000000001_"+name+".up.mongodb.json", up)
	h.write(c, dir+"/0000000001_"+name+".down.mongodb.json", down)
	hashed := h.run(c, "migrations", "hash", "--dir", h.path(dir))
	c.Assert(hashed.code, qt.Equals, 0)
	c.Assert(hashed.stdout, qt.Contains, "2 migration file(s) hashed")
}

// sumNames returns the file names a ptah.sum covers, in its order.
func sumNames(sum string) []string {
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(sum), "\n")[1:] {
		name, _, _ := strings.Cut(line, " ")
		names = append(names, name)
	}
	return names
}

// migrationNames matches the names migrations generate writes for a
// migration named init: a version, the name, the direction and the
// provider's format, the down file first.
const migrationNames = `\[\d+_init\.down\.mongodb\.json \d+_init\.up\.mongodb\.json\]`

// A user generates a migration from an HCL file: Ptah writes an up and a
// down file in the provider's mongodb.json format, and migrations hash
// writes a ptah.sum that covers both. The migration applies the
// declaration, status reports it applied, and down reverts it.
func TestHostMigrationsGenerate(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)

	generated := h.run(c, append([]string{"migrations", "generate", "--db-url", address, "--schema-file", h.path("schema.hcl"),
		"--migrations-dir", h.path("migrations"), "--name", "init"}, h.provider()...)...)

	c.Assert(generated.code, qt.Equals, 0)
	entries, err := os.ReadDir(h.path("migrations"))
	c.Assert(err, qt.IsNil)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	c.Assert(fmt.Sprint(names), qt.Matches, migrationNames)

	hashed := h.run(c, "migrations", "hash", "--dir", h.path("migrations"))

	c.Assert(hashed.code, qt.Equals, 0)
	c.Assert(sumNames(h.read(c, "migrations/ptah.sum")), qt.DeepEquals, names)
	c.Assert(h.read(c, "migrations/"+names[1]), qt.Contains, `"op":"native"`)
	c.Assert(server.namespaces(c, database), qt.HasLen, 0)

	up := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive")...)

	c.Assert(up.code, qt.Equals, 0)
	c.Assert(server.namespaces(c, database), qt.DeepEquals, hostSchemaObjects)
	c.Assert(server.indexSpecs(c, database, "sessions"), qt.DeepEquals, hostSessionsIndexes)

	status := h.run(c, h.migrations("status", address, "migrations")...)

	c.Assert(status.code, qt.Equals, 0)
	c.Assert(status.stdout, qt.Contains, "Applied Migrations: 1\n")
	c.Assert(status.stdout, qt.Contains, "Pending Migrations: 0\n")

	down := h.run(c, h.migrations("down", address, "migrations", "--limit", "1", "--confirm")...)

	c.Assert(down.code, qt.Equals, 0)
	c.Assert(server.namespaces(c, database), qt.HasLen, 0)
	c.Assert(server.revisions(c, database), qt.HasLen, 0)
}

// hostStart is what two databases hold before a migration generated
// against one of them runs on the other: users as hostSchema declares it,
// email_1 not yet unique, and adults reading every user.
var (
	hostStart = []declaration{
		{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"strict","validationAction":"error"}`},
		{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`},
		{kind: model.KindView, name: "adults", doc: `{"viewOn":"users","pipeline":[]}`},
	}
	hostStartObjects = []string{
		`collection users {"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"strict","validationAction":"error"}`,
		`view adults {"viewOn":"users","pipeline":[]}`,
	}
	hostStartUsersIndexes = []string{
		`{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`,
		`{"v":{"$numberInt":"2"},"key":{"email":{"$numberInt":"1"}},"name":"email_1"}`,
	}
)

// A migration generated against one database runs on another that holds
// the same objects under collection UUIDs of its own: up leaves the
// declaration, down leaves the starting point, and the database it was
// generated against is not changed.
func TestHostMigrationsGeneratedForAnotherDatabase(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	generatedFrom, fromAddress := server.freshDatabase(c)
	database, address := server.freshDatabase(c)
	for _, d := range hostStart {
		server.must(c, generatedFrom, d.command(c))
		server.must(c, database, d.command(c))
	}
	h := newCLI(c)
	h.write(c, "schema.hcl", hostSchema)
	generated := h.run(c, append([]string{"migrations", "generate", "--db-url", fromAddress, "--schema-file", h.path("schema.hcl"),
		"--migrations-dir", h.path("migrations"), "--name", "init"}, h.provider()...)...)
	c.Assert(generated.code, qt.Equals, 0)
	hashed := h.run(c, "migrations", "hash", "--dir", h.path("migrations"))
	c.Assert(hashed.code, qt.Equals, 0)

	up := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive")...)

	c.Assert(up.code, qt.Equals, 0)
	c.Assert(server.namespaces(c, database), qt.DeepEquals, hostSchemaObjects)
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostUsersIndexes)
	c.Assert(server.indexSpecs(c, database, "sessions"), qt.DeepEquals, hostSessionsIndexes)
	c.Assert(server.namespaces(c, generatedFrom), qt.DeepEquals, hostStartObjects)

	down := h.run(c, h.migrations("down", address, "migrations", "--limit", "1", "--confirm")...)

	c.Assert(down.code, qt.Equals, 0)
	c.Assert(server.namespaces(c, database), qt.DeepEquals, hostStartObjects)
	c.Assert(server.indexSpecs(c, database, "users"), qt.DeepEquals, hostStartUsersIndexes)
	c.Assert(server.revisions(c, database), qt.HasLen, 0)
}

// An authored migration of document operations and a converging backfill
// runs through Ptah: the data-safety gate, which reads SQL, refuses it until
// the operator reviews it; up applies every unit and records the revision;
// status reports it; down runs the down file and removes the revision.
func TestHostMigrationsAuthored(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	seedUsers(c, server, database)
	h := newCLI(c)
	h.writeMigration(c, "migrations", "plans", plansUp, plansDown)
	c.Assert(sumNames(h.read(c, "migrations/ptah.sum")), qt.DeepEquals, []string{"0000000001_plans.down.mongodb.json", "0000000001_plans.up.mongodb.json"})

	pending := h.run(c, h.migrations("status", address, "migrations")...)

	c.Assert(pending.code, qt.Equals, 0)
	c.Assert(pending.stdout, qt.Contains, "Pending Migrations: 1\n")

	gated := h.run(c, h.migrations("up", address, "migrations")...)

	c.Assert(gated.code, qt.Not(qt.Equals), 0)
	c.Assert(gated.stderr, qt.Contains, `the data-safety gate reads SQL migrations and cannot judge a migration of a native format: `+
		`0000000001_plans.up.mongodb.json (format "mongodb.json"); review them and rerun with --allow-destructive`)
	c.Assert(server.documents(c, database, "users"), qt.DeepEquals, seededUsers)

	up := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive")...)

	c.Assert(up.code, qt.Equals, 0)
	c.Assert(server.documents(c, database, "users"), qt.DeepEquals, migratedUsers)
	c.Assert(server.documents(c, database, "plans"), qt.DeepEquals, []string{`{"seats":{"$numberInt":"1"}}`, `{"seats":{"$numberInt":"10"}}`})
	c.Assert(server.revisions(c, database), qt.DeepEquals, []string{"1 APPLIED UP 5/5"})
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))

	applied := h.run(c, h.migrations("status", address, "migrations")...)

	c.Assert(applied.code, qt.Equals, 0)
	c.Assert(applied.stdout, qt.Contains, "Applied Migrations: 1\n")
	c.Assert(applied.stdout, qt.Contains, "Pending Migrations: 0\n")

	down := h.run(c, h.migrations("down", address, "migrations", "--limit", "1", "--confirm")...)

	c.Assert(down.code, qt.Equals, 0)
	c.Assert(server.documents(c, database, "users"), qt.DeepEquals, seededUsers)
	c.Assert(server.documents(c, database, "plans"), qt.HasLen, 0)
	c.Assert(server.revisions(c, database), qt.HasLen, 0)
}

// MongoDB commits each command as it runs, so no run can roll back every
// migration file as one: up refuses --tx-mode all before anything changes,
// and the database keeps its documents and its history.
func TestHostMigrationsTransactionModeAll_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	seedUsers(c, server, database)
	h := newCLI(c)
	h.writeMigration(c, "migrations", "plans", plansUp, plansDown)

	refused := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive", "--tx-mode", "all")...)

	c.Assert(refused.code, qt.Not(qt.Equals), 0)
	c.Assert(refused.stderr, qt.Contains, `tx-mode all is not supported for dialect "mongodb": `+
		`this target commits schema changes as they run, so a failed migration cannot be rolled back as a unit`)
	c.Assert(server.documents(c, database, "users"), qt.DeepEquals, seededUsers)
	c.Assert(server.documents(c, database, "plans"), qt.HasLen, 0)
	c.Assert(server.revisions(c, database), qt.HasLen, 0)
}

// A dry run reports what it would run and changes nothing: up runs no unit
// and records no revision, and down after a real up leaves the migration
// applied.
func TestHostMigrationsDryRun(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	seedUsers(c, server, database)
	h := newCLI(c)
	h.writeMigration(c, "migrations", "plans", plansUp, plansDown)

	t.Run("up", func(t *testing.T) {
		c := testcheck.New(t)

		dry := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive", "--dry-run")...)

		c.Assert(dry.code, qt.Equals, 0)
		c.Assert(server.documents(c, database, "users"), qt.DeepEquals, seededUsers)
		c.Assert(server.documents(c, database, "plans"), qt.HasLen, 0)
		c.Assert(server.revisions(c, database), qt.HasLen, 0)
	})
	t.Run("down", func(t *testing.T) {
		c := testcheck.New(t)
		database, address := server.freshDatabase(c)
		seedUsers(c, server, database)
		c.Assert(h.run(c, h.migrations("up", address, "migrations", "--allow-destructive")...).code, qt.Equals, 0)

		dry := h.run(c, h.migrations("down", address, "migrations", "--limit", "1", "--confirm", "--dry-run")...)

		c.Assert(dry.code, qt.Equals, 0)
		c.Assert(server.documents(c, database, "users"), qt.DeepEquals, migratedUsers)
		c.Assert(server.revisions(c, database), qt.DeepEquals, []string{"1 APPLIED UP 5/5"})
	})
}

// backfillUp is a migration of one converging backfill over items in
// batches of ten.
var backfillUp = migrationFile(
	`{"op": "backfill", "collection": "items", "filter": {"done": {"$exists": false}}, "update": {"$set": {"done": true}}, "batchSize": {"$numberInt": "10"}, "converges": true}`,
)

// backfillDown undoes backfillUp.
var backfillDown = migrationFile(
	`{"op": "update", "collection": "items", "filter": {}, "update": {"$unset": {"done": ""}}, "multi": true, "expectedAtMost": {"$numberLong": "100"}}`,
)

// lockHolder is the lock a migration took, as ptah.locks holds it.
type lockHolder struct {
	ID    string `bson:"_id"`
	Owner string `bson:"owner"`
}

// A backfill whose ptah process is killed part of the way keeps the
// progress it saved, and status reports the migration unresolved. The lock
// the killed process left stays: a new run times out waiting for it. Once
// the operator deletes it by _id and owner, as the provider's usage page
// says, migrations repair resumes the unit, again as that page says, and
// the backfill goes on after the last _id it saved: a document inserted
// behind that _id is not reached, so the backfill does not converge and
// stops UNKNOWN, and the repair after it sweeps from the first _id,
// completes, and records the migration applied.
func TestHostMigrationsBackfillInterrupted(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.insertNumbered(c, database, "items", 5000)
	h := newCLI(c)
	h.writeMigration(c, "migrations", "fill", backfillUp, backfillDown)
	running := h.start(c, h.migrations("up", address, "migrations", "--allow-destructive")...)
	waitFor(c, "the backfill saved three batches", func() bool { return server.savedBatches(c.Context(), database) >= 3 })

	running.kill(c)

	server.settleBatches(c, database)
	record := server.record(c, database)
	resumeAfter, ok := record.Lookup("resumeAfter").Int32OK()
	c.Assert(ok, qt.IsTrue)
	c.Assert(resumeAfter >= 20 && resumeAfter < 4999, qt.IsTrue, qt.Commentf("resumeAfter %d", resumeAfter))
	status := h.run(c, h.migrations("status", address, "migrations")...)
	c.Assert(status.code, qt.Equals, 0)
	c.Assert(status.stdout, qt.Contains, "Dirty migration state detected")
	c.Assert(status.stdout, qt.Contains, "Dirty Migration: version=1 state=pending direction=up applied=0/1")
	var lock lockHolder
	c.Assert(server.client.Database(database).Collection(model.LockCollection).FindOne(c.Context(), bson.D{}).Decode(&lock), qt.IsNil)
	busy := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive", "--migration-lock-timeout", "2s")...)
	c.Assert(busy.code, qt.Not(qt.Equals), 0)
	c.Assert(busy.stderr, qt.Contains, `timed out acquiring migration lock "ptah_migrate"`)
	server.must(c, database, bson.D{{Key: "delete", Value: model.LockCollection}, {Key: "deletes", Value: bson.A{
		bson.D{{Key: "q", Value: bson.D{{Key: "_id", Value: lock.ID}, {Key: "owner", Value: lock.Owner}}}, {Key: "limit", Value: 1}},
	}}})
	server.must(c, database, bson.D{{Key: "insert", Value: "items"}, {Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: int32(-1)}}}}})

	resumed := h.run(c, h.migrations("repair", address, "migrations", "--version", "1", "--resume-from", "1")...)

	c.Assert(resumed.code, qt.Not(qt.Equals), 0)
	c.Assert(resumed.stderr, qt.Contains, "the backfill went through every batch and its filter still matches a document, so it did not converge")
	c.Assert(server.count(c, database, "items", bson.D{{Key: "done", Value: true}}), qt.Equals, int64(5000))
	c.Assert(server.count(c, database, "items", bson.D{{Key: "_id", Value: int32(-1)}, {Key: "done", Value: true}}), qt.Equals, int64(0))

	completed := h.run(c, h.migrations("repair", address, "migrations", "--version", "1", "--resume-from", "1")...)

	c.Assert(completed.code, qt.Equals, 0)
	c.Assert(server.count(c, database, "items", bson.D{{Key: "done", Value: true}}), qt.Equals, int64(5001))
	c.Assert(server.revisions(c, database), qt.DeepEquals, []string{"1 APPLIED UP 1/1"})
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{}), qt.Equals, int64(0))
}

// Two migrations up runs on one database contend for the lock Ptah takes in
// ptah.locks: the second waits while the first holds it and then finds
// nothing pending, so the migration runs once. A counter the migration
// increments ends at one. The backfill runs longer than the ten seconds
// Ptah waits for a check of the lock it holds, so the run also proves the
// provider answers a check while a unit runs.
func TestHostMigrationsLockContention(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.insertNumbered(c, database, "items", 1500)
	server.must(c, database, bson.D{{Key: "insert", Value: "runs"}, {Key: "documents", Value: bson.A{bson.D{{Key: "_id", Value: "count"}, {Key: "n", Value: int32(0)}}}}})
	h := newCLI(c)
	h.writeMigration(c, "migrations", "fill", migrationFile(
		`{"op": "update", "collection": "runs", "filter": {"_id": "count"}, "update": {"$inc": {"n": {"$numberInt": "1"}}}, "multi": false}`,
		`{"op": "backfill", "collection": "items", "filter": {"done": {"$exists": false}}, "update": {"$set": {"done": true}}, "batchSize": {"$numberInt": "10"}, "converges": true}`,
	), backfillDown)
	first := h.start(c, h.migrations("up", address, "migrations", "--allow-destructive")...)
	waitFor(c, "the first run started its backfill", func() bool { return server.savedBatches(c.Context(), database) >= 1 })

	second := h.start(c, h.migrations("up", address, "migrations", "--allow-destructive")...)
	results := []ran{first.wait(c), second.wait(c)}

	c.Assert([]int{results[0].code, results[1].code}, qt.DeepEquals, []int{0, 0})
	applying := []bool{strings.Contains(results[0].output(), `msg="Applying migration"`), strings.Contains(results[1].output(), `msg="Applying migration"`)}
	c.Assert(applying, qt.DeepEquals, []bool{true, false})
	c.Assert(server.documents(c, database, "runs"), qt.DeepEquals, []string{`{"n":{"$numberInt":"1"}}`})
	c.Assert(server.count(c, database, "items", bson.D{{Key: "done", Value: true}}), qt.Equals, int64(1500))
	c.Assert(server.revisions(c, database), qt.DeepEquals, []string{"1 APPLIED UP 2/2"})
}

// A unit whose outcome is unknown stops the migration with the provider's
// reason. Status reports the migration unresolved with that reason and
// names the repair command for its version, a rerun is refused, and the
// unit's record stays for the operator. Which repair flags the hint names
// is the host's decision, so the test reads the command up to the version.
// An update of many documents that a validator stops is such a unit: the
// server does not say how many it changed.
func TestHostMigrationsUnknownOutcome(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, bson.D{{Key: "create", Value: "items"}, {Key: "validator", Value: bson.D{{Key: "$jsonSchema", Value: bson.D{
		{Key: "properties", Value: bson.D{{Key: "x", Value: bson.D{{Key: "bsonType", Value: "string"}}}}},
	}}}}})
	docs := bson.A{}
	for i := range 100 {
		docs = append(docs, bson.D{{Key: "_id", Value: int32(i)}, {Key: "x", Value: "s"}}) // #nosec G115 -- a hundred documents
	}
	server.must(c, database, bson.D{{Key: "insert", Value: "items"}, {Key: "documents", Value: docs}})
	h := newCLI(c)
	h.writeMigration(c, "migrations", "retype", migrationFile(
		`{"op": "update", "collection": "items", "filter": {}, "update": {"$set": {"x": {"$numberInt": "5"}}}, "multi": true, "expectedAtMost": {"$numberLong": "100"}}`,
	), migrationFile(`{"op": "assert", "collection": "items", "filter": {}, "expect": "exists"}`))

	up := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive")...)

	c.Assert(up.code, qt.Not(qt.Equals), 0)
	c.Assert(up.stderr, qt.Contains, "UNKNOWN (0 units confirmed applied): the write has no confirmed outcome: "+
		"the server stopped a write of several documents part of the way: a document failed the collection's validation; "+
		"its record stays in ptah.checkpoints, and a rerun is refused until an operator checks what it changed and deletes the record")

	status := h.run(c, h.migrations("status", address, "migrations")...)

	c.Assert(status.code, qt.Equals, 0)
	c.Assert(status.stdout, qt.Contains, "Dirty migration state detected")
	c.Assert(status.stdout, qt.Contains, "Dirty Migration: version=1 state=pending direction=up applied=0/1")
	c.Assert(status.stdout, qt.Contains, "its record stays in ptah.checkpoints, and a rerun is refused until an operator checks what it changed and deletes the record")
	c.Assert(status.stdout, qt.Contains, "'ptah migrations repair --version 1 ")

	rerun := h.run(c, h.migrations("up", address, "migrations", "--allow-destructive")...)

	c.Assert(rerun.code, qt.Not(qt.Equals), 0)
	c.Assert(rerun.stderr, qt.Contains, "migration 1 is dirty")
	c.Assert(server.count(c, database, model.CheckpointCollection, bson.D{{Key: "op", Value: "update"}, {Key: "collection", Value: "items"}}), qt.Equals, int64(1))
	c.Assert(server.revisions(c, database), qt.DeepEquals, []string{"1 PENDING UP 0/1"})
}

// The lint of migrations reads SQL. A directory of mongodb.json files is
// refused by name, with or without a dev database, and never read as empty.
// The test reads the host's reason and the names it lists, not the clause
// between them, which the host words.
func TestHostMigrationsLintRefused(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	h := newCLI(c)
	h.writeMigration(c, "migrations", "plans", plansUp, plansDown)
	const (
		reason = "lint reads SQL migrations"
		names  = ": 0000000001_plans.down.mongodb.json, 0000000001_plans.up.mongodb.json"
	)
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "offline", args: nil},
		{name: "with a dev database", args: []string{"--dev-url", address}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			lint := h.run(c, append(append([]string{"migrations", "lint", "--dir", h.path("migrations")}, test.args...), h.provider()...)...)

			c.Assert(lint.code, qt.Not(qt.Equals), 0)
			c.Assert(lint.stderr, qt.Contains, reason)
			c.Assert(lint.stderr, qt.Contains, names)
		})
	}
	c.Assert(server.collections(c, database), qt.HasLen, 0)
}
