package apply_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// server is a scripted session: what it says it is, what it holds, and the
// answer to each command in turn. It records every command it is sent.
type server struct {
	identity    connect.Identity
	identifyErr error
	fcv         string
	namespaces  map[string]connect.Namespace
	readErr     error
	indexes     map[string]bson.Raw
	answers     []answer
	sent        []string
}

// answer is the reply to one command, or its error.
type answer struct {
	reply bson.Raw
	err   error
}

func (s *server) Identify(context.Context) (connect.Identity, error) {
	return s.identity, s.identifyErr
}

func (s *server) CompatibilityVersion(context.Context) (string, error) { return s.fcv, nil }

func (s *server) Namespace(_ context.Context, name string) (connect.Namespace, bool, error) {
	namespace, found := s.namespaces[name]
	return namespace, found, s.readErr
}

func (s *server) Index(_ context.Context, collection, name string) (bson.Raw, bool, error) {
	spec, found := s.indexes[collection+"."+name]
	return spec, found, s.readErr
}

func (s *server) Dispatch(_ context.Context, command bson.D) (bson.Raw, error) {
	raw, err := bson.MarshalExtJSON(command, false, false)
	if err != nil {
		return nil, err
	}
	s.sent = append(s.sent, string(raw))
	a := answer{reply: doc(`{"ok": 1}`)}
	if len(s.answers) != 0 {
		a, s.answers = s.answers[0], s.answers[1:]
	}
	return a.reply, a.err
}

func (s *server) DispatchAdmin(ctx context.Context, command bson.D) (bson.Raw, error) {
	return s.Dispatch(ctx, append(bson.D{{Key: "$db", Value: "admin"}}, command...))
}

func (s *server) DatabaseName() string { return "app" }

func doc(text string) bson.Raw {
	var raw bson.Raw
	if err := bson.UnmarshalExtJSON([]byte(text), false, &raw); err != nil {
		panic(err)
	}
	return raw
}

var (
	uuid       = []byte("0123456789abcdef")
	other      = []byte("fedcba9876543210")
	mongo90    = connect.Identity{Version: "9.0.9"}
	emailSpec  = doc(`{"key": {"email": 1}, "name": "email_1"}`)
	held       = map[string]connect.Namespace{"users": {Type: "collection", UUID: uuid, Options: doc(`{"validator": {"a": {"$exists": true}}}`)}}
	usersHeld  = doc(`{"validator": {"a": {"$exists": true}}}`)
	prepared   = doc(`{"key": {"email": 1}, "name": "email_1", "prepareUnique": true}`)
	adultsView = doc(`{"viewOn": "users", "pipeline": [{"$match": {"adult": true}}]}`)
)

func createUsers() model.Operation {
	return model.Operation{Op: model.OpCreateCollection, Collection: "users", Body: doc(`{"validator": {"a": {"$exists": true}}}`)}
}

func createEmail(expect model.Expectation) model.Operation {
	return model.Operation{Op: model.OpCreateIndex, Collection: "users", Index: "email_1", Body: doc(`{"key": {"email": 1}, "name": "email_1"}`), Expect: expect}
}

func renameUsers(expect model.Expectation) model.Operation {
	return model.Operation{Op: model.OpRenameCollection, Collection: "users", To: "people", Expect: expect}
}

func modifyUsers(body string, expect model.Expectation) model.Operation {
	return model.Operation{Op: model.OpModifyCollection, Collection: "users", Body: doc(body), Expect: expect}
}

// execute runs operations on s, and returns the outcome and what the SDK's
// client makes of it: nil for APPLIED, and otherwise an execution error that
// carries the reason only when the diagnostic is well formed.
func execute(ctx context.Context, c *qt.C, s *server, operations ...model.Operation) (*protocol.Execution, error) {
	c.Helper()
	for _, operation := range operations {
		c.Assert(operation.Validate(), qt.IsNil)
	}
	batch := apply.Batch{}
	for _, operation := range operations {
		batch.Units = append(batch.Units, apply.Unit{Operation: operation})
	}
	result := apply.Execute(ctx, s, batch)
	return result, provider.CheckExecution(len(operations), result)
}

