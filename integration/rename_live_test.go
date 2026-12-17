//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// people is a collection with an index, and users the same collection
// declared under a new name, renamed from people.
var (
	people       = declaration{kind: model.KindCollection, name: "people", doc: `{"validator":{"$jsonSchema":{"required":["email"]}}}`}
	peopleEmail  = declaration{kind: model.KindIndex, collection: "people", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`}
	renamedUsers = declaration{kind: model.KindCollection, name: "users", renamedFrom: "people", doc: `{"validator":{"$jsonSchema":{"required":["email"]}}}`}
	usersEmail   = declaration{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`}
	// settledUsers is renamedUsers once the user removes renamed_from.
	settledUsers = declaration{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}}}`}
	// changedUsers is renamed and given another validator.
	changedUsers = declaration{kind: model.KindCollection, name: "users", renamedFrom: "people", doc: `{"validator":{"$jsonSchema":{"required":["email","name"]}}}`}
	usersName    = declaration{kind: model.KindIndex, collection: "users", name: "name_1", doc: `{"key":{"name":{"$numberInt":"1"}}}`}
)

// A collection declared with renamed_from is renamed in place: the
// documents, the indexes and the UUID stay, and changes to the renamed
// collection follow the rename. A second plan is empty while renamed_from
// stays, since the source is gone, and once it is removed.
func TestRenameLive_HappyPath(t *testing.T) {
	for _, tc := range []struct {
		name            string
		declared, after []declaration
		steps           []string
	}{
		{
			name:     "rename",
			declared: []declaration{renamedUsers, usersEmail},
			after:    []declaration{settledUsers, usersEmail},
			steps:    []string{"0.0 renameCollection BEHAVIORAL"},
		},
		{
			name:     "rename and change",
			declared: []declaration{changedUsers, usersEmail, usersName},
			after:    []declaration{{kind: model.KindCollection, name: "users", doc: changedUsers.doc}, usersEmail, usersName},
			steps:    []string{"0.0 renameCollection BEHAVIORAL", "0.1 modifyCollection BEHAVIORAL", "1.0 createIndex ADDITIVE"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			h.create(c, []declaration{people, peopleEmail})
			h.server.insert(c, h.database, "people", `[{"email":"a","name":"A"},{"email":"b","name":"B"}]`)
			uuid := h.server.collectionUUID(c, h.database, "people")

			steps := h.apply(c, tc.declared)

			c.Assert(steps, qt.DeepEquals, tc.steps)
			c.Assert(h.server.collections(c, h.database), qt.DeepEquals, []string{"users"})
			c.Assert(h.server.collectionUUID(c, h.database, "users"), qt.DeepEquals, uuid)
			c.Assert(h.server.count(c, h.database, "users", bson.D{}), qt.Equals, int64(2))
			h.converged(c, tc.declared)
			h.converged(c, tc.after)
		})
	}
}

// A rename the server could not make, or that would take another object, is
// undecided with its reason, and nothing changes.
func TestRenameLive_FailurePath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		held    []declaration
		changes []string
	}{
		{
			name:    "the target exists",
			held:    []declaration{people, settledUsers},
			changes: []string{`undecided collection users: the server holds both "users" and "people", which it is renamed from; drop or rename one of them first`},
		},
		{
			name:    "the source is a view",
			held:    []declaration{{kind: model.KindCollection, name: "base", doc: `{}`}, {kind: model.KindView, name: "people", doc: `{"viewOn":"base","pipeline":[]}`}},
			changes: []string{`undecided collection users: it is renamed from "people", which the server holds as a view; a view is not renamed`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			h := newHost(c)
			h.create(c, tc.held)

			changes := compareModels(c, h.client, h.database, h.declared(c, []declaration{renamedUsers}), h.inspected(c))

			c.Assert(changes, qt.DeepEquals, tc.changes)
			h.converged(c, tc.held)
		})
	}
}

// A generated file renames by name and definition, not by the UUID the
// plan read, so it renames on another database; its down file renames back.
func TestRenameLive_GeneratedFiles(t *testing.T) {
	c := testcheck.New(t)
	start := []declaration{people, peopleEmail}
	target := []declaration{renamedUsers, usersEmail}
	a := newHost(c)
	a.create(c, start)
	up, down := a.generated(c, start, target)
	b := newHost(c)
	b.create(c, start)

	upOutcome := b.executed(c, up)

	c.Assert(upOutcome, qt.Equals, "APPLIED 1")
	b.converged(c, target)

	downOutcome := b.executed(c, down)

	c.Assert(downOutcome, qt.Equals, "APPLIED 1")
	b.converged(c, start)
}
