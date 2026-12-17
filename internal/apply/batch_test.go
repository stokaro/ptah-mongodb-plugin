package apply_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// step is a unit the caller runs, such as a document operation: it records
// that it ran among the commands its server was sent, and answers result.
type step struct {
	server *server
	result apply.Result
}

func (s step) Describe() string { return `insert of collection "users"` }

func (s step) Run(context.Context) apply.Result {
	s.server.sent = append(s.server.sent, "step")
	return s.result
}

// unit is one row's unit: a planned operation, or a step's result.
type unit struct {
	operation *model.Operation
	step      *apply.Result
}

func planned(operation model.Operation) unit { return unit{operation: &operation} }

func ran(effect apply.Effect, reason, message string) unit {
	return unit{step: &apply.Result{Effect: effect, Reason: reason, Message: message}}
}

// runBatch runs units on s, with a guard that answers guard's reasons in
// turn and then nothing, and returns the outcome and what the SDK's client
// makes of it.
func runBatch(c *qt.C, s *server, units []unit, guard []string) (*protocol.Execution, error) {
	c.Helper()
	batch := apply.Batch{Guard: func(context.Context) string {
		if len(guard) == 0 {
			return ""
		}
		reason := guard[0]
		guard = guard[1:]
		return reason
	}}
	for _, u := range units {
		if u.step != nil {
			batch.Units = append(batch.Units, apply.Unit{Step: step{server: s, result: *u.step}})
			continue
		}
		c.Assert(u.operation.Validate(), qt.IsNil)
		batch.Units = append(batch.Units, apply.Unit{Operation: *u.operation})
	}
	result := apply.Execute(context.Background(), s, batch)
	return result, provider.CheckExecution(len(units), result)
}

// Planned operations and the caller's steps run in one batch, in order,
// under one outcome policy; an applied batch says what its steps did.
func TestExecuteBatch_HappyPath(t *testing.T) {
	tests := []struct {
		name    string
		server  server
		units   []unit
		sent    []string
		message string
	}{
		{
			name:    "a planned operation and then a document operation",
			server:  server{identity: mongo90},
			units:   []unit{planned(createUsers()), ran(apply.Applied, "", "inserted 2 documents")},
			sent:    []string{`{"create":"users","validator":{"a":{"$exists":true}}}`, "step"},
			message: "2 units applied",
		},
		{
			name:    "one document operation, whose message is the batch's",
			server:  server{identity: mongo90},
			units:   []unit{ran(apply.Applied, "", "modified 3 documents in 1 batches")},
			sent:    []string{"step"},
			message: "modified 3 documents in 1 batches",
		},
		{
			name:   "planned operations alone say nothing",
			server: server{identity: mongo90},
			units:  []unit{planned(createUsers())},
			sent:   []string{`{"create":"users","validator":{"a":{"$exists":true}}}`},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			s := test.server

			result, err := runBatch(c, &s, test.units, nil)

			c.Assert(err, qt.IsNil)
			c.Assert(result.GetOutcome(), qt.Equals, protocol.Execution_APPLIED)
			c.Assert(int(result.GetAppliedCount()), qt.Equals, len(test.units))
			c.Assert(result.GetMessage(), qt.Equals, test.message)
			c.Assert(s.sent, qt.DeepEquals, test.sent)
		})
	}
}

// A document operation stops the batch as a planned one does, and the
// server and the guard are checked before it runs.
func TestExecuteBatch_FailurePath(t *testing.T) {
	tests := []struct {
		name    string
		server  server
		units   []unit
		guard   []string
		outcome protocol.Execution_Outcome
		applied uint32
		reason  string
		sent    []string
	}{
		{
			name:    "a mongos, refused before a document operation",
			server:  server{identity: connect.Identity{Version: "8.0.40", Router: true}},
			units:   []unit{ran(apply.Applied, "", "inserted 1 documents")},
			outcome: protocol.Execution_NOT_APPLIED,
			reason:  "the session is connected to a mongos; the provider changes no sharded cluster",
		},
		{
			name:    "a shard member, refused before a document operation",
			server:  server{identity: connect.Identity{Version: "9.0.9", ShardMember: true}},
			units:   []unit{ran(apply.Applied, "", "inserted 1 documents")},
			outcome: protocol.Execution_NOT_APPLIED,
			reason:  "the session is connected to a member of a shard or of the config servers; the provider changes no sharded cluster",
		},
		{
			name:    "a document operation proven to change nothing, after a planned one",
			server:  server{identity: mongo90},
			units:   []unit{planned(createUsers()), ran(apply.NotApplied, "the assertion failed", "")},
			outcome: protocol.Execution_PARTIAL, applied: 1,
			reason: "the assertion failed",
			sent:   []string{`{"create":"users","validator":{"a":{"$exists":true}}}`, "step"},
		},
		{
			name:    "a document operation whose effect is unknown",
			server:  server{identity: mongo90},
			units:   []unit{planned(createUsers()), ran(apply.Unknown, "the write's outcome is unknown", ""), planned(createUsers())},
			outcome: protocol.Execution_UNKNOWN, applied: 1,
			reason: "the write's outcome is unknown",
			sent:   []string{`{"create":"users","validator":{"a":{"$exists":true}}}`, "step"},
		},
		{
			name:    "the guard, which stops the batch before the next unit",
			server:  server{identity: mongo90},
			units:   []unit{planned(createUsers()), ran(apply.Applied, "", "inserted 1 documents")},
			guard:   []string{"", "the lock was lost"},
			outcome: protocol.Execution_PARTIAL, applied: 1,
			reason: "the lock was lost",
			sent:   []string{`{"create":"users","validator":{"a":{"$exists":true}}}`},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			s := test.server

			result, err := runBatch(c, &s, test.units, test.guard)

			var failed *provider.ExecutionError
			c.Assert(err, qt.ErrorAs, &failed)
			c.Assert(failed.Outcome, qt.Equals, test.outcome)
			c.Assert(failed.Applied, qt.Equals, test.applied)
			c.Assert(failed.Reason, qt.Equals, test.reason)
			c.Assert(result.GetOutcome(), qt.Equals, test.outcome)
			c.Assert(s.sent, qt.DeepEquals, test.sent)
		})
	}
}

// A server the provider changes nothing on is told apart by what hello and
// buildInfo say; any other is not refused.
func TestRefusal(t *testing.T) {
	tests := []struct {
		name   string
		server server
		reason string
	}{
		{"a mongod", server{identity: mongo90}, ""},
		{"a mongos", server{identity: connect.Identity{Version: "8.0.40", Router: true}}, "the session is connected to a mongos; the provider changes no sharded cluster"},
		{"a shard member", server{identity: connect.Identity{Version: "8.0.40", ShardMember: true}},
			"the session is connected to a member of a shard or of the config servers; the provider changes no sharded cluster"},
		{"Azure Cosmos DB", server{identity: connect.Identity{Version: "4.2.0", Hosted: "Azure Cosmos DB"}},
			"the address names Azure Cosmos DB, which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only"},
		{"a server that cannot be identified", server{identifyErr: connect.ErrUnavailable},
			"the server could not be identified before the first command: the MongoDB server did not answer"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			s := test.server

			c.Assert(apply.Refusal(context.Background(), &s), qt.Equals, test.reason)
			c.Assert(s.sent, qt.HasLen, 0)
		})
	}
}