// Every operation runs once, in order, as its one typed command; a
// collection UUID travels in the command.
func TestExecute_HappyPath(t *testing.T) {
	tests := []struct {
		name       string
		server     server
		operations []model.Operation
		sent       []string
	}{
		{
			name:   "a collection and its index, whose UUID is read once the collection exists",
			server: server{identity: connect.Identity{Version: "8.0.40"}, namespaces: map[string]connect.Namespace{"users": {Type: "collection", UUID: uuid}}},
			operations: []model.Operation{
				createUsers(),
				createEmail(model.Expectation{}),
			},
			sent: []string{
				`{"create":"users","validator":{"a":{"$exists":true}}}`,
				`{"createIndexes":"users","indexes":[{"key":{"email":1},"name":"email_1"}],"collectionUUID":{"$binary":{"base64":"MDEyMzQ1Njc4OWFiY2RlZg==","subType":"04"}}}`,
			},
		},
		{
			name:       "an index of a time-series collection the plan created on 8.0, which reports no UUID",
			server:     server{identity: connect.Identity{Version: "8.0.40"}, namespaces: map[string]connect.Namespace{"users": {Type: "timeseries"}}},
			operations: []model.Operation{createEmail(model.Expectation{})},
			sent:       []string{`{"createIndexes":"users","indexes":[{"key":{"email":1},"name":"email_1"}]}`},
		},
		{
			name:       "the constraint level on 9.0 with its feature compatibility version",
			server:     server{identity: mongo90, fcv: "9.0", namespaces: held},
			operations: []model.Operation{modifyUsers(`{"validationLevel": "constraint"}`, model.Expectation{UUID: uuid, Server: model.ServerLine})},
			sent: []string{
				`{"collMod":"users","validationLevel":"constraint","collectionUUID":{"$binary":{"base64":"MDEyMzQ1Njc4OWFiY2RlZg==","subType":"04"}}}`,
			},
		},
		{
			name: "an index changed and dropped once its specification is checked",
			server: server{identity: mongo90, namespaces: held,
				indexes: map[string]bson.Raw{"users.email_1": doc(`{"v": 2, "key": {"email": 1.0}, "name": "email_1"}`)}},
			operations: []model.Operation{
				{Op: model.OpModifyIndex, Collection: "users", Index: "email_1", Body: doc(`{"hidden": true}`), Expect: model.Expectation{UUID: uuid, Index: emailSpec}},
				{Op: model.OpDropIndex, Collection: "users", Index: "email_1", Expect: model.Expectation{UUID: uuid, Index: emailSpec}},
			},
			sent: []string{
				`{"collMod":"users","index":{"name":"email_1","hidden":true},"collectionUUID":{"$binary":{"base64":"MDEyMzQ1Njc4OWFiY2RlZg==","subType":"04"}}}`,
				`{"dropIndexes":"users","index":"email_1","collectionUUID":{"$binary":{"base64":"MDEyMzQ1Njc4OWFiY2RlZg==","subType":"04"}}}`,
			},
		},
		{
			name:   "a view changed and dropped once its definition is checked",
			server: server{identity: mongo90, namespaces: map[string]connect.Namespace{"adults": {Type: "view", Options: adultsView}}},
			operations: []model.Operation{
				{Op: model.OpModifyView, Collection: "adults", Body: doc(`{"viewOn": "users", "pipeline": []}`), Expect: model.Expectation{View: adultsView}},
				{Op: model.OpDropView, Collection: "adults", Expect: model.Expectation{View: adultsView}},
			},
			sent: []string{`{"collMod":"adults","viewOn":"users","pipeline":[]}`, `{"drop":"adults"}`},
		},
		{
			name:   "a collection changed and dropped by a migration file, bound to the UUID read before each command",
			server: server{identity: mongo90, namespaces: held},
			operations: []model.Operation{
				modifyUsers(`{"validationAction": "warn"}`, model.Expectation{Options: usersHeld}),
				{Op: model.OpDropCollection, Collection: "users", Expect: model.Expectation{Options: usersHeld}},
			},
			sent: []string{
				`{"collMod":"users","validationAction":"warn","collectionUUID":{"$binary":{"base64":"MDEyMzQ1Njc4OWFiY2RlZg==","subType":"04"}}}`,
				`{"drop":"users","collectionUUID":{"$binary":{"base64":"MDEyMzQ1Njc4OWFiY2RlZg==","subType":"04"}}}`,
			},
		},
		{
			name:       "a collection renamed in the session's database, never over a collection of the new name",
			server:     server{identity: mongo90, namespaces: held},
			operations: []model.Operation{renameUsers(model.Expectation{UUID: uuid, Options: usersHeld})},
			sent: []string{`{"$db":"admin","renameCollection":"app.users","to":"app.people","dropTarget":false,` +
				`"collectionUUID":{"$binary":{"base64":"MDEyMzQ1Njc4OWFiY2RlZg==","subType":"04"}}}`},
		},
		{
			name:       "a collection renamed by a migration file, bound to the UUID read before the command",
			server:     server{identity: mongo90, namespaces: map[string]connect.Namespace{"users": {Type: "collection", UUID: other, Options: usersHeld}}},
			operations: []model.Operation{renameUsers(model.Expectation{Options: usersHeld})},
			sent: []string{`{"$db":"admin","renameCollection":"app.users","to":"app.people","dropTarget":false,` +
				`"collectionUUID":{"$binary":{"base64":"ZmVkY2JhOTg3NjU0MzIxMA==","subType":"04"}}}`},
		},
		{
			name: "an index dropped by a migration file, whose collection holds a collation the index inherits",
			server: server{identity: mongo90,
				namespaces: map[string]connect.Namespace{"users": {Type: "collection", UUID: other, Options: doc(`{"collation": {"locale": "fr", "strength": 2}}`)}},
				indexes:    map[string]bson.Raw{"users.email_1": doc(`{"v": 2, "key": {"email": 1}, "name": "email_1", "collation": {"locale": "fr", "strength": 2}}`)}},
			operations: []model.Operation{{Op: model.OpDropIndex, Collection: "users", Index: "email_1", Expect: model.Expectation{Index: emailSpec}}},
			sent:       []string{`{"dropIndexes":"users","index":"email_1","collectionUUID":{"$binary":{"base64":"ZmVkY2JhOTg3NjU0MzIxMA==","subType":"04"}}}`},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			s := test.server

			result, err := execute(context.Background(), c, &s, test.operations...)

			c.Assert(err, qt.IsNil)
			c.Assert(result.GetOutcome(), qt.Equals, protocol.Execution_APPLIED)
			c.Assert(int(result.GetAppliedCount()), qt.Equals, len(test.operations))
			c.Assert(s.sent, qt.DeepEquals, test.sent)
		})
	}
}

