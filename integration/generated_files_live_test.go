//go:build integration

package integration_test

import (
	"fmt"
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// generated is what Ptah's migrations generate writes for a declaration
// against the host's database: the up file holds the plan of the
// comparison, and the down file the plan of the reverse changes the
// provider returns, made against the state the forward changes leave and
// back to the state the comparison found, which start declares.
func (h host) generated(c *qt.C, start, target []declaration) (up, down string) {
	c.Helper()
	current := h.inspected(c)
	compared := h.compare(c, h.declared(c, target), current)
	c.Assert(compared.GetUndecided(), qt.HasLen, 0, qt.Commentf("%v", compared.GetUndecided()))
	forward := make([]*protocol.PlanningChange, 0, len(compared.GetChanges()))
	for _, change := range compared.GetChanges() {
		forward = append(forward, &protocol.PlanningChange{Subject: change.GetSubject(), Value: change.GetValue()})
	}
	up = h.encoded(c, protocol.EncodeMigrationRequest_UP, h.planned(c, h.declared(c, target), current, forward))

	reversal := &protocol.ReverseChangesRequest{Engine: model.Engine, ReversalId: backend.ReversalID, Identifiers: identifiers(),
		TargetFeatures: []string{provider.ReverseChangesFeature}, Changes: forward}
	reversed, err := h.client.ReverseChanges(c.Context(), reversal)
	c.Assert(err, qt.IsNil)
	left := &protocol.ComparisonState{Representation: protocol.ValueInput_OBSERVED, Coverage: current.GetCoverage()}
	for _, record := range current.GetRecords() {
		if !slices.ContainsFunc(forward, func(change *protocol.PlanningChange) bool {
			return provider.CompareIdentities(change.GetSubject(), record.GetSubject()) == 0
		}) {
			left.Records = append(left.Records, record)
		}
	}
	var backward []*protocol.PlanningChange
	for _, change := range reversed.GetChanges() {
		for _, state := range change.GetForwardState() {
			if state.GetValue() != nil {
				left.Records = append(left.Records, &protocol.ComparisonRecord{Kind: state.GetKind(), Subject: change.GetSubject(), Value: state.GetValue()})
			}
		}
		if change.GetValue() != nil {
			backward = append(backward, &protocol.PlanningChange{Subject: change.GetSubject(), Value: change.GetValue()})
		}
	}
	slices.SortFunc(left.Records, func(a, b *protocol.ComparisonRecord) int {
		return provider.CompareIdentities(a.GetSubject(), b.GetSubject())
	})
	down = h.encoded(c, protocol.EncodeMigrationRequest_DOWN, h.planned(c, h.declared(c, start), left, backward))
	return up, down
}

// planned plans changes between desired and current, both as captured
// objects, and requires the plan to hold no refusal.
func (h host) planned(c *qt.C, desired, current *protocol.ComparisonState, changes []*protocol.PlanningChange) *protocol.PlannedFeatures {
	c.Helper()
	request := &protocol.PlanFeaturesRequest{
		Engine: model.Engine, PlanningId: backend.PlanningID, TargetFeatures: []string{provider.PlanningObjectContextFeature}, Identifiers: identifiers(),
		DatabasePath: h.database, DesiredObjects: desired, CurrentObjects: current, ContextKinds: model.ObjectKinds, Changes: changes,
	}
	for _, change := range changes {
		request.ChangedSubjects = append(request.ChangedSubjects, change.GetSubject())
	}
	slices.SortFunc(request.ChangedSubjects, provider.CompareIdentities)
	result, err := h.client.PlanFeatures(c.Context(), request)
	c.Assert(err, qt.IsNil)
	c.Assert(result.GetDiagnostics(), qt.HasLen, 0, qt.Commentf("%v", result.GetDiagnostics()))
	return result
}

// encoded renders a plan in the FILE form, as Ptah does for a migration
// file, and writes it as the body of a file.
func (h host) encoded(c *qt.C, direction protocol.EncodeMigrationRequest_Direction, planned *protocol.PlannedFeatures) string {
	c.Helper()
	encoded, err := h.client.EncodeMigration(c.Context(), &protocol.EncodeMigrationRequest{Engine: model.Engine, Format: migration.Extension,
		Direction: direction, Description: "generated", Units: h.renderIn(c, protocol.RenderRequest_FILE, planned)})
	c.Assert(err, qt.IsNil)
	c.Assert(encoded.GetRefusal(), qt.IsNil)
	return encoded.GetBody()
}

// create creates declarations on the host's database with the server's own
// commands.
func (h host) create(c *qt.C, declarations []declaration) {
	c.Helper()
	for _, d := range declarations {
		h.server.must(c, h.database, d.command(c))
	}
}

// executed splits a file and runs its units on the host's session in one
// batch.
func (h host) executed(c *qt.C, body string) string {
	c.Helper()
	execution, err := h.execute(c.Context(), splitUnits(c, h.client, body))
	return outcome(c, execution, err)
}

// generatedStart is the database a migration is generated against, and
// generatedTarget the declaration it is generated for: a collection, an
// index and a view each created, dropped and changed, and on 9.0 the
// constraint level reached in three steps. What the target drops it
// declares absent.
var (
	generatedStart = []declaration{
		{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"moderate"}`},
		{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`},
		{kind: model.KindIndex, collection: "users", name: "name_1", doc: `{"key":{"name":{"$numberInt":"1"}}}`},
		{kind: model.KindIndex, collection: "users", name: "temp_1", doc: `{"key":{"temp":{"$numberInt":"1"}}}`},
		{kind: model.KindCollection, name: "logs", doc: `{"capped":true,"size":{"$numberLong":"65536"}}`},
		{kind: model.KindIndex, collection: "logs", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}}}`},
		{kind: model.KindView, name: "adults", doc: `{"viewOn":"users","pipeline":[{"$match":{"age":{"$gte":{"$numberInt":"18"}}}}]}`},
		{kind: model.KindView, name: "old", doc: `{"viewOn":"users","pipeline":[]}`},
	}
	generatedKept = []declaration{
		{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}},"hidden":true}`},
		{kind: model.KindIndex, collection: "users", name: "name_1", doc: `{"key":{"name":{"$numberInt":"-1"}}}`},
		{kind: model.KindCollection, name: "orders", doc: `{"validator":{"$jsonSchema":{"required":["at"]}}}`},
		{kind: model.KindIndex, collection: "orders", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"3600"}}`},
		{kind: model.KindView, name: "adults", doc: `{"viewOn":"users","pipeline":[{"$match":{"age":{"$gte":{"$numberInt":"21"}}}}]}`},
		{kind: model.KindView, name: "recent", doc: `{"viewOn":"orders","pipeline":[{"$sort":{"at":{"$numberInt":"-1"}}}]}`},
		gone(declaration{kind: model.KindIndex, collection: "users", name: "temp_1"}),
		gone(declaration{kind: model.KindCollection, name: "logs"}),
		gone(declaration{kind: model.KindView, name: "old"}),
	}
	generatedTarget = map[string][]declaration{
		"8.0": append([]declaration{{kind: model.KindCollection, name: "users",
			doc: `{"validator":{"$jsonSchema":{"required":["email","name"]}},"validationLevel":"strict"}`}}, generatedKept...),
		"9.0": append([]declaration{{kind: model.KindCollection, name: "users",
			doc: `{"validator":{"$jsonSchema":{"required":["email","name"]}},"validationLevel":"constraint"}`}}, generatedKept...),
	}
	// generatedUnits is how many units the up and down files hold: the
	// constraint level takes two more on 9.0, and leaving it for another
	// validator one more, since the level goes before the validator.
	generatedUnits = map[string][2]int{"8.0": {11, 11}, "9.0": {13, 12}}
)

// A file generated against one database applies to another at the same
// version: the generated units expect each object by name and definition,
// not by the UUID the plan read, so the up file and then the down file run
// on a fresh database whose collections have UUIDs of their own, and leave
// the declaration and then the starting point.
func TestGeneratedFilesOnAnotherDatabaseLive(t *testing.T) {
	c := testcheck.New(t)
	a := newHost(c)
	a.create(c, generatedStart)
	target := generatedTarget[a.server.line]
	up, down := a.generated(c, generatedStart, target)
	b := newHost(c)
	b.create(c, generatedStart)

	upOutcome := b.executed(c, up)

	c.Assert(upOutcome, qt.Equals, fmt.Sprintf("APPLIED %d", generatedUnits[b.server.line][0]))
	b.converged(c, target)
	c.Assert(b.server.collectionUUID(c, b.database, "users"), qt.Not(qt.DeepEquals), a.server.collectionUUID(c, a.database, "users"))

	downOutcome := b.executed(c, down)

	c.Assert(downOutcome, qt.Equals, fmt.Sprintf("APPLIED %d", generatedUnits[b.server.line][1]))
	b.converged(c, generatedStart)
}

// A generated file run on a database whose objects differ from what the
// file was generated against changes nothing: the first unit finds the
// object it expects missing or with another definition, and says which
// fields differ.
func TestGeneratedFileOnDriftedDatabaseLive(t *testing.T) {
	const elsewhere = "; the database is not in the state the plan or the migration was made for"
	users := declaration{kind: model.KindCollection, name: "users", doc: `{}`}
	for _, test := range []struct {
		name                   string
		start, target, drifted []declaration
		want                   string
	}{
		{
			name:    "a validator changed since the file was generated",
			start:   []declaration{{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}}}`}},
			target:  []declaration{{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email","name"]}}}`}},
			drifted: []declaration{{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["name"]}}}`}},
			want:    `NOT_APPLIED 0: modifyCollection of collection "users": the collection differs from what the operation expects in validator` + elsewhere,
		},
		{
			name:    "a collection the file drops, given a validator since",
			start:   []declaration{users, {kind: model.KindCollection, name: "logs", doc: `{}`}},
			target:  []declaration{users, gone(declaration{kind: model.KindCollection, name: "logs"})},
			drifted: []declaration{users, {kind: model.KindCollection, name: "logs", doc: `{"validator":{"at":{"$exists":true}}}`}},
			want:    `NOT_APPLIED 0: dropCollection of collection "logs": the collection differs from what the operation expects in validator` + elsewhere,
		},
		{
			name:    "an index made unique since",
			start:   []declaration{users, {kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`}},
			target:  []declaration{users, {kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}},"hidden":true}`}},
			drifted: []declaration{users, {kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}},"unique":true}`}},
			want:    `NOT_APPLIED 0: modifyIndex of index "email_1" on collection "users": the index differs from what the operation expects in unique` + elsewhere,
		},
		{
			name:    "an index the file drops, given a TTL since",
			start:   []declaration{users, {kind: model.KindIndex, collection: "users", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}}}`}},
			target:  []declaration{users, gone(declaration{kind: model.KindIndex, collection: "users", name: "at_1"})},
			drifted: []declaration{users, {kind: model.KindIndex, collection: "users", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"60"}}`}},
			want:    `NOT_APPLIED 0: dropIndex of index "at_1" on collection "users": the index differs from what the operation expects in expireAfterSeconds` + elsewhere,
		},
		{
			name:    "a view's pipeline changed since",
			start:   []declaration{users, {kind: model.KindView, name: "adults", doc: `{"viewOn":"users","pipeline":[{"$match":{"adult":true}}]}`}},
			target:  []declaration{users, {kind: model.KindView, name: "adults", doc: `{"viewOn":"users","pipeline":[]}`}},
			drifted: []declaration{users, {kind: model.KindView, name: "adults", doc: `{"viewOn":"users","pipeline":[{"$match":{"adult":false}}]}`}},
			want:    `NOT_APPLIED 0: modifyView of view "adults": the view differs from what the operation expects in pipeline` + elsewhere,
		},
		{
			name:    "a collection the file renames, given a validator since",
			start:   []declaration{people},
			target:  []declaration{renamedUsers},
			drifted: []declaration{{kind: model.KindCollection, name: "people", doc: `{}`}},
			want:    `NOT_APPLIED 0: renameCollection of collection "people" to "users": the collection differs from what the operation expects in validator` + elsewhere,
		},
		{
			name:    "a collection the file renames to, created since",
			start:   []declaration{people},
			target:  []declaration{renamedUsers},
			drifted: []declaration{people, settledUsers},
			want:    `NOT_APPLIED 0: renameCollection of collection "people" to "users": a collection or view holds the new name` + elsewhere,
		},
		{
			name:    "a collection the file changes, gone",
			start:   []declaration{{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}}}`}},
			target:  []declaration{{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email","name"]}}}`}},
			drifted: []declaration{{kind: model.KindCollection, name: "other", doc: `{}`}},
			want:    `NOT_APPLIED 0: modifyCollection of collection "users": the collection is not there` + elsewhere,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			a := newHost(c)
			a.create(c, test.start)
			up, _ := a.generated(c, test.start, test.target)
			b := newHost(c)
			b.create(c, test.drifted)

			result := b.executed(c, up)

			c.Assert(result, qt.Equals, test.want)
			b.converged(c, test.drifted)
		})
	}
}
