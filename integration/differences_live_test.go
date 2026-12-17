//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// undeclared are objects the server holds that no declaration names: a
// collection, an index on a declared collection and a view.
var undeclared = []declaration{
	{kind: model.KindCollection, name: "kept", doc: `{}`},
	{kind: model.KindIndex, collection: "users", name: "kept_1", doc: `{"key":{"kept":{"$numberInt":"1"}}}`},
	{kind: model.KindView, name: "kept_view", doc: `{"viewOn":"users","pipeline":[]}`},
}

// held is what the server holds before the comparison.
var held = append([]declaration{
	{kind: model.KindCollection, name: "users", doc: `{"validator":{"email":{"$exists":true}}}`},
	{kind: model.KindCollection, name: "stale", doc: `{}`},
	{kind: model.KindCollection, name: "fixed", doc: `{"capped":true,"size":{"$numberInt":"65536"}}`},
	{kind: model.KindCollection, name: "system.js", doc: `{}`},
	{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}}}`},
	{kind: model.KindIndex, collection: "users", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"60"}}`},
	{kind: model.KindIndex, collection: "users", name: "seen_1", doc: `{"key":{"seen":{"$numberInt":"1"}}}`},
	{kind: model.KindIndex, collection: "users", name: "old_1", doc: `{"key":{"old":{"$numberInt":"1"}}}`},
	{kind: model.KindView, name: "active", doc: `{"viewOn":"users","pipeline":[{"$match":{"active":true}}]}`},
}, undeclared...)

// declared is what the user declares. It declares stale and old_1 absent,
// and leaves the undeclared objects out.
var declared = []declaration{
	{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"moderate","validationAction":"warn"}`},
	{kind: model.KindCollection, name: "fixed", doc: `{"capped":true,"size":{"$numberInt":"131072"}}`},
	{kind: model.KindCollection, name: "missing", doc: `{}`},
	{kind: model.KindIndex, collection: "users", name: "email_1", doc: `{"key":{"email":{"$numberInt":"1"}},"unique":true}`},
	{kind: model.KindIndex, collection: "users", name: "at_1", doc: `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"120"}}`},
	{kind: model.KindIndex, collection: "users", name: "seen_1", doc: `{"key":{"seen":{"$numberInt":"1"}},"hidden":true}`},
	{kind: model.KindIndex, collection: "missing", name: "k_1", doc: `{"key":{"k":{"$numberInt":"1"}}}`},
	{kind: model.KindView, name: "active", doc: `{"viewOn":"users","pipeline":[{"$match":{"active":false}}]}`},
	gone(declaration{kind: model.KindCollection, name: "stale"}),
	gone(declaration{kind: model.KindIndex, collection: "users", name: "old_1"}),
}

// Each difference between the server and the declaration is a change of
// the kind MongoDB can make, or undecided with its reason. Objects MongoDB
// owns are never planned, and the _id index goes with its collection. What
// the declaration leaves out is neither changed nor dropped; what it
// declares absent is dropped.
func TestDifferencesLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	for _, d := range held {
		server.must(c, database, d.command(c))
	}
	client := startProvider(c)
	session := openSession(c, client, address)

	current, _ := currentState(c, client, session)
	changes := compareModels(c, client, database, desiredState(c, client, database, declared), current)

	c.Assert(changes, qt.DeepEquals, []string{
		"modify collection fixed [size]",
		"create collection missing",
		"drop collection stale",
		"modify collection users [validationAction validationLevel validator]",
		"modify view active [pipeline]",
		"create index missing/k_1",
		"modify index users/at_1 [expireAfterSeconds]",
		"modify index users/email_1 [unique]",
		"drop index users/old_1",
		"modify index users/seen_1 [hidden]",
	})
}