// A batch stops at the first operation that must not or did not run, and the
// outcome says how far it got: NOT_APPLIED or PARTIAL when the operation
// provably had no effect, UNKNOWN when it was sent and its effect is not
// known. Nothing is sent after the stop, and nothing is sent twice.
func TestExecute_FailurePath(t *testing.T) {
	tests := []struct {
		name       string
		server     server
		operations []model.Operation
		outcome    protocol.Execution_Outcome
		applied    uint32
		reason     string
		sent       int
	}{
		{
			name:       "a mongos",
			server:     server{identity: connect.Identity{Version: "8.0.40", Router: true}},
			operations: []model.Operation{createUsers()},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     "the session is connected to a mongos; the provider changes no sharded cluster",
		},
		{
			name:       "a member of a shard's replica set",
			server:     server{identity: connect.Identity{Version: "9.0.9", ShardMember: true}},
			operations: []model.Operation{createUsers()},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     "the session is connected to a member of a shard or of the config servers; the provider changes no sharded cluster",
		},
		{
			name:       "FerretDB",
			server:     server{identity: connect.Identity{Version: "7.0.77", FerretDB: true}},
			operations: []model.Operation{createUsers()},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     "the server is FerretDB, which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only",
		},
		{
			name:       "Amazon DocumentDB",
			server:     server{identity: connect.Identity{Version: "5.0.0", Hosted: "Amazon DocumentDB"}},
			operations: []model.Operation{createUsers()},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     "the address names Amazon DocumentDB, which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only",
		},
		{
			name:       "a server that cannot be identified",
			server:     server{identifyErr: errors.New("dial tcp 10.0.0.1:27017: secret detail")},
			operations: []model.Operation{createUsers()},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     "the server could not be identified before the first command: the read failed",
		},
		{
			name:   "a 9.0 operation on 8.0, refused before the first command",
			server: server{identity: connect.Identity{Version: "8.0.40"}, fcv: "8.0"},
			operations: []model.Operation{
				modifyUsers(`{"validator": {}}`, model.Expectation{UUID: uuid}),
				modifyUsers(`{"validationLevel": "constraint"}`, model.Expectation{UUID: uuid, Server: model.ServerLine}),
			},
			outcome: protocol.Execution_NOT_APPLIED,
			reason:  `modifyCollection of collection "users" is unavailable on this server: it needs MongoDB 9.0 or later, and the server is 8.0`,
		},
		{
			name:       "a 9.0 server still on feature compatibility version 8.0",
			server:     server{identity: mongo90, fcv: "8.0"},
			operations: []model.Operation{modifyUsers(`{"validationLevel": "constraint"}`, model.Expectation{UUID: uuid, Server: model.ServerLine})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     `modifyCollection of collection "users" is unavailable at this server's feature compatibility version: it needs 9.0, and the server's is 8.0`,
		},
		{
			name:   "a collection replaced after the plan read it",
			server: server{identity: mongo90, namespaces: held, answers: []answer{{}, {err: &connect.RefusedError{Code: 361, Name: "CollectionUUIDMismatch"}}}},
			operations: []model.Operation{
				modifyUsers(`{"validator": {}}`, model.Expectation{UUID: uuid}),
				modifyUsers(`{"validationAction": "warn"}`, model.Expectation{UUID: uuid}),
			},
			outcome: protocol.Execution_PARTIAL, applied: 1, sent: 2,
			reason: `modifyCollection of collection "users": the server refused the command (CollectionUUIDMismatch, 361): ` +
				`the collection was dropped or replaced since the plan read it (CollectionUUIDMismatch); plan again`,
		},
		{
			name: "a rename to a name a view holds",
			server: server{identity: mongo90, namespaces: map[string]connect.Namespace{"users": held["users"],
				"people": {Type: "view", Options: adultsView}}},
			operations: []model.Operation{renameUsers(model.Expectation{UUID: uuid})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `renameCollection of collection "users" to "people": a collection or view holds the new name; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a rename of a time-series collection",
			server:     server{identity: mongo90, namespaces: map[string]connect.Namespace{"users": {Type: "timeseries", UUID: uuid}}},
			operations: []model.Operation{renameUsers(model.Expectation{UUID: uuid})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     `renameCollection of collection "users" to "people": the collection is a time-series collection, which the provider does not rename`,
		},
		{
			name:       "a rename whose collection is gone",
			server:     server{identity: mongo90},
			operations: []model.Operation{renameUsers(model.Expectation{Options: usersHeld})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `renameCollection of collection "users" to "people": the collection is not there; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a collection that exists already",
			server:     server{identity: mongo90, answers: []answer{{err: &connect.RefusedError{Code: 48, Name: "NamespaceExists"}}}},
			operations: []model.Operation{createUsers()},
			outcome:    protocol.Execution_NOT_APPLIED, sent: 1,
			reason: `createCollection of collection "users": the server refused the command (NamespaceExists, 48): a collection or view of that name exists`,
		},
		{
			name:       "a command no server was selected for",
			server:     server{identity: mongo90, answers: []answer{{err: connect.ErrNotSent}}},
			operations: []model.Operation{createUsers()},
			outcome:    protocol.Execution_NOT_APPLIED, sent: 1,
			reason: `createCollection of collection "users": the command was not sent: no MongoDB server was selected`,
		},
		{
			name:   "a command whose effect is unknown ends the batch",
			server: server{identity: mongo90, namespaces: map[string]connect.Namespace{"users": {Type: "collection", UUID: uuid}}, answers: []answer{{}, {err: connect.ErrOutcome}}},
			operations: []model.Operation{
				createUsers(),
				createEmail(model.Expectation{}),
				modifyUsers(`{"validationAction": "warn"}`, model.Expectation{UUID: uuid}),
			},
			outcome: protocol.Execution_UNKNOWN, applied: 1, sent: 2,
			reason: `createIndex of index "email_1" on collection "users": the command was sent and its outcome is unknown; inspect the database before going on`,
		},
		{
			name:       "a collection the plan creates, missing when its index is built",
			server:     server{identity: mongo90},
			operations: []model.Operation{createUsers(), createEmail(model.Expectation{})},
			outcome:    protocol.Execution_PARTIAL, applied: 1, sent: 1,
			reason: `createIndex of index "email_1" on collection "users": the collection is not there; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a view where an index expects its collection",
			server:     server{identity: mongo90, namespaces: map[string]connect.Namespace{"users": {Type: "view"}}},
			operations: []model.Operation{createEmail(model.Expectation{})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `createIndex of index "email_1" on collection "users": the collection is not there; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a unique index built over documents that share its key",
			server:     server{identity: mongo90, namespaces: held, answers: []answer{{err: &connect.RefusedError{Code: 11000, Name: "DuplicateKey"}}}},
			operations: []model.Operation{createEmail(model.Expectation{UUID: uuid})},
			outcome:    protocol.Execution_NOT_APPLIED, sent: 1,
			reason: `createIndex of index "email_1" on collection "users": the server refused the command (DuplicateKey, 11000): ` +
				`documents share the index's key, so it is not built; resolve them and plan again`,
		},
		{
			name:       "a collection that cannot be read",
			server:     server{identity: mongo90, readErr: connect.ErrUnavailable},
			operations: []model.Operation{createEmail(model.Expectation{})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     `createIndex of index "email_1" on collection "users": the collection could not be read: the MongoDB server did not answer`,
		},
		{
			name:       "a view whose definition changed",
			server:     server{identity: mongo90, namespaces: map[string]connect.Namespace{"adults": {Type: "view", Options: doc(`{"viewOn": "users", "pipeline": []}`)}}},
			operations: []model.Operation{{Op: model.OpDropView, Collection: "adults", Expect: model.Expectation{View: adultsView}}},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `dropView of view "adults": the view differs from what the operation expects in pipeline; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a view that became a collection",
			server:     server{identity: mongo90, namespaces: map[string]connect.Namespace{"adults": {Type: "collection", UUID: other}}},
			operations: []model.Operation{{Op: model.OpDropView, Collection: "adults", Expect: model.Expectation{View: adultsView}}},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     `dropView of view "adults": the view is not there; the database is not in the state the plan or the migration was made for`,
		},
		{
			name: "a unique conversion over documents that share a key",
			server: server{identity: mongo90, namespaces: held, indexes: map[string]bson.Raw{"users.email_1": prepared},
				answers: []answer{{err: &connect.RefusedError{Code: 359, Name: "CannotConvertIndexToUnique"}}}},
			operations: []model.Operation{{Op: model.OpModifyIndex, Collection: "users", Index: "email_1", Body: doc(`{"unique": true}`), Expect: model.Expectation{UUID: uuid, Index: prepared}}},
			outcome:    protocol.Execution_NOT_APPLIED, sent: 1,
			reason: `modifyIndex of index "email_1" on collection "users": the server refused the command (CannotConvertIndexToUnique, 359): ` +
				`documents share a key; the index stays prepared and refuses new duplicates until they are resolved`,
		},
		{
			name:       "the constraint level over documents the validator refuses",
			server:     server{identity: mongo90, fcv: "9.0", namespaces: held, answers: []answer{{err: &connect.RefusedError{Code: 12370902, Name: "Location12370902"}}}},
			operations: []model.Operation{modifyUsers(`{"validationLevel": "constraint"}`, model.Expectation{UUID: uuid, Server: model.ServerLine})},
			outcome:    protocol.Execution_NOT_APPLIED, sent: 1,
			reason: `modifyCollection of collection "users": the server refused the command (Location12370902, 12370902): ` +
				`documents do not satisfy the validator; the collection stays at the strict level, prepared, with the validator the plan set, until they are corrected`,
		},
		{
			name:       "an index whose key pattern changed",
			server:     server{identity: mongo90, namespaces: held, indexes: map[string]bson.Raw{"users.email_1": doc(`{"key": {"email": -1}, "name": "email_1"}`)}},
			operations: []model.Operation{{Op: model.OpDropIndex, Collection: "users", Index: "email_1", Expect: model.Expectation{UUID: uuid, Index: emailSpec}}},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `dropIndex of index "email_1" on collection "users": the index differs from what the operation expects in key; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name: "an index made unique or given a TTL since the file was generated",
			server: server{identity: mongo90, namespaces: held,
				indexes: map[string]bson.Raw{"users.email_1": doc(`{"key": {"email": 1}, "name": "email_1", "unique": true, "expireAfterSeconds": 60}`)}},
			operations: []model.Operation{{Op: model.OpDropIndex, Collection: "users", Index: "email_1", Expect: model.Expectation{Index: emailSpec}}},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `dropIndex of index "email_1" on collection "users": the index differs from what the operation expects in expireAfterSeconds, unique; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a collection whose validator changed since the file was generated",
			server:     server{identity: mongo90, namespaces: held},
			operations: []model.Operation{modifyUsers(`{"validationAction": "warn"}`, model.Expectation{Options: doc(`{"validator": {"b": {"$exists": true}}}`)})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `modifyCollection of collection "users": the collection differs from what the operation expects in validator; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a collection a file drops, holding options it does not expect",
			server:     server{identity: mongo90, namespaces: held},
			operations: []model.Operation{{Op: model.OpDropCollection, Collection: "users", Expect: model.Expectation{Options: doc(`{}`)}}},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `dropCollection of collection "users": the collection differs from what the operation expects in validator; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "a collection the server reports no UUID for",
			server:     server{identity: mongo90, namespaces: map[string]connect.Namespace{"users": {Type: "collection", Options: usersHeld}}},
			operations: []model.Operation{modifyUsers(`{"validationAction": "warn"}`, model.Expectation{Options: usersHeld})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason:     `modifyCollection of collection "users": the server reports no UUID for the collection, so the command cannot name the collection the operation checked`,
		},
		{
			name:       "a collection a file changes, gone",
			server:     server{identity: mongo90},
			operations: []model.Operation{modifyUsers(`{"validationAction": "warn"}`, model.Expectation{Options: usersHeld})},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `modifyCollection of collection "users": the collection is not there; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "an index that is gone",
			server:     server{identity: mongo90, namespaces: held},
			operations: []model.Operation{{Op: model.OpDropIndex, Collection: "users", Index: "email_1", Expect: model.Expectation{UUID: uuid, Index: emailSpec}}},
			outcome:    protocol.Execution_NOT_APPLIED,
			reason: `dropIndex of index "email_1" on collection "users": the index is not there; ` +
				`the database is not in the state the plan or the migration was made for`,
		},
		{
			name:       "an index that existed already",
			server:     server{identity: mongo90, namespaces: held, answers: []answer{{reply: doc(`{"numIndexesBefore": 2, "numIndexesAfter": 2, "ok": 1}`)}}},
			operations: []model.Operation{createEmail(model.Expectation{UUID: uuid})},
			outcome:    protocol.Execution_NOT_APPLIED, sent: 1,
			reason: `createIndex of index "email_1" on collection "users": the index already existed, so the command changed nothing; the plan read an older state`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			s := test.server

			result, err := execute(context.Background(), c, &s, test.operations...)

			var failed *provider.ExecutionError
			c.Assert(err, qt.ErrorAs, &failed)
			c.Assert(failed.Outcome, qt.Equals, test.outcome)
			c.Assert(failed.Applied, qt.Equals, test.applied)
			c.Assert(failed.Reason, qt.Equals, test.reason)
			c.Assert(result.GetOutcome(), qt.Equals, test.outcome)
			c.Assert(s.sent, qt.HasLen, test.sent)
		})
	}
}

// A canceled call sends nothing more and says the batch stopped before the
// next operation.
func TestExecute_Canceled(t *testing.T) {
	c := testcheck.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := server{identity: mongo90}

	_, err := execute(ctx, c, &s, createUsers())

	var failed *provider.ExecutionError
	c.Assert(err, qt.ErrorAs, &failed)
	c.Assert(failed.Outcome, qt.Equals, protocol.Execution_NOT_APPLIED)
	c.Assert(failed.Reason, qt.Equals, `the call was canceled before createCollection of collection "users" was sent`)
	c.Assert(s.sent, qt.HasLen, 0)
}

// A reason longer than the SDK allows is cut at a character boundary.
func TestExecute_LongReason(t *testing.T) {
	c := testcheck.New(t)
	name := strings.Repeat("é", 120)
	s := server{identity: mongo90}

	_, err := execute(context.Background(), c, &s, model.Operation{Op: model.OpDropIndex, Collection: name, Index: name, Expect: model.Expectation{UUID: uuid, Index: emailSpec}})

	var failed *provider.ExecutionError
	c.Assert(err, qt.ErrorAs, &failed)
	c.Assert(len(failed.Reason) <= 512, qt.IsTrue)
	c.Assert(failed.Reason, qt.Matches, `dropIndex of index "(é)+" on collection "(é)+\.\.\.`)
}
