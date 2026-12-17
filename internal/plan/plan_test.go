package plan_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/plan"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

const (
	userValidator = `{"$jsonSchema": {"required": ["email"]}}`
	newValidator  = `{"$jsonSchema": {"required": ["email", "name"]}}`
	emailIndex    = `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1"}`
)

// Each change is planned as typed operations, ordered by what the server
// needs first, with the precondition Execute checks and the effect the host
// classifies.
func TestPlan_HappyPath(t *testing.T) {
	tests := []struct {
		name             string
		desired, current []object
		steps, edges     []string
		receipts         []string
	}{
		{
			name: "a new collection, its index and a view that reads it",
			desired: []object{
				collection("users", `{"validator": `+userValidator+`}`),
				index("users", "email_1", emailIndex),
				view("adults", `{"viewOn": "users", "pipeline": [{"$match": {"age": {"$gte": {"$numberInt": "18"}}}}]}`),
			},
			steps: []string{
				`0.0 createCollection users ADDITIVE {"validator":{"$jsonSchema":{"required":["email"]}}}`,
				`1.0 createView adults ADDITIVE {"viewOn":"users","pipeline":[{"$match":{"age":{"$gte":18}}}]}`,
				`2.0 createIndex users.email_1 ADDITIVE {"key":{"email":1},"name":"email_1"}`,
			},
			edges:    []string{"0.0 createCollection -> 1.0 createView", "0.0 createCollection -> 2.0 createIndex"},
			receipts: []string{"users: create (0.0 createCollection)", "adults: create (1.0 createView)", "users.email_1: create (2.0 createIndex)"},
		},
		{
			name:    "a dropped collection, after the view that read it, takes its indexes along",
			desired: []object{collection("kept", `{}`), gone(collection("users", "")), gone(view("adults", ""))},
			current: []object{
				collection("kept", `{}`),
				collection("users", `{}`),
				index("users", "email_1", emailIndex),
				view("adults", `{"viewOn": "users", "pipeline": []}`),
			},
			steps: []string{
				`0.0 dropCollection users DESTRUCTIVE [uuid options]`,
				`1.0 dropView adults BEHAVIORAL [view]`,
			},
			edges:    []string{"1.0 dropView -> 0.0 dropCollection"},
			receipts: []string{"users: drop (0.0 dropCollection)", "adults: drop (1.0 dropView)", "users.email_1: dropped with its collection ()"},
		},
		{
			name:     "a collection the server reported no UUID for, bound by the options it expects",
			desired:  []object{collection("users", `{"validator": `+newValidator+`}`)},
			current:  []object{{kind: model.KindCollection, name: "users", doc: `{}`, noUUID: true}},
			steps:    []string{`0.0 modifyCollection users BEHAVIORAL {"validator":{"$jsonSchema":{"required":["email","name"]}}} [options]`},
			receipts: []string{"users: modify (0.0 modifyCollection)"},
		},
		{
			name:     "an index of a collection the server reported no UUID for, which Execute reads",
			desired:  []object{collection("users", `{}`), index("users", "email_1", emailIndex)},
			current:  []object{{kind: model.KindCollection, name: "users", doc: `{}`, noUUID: true}},
			steps:    []string{`0.0 createIndex users.email_1 ADDITIVE {"key":{"email":1},"name":"email_1"}`},
			receipts: []string{"users.email_1: create (0.0 createIndex)"},
		},
		{
			name:     "a validator changed in place",
			desired:  []object{collection("users", `{"validator": `+newValidator+`, "validationAction": "warn"}`)},
			current:  []object{collection("users", `{"validator": `+userValidator+`}`)},
			steps:    []string{`0.0 modifyCollection users BEHAVIORAL {"validator":{"$jsonSchema":{"required":["email","name"]}},"validationAction":"warn"} [uuid options]`},
			receipts: []string{"users: modify (0.0 modifyCollection)"},
		},
		{
			name:     "a capped limit lowered",
			desired:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "4096"}, "max": {"$numberLong": "50"}}`)},
			current:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "8192"}, "max": {"$numberLong": "50"}}`)},
			steps:    []string{`0.0 modifyCollection log DESTRUCTIVE {"cappedSize":4096} [uuid options]`},
			receipts: []string{"log: modify (0.0 modifyCollection)"},
		},
		{
			name:     "a capped document count lowered",
			desired:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "8192"}, "max": {"$numberLong": "10"}}`)},
			current:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "8192"}, "max": {"$numberLong": "50"}}`)},
			steps:    []string{`0.0 modifyCollection log DESTRUCTIVE {"cappedMax":10} [uuid options]`},
			receipts: []string{"log: modify (0.0 modifyCollection)"},
		},
		{
			name:     "a capped limit raised",
			desired:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "8192"}, "max": {"$numberLong": "100"}}`)},
			current:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "8192"}, "max": {"$numberLong": "50"}}`)},
			steps:    []string{`0.0 modifyCollection log ADDITIVE {"cappedMax":100} [uuid options]`},
			receipts: []string{"log: modify (0.0 modifyCollection)"},
		},
		{
			name:     "change stream images turned on",
			desired:  []object{collection("users", `{"changeStreamPreAndPostImages": {"enabled": true}}`)},
			current:  []object{collection("users", `{}`)},
			steps:    []string{`0.0 modifyCollection users BEHAVIORAL {"changeStreamPreAndPostImages":{"enabled":true}} [uuid options]`},
			receipts: []string{"users: modify (0.0 modifyCollection)"},
		},
		{
			name:    "the constraint level, from strict",
			desired: []object{collection("users", `{"validator": `+userValidator+`, "validationLevel": "constraint"}`)},
			current: []object{collection("users", `{"validator": `+userValidator+`}`)},
			steps: []string{
				`0.0 modifyCollection users BEHAVIORAL {"prepareConstraintValidationLevel":true} [uuid options server 9.0]`,
				`0.1 modifyCollection users BEHAVIORAL {"validationLevel":"constraint"} [uuid options server 9.0]`,
			},
			edges:    []string{"0.0 modifyCollection -> 0.1 modifyCollection"},
			receipts: []string{"users: modify in 2 steps (0.0 modifyCollection, 0.1 modifyCollection)"},
		},
		{
			name:    "the constraint level and a new validator, from moderate",
			desired: []object{collection("users", `{"validator": `+newValidator+`, "validationLevel": "constraint", "validationAction": "errorAndLog"}`)},
			current: []object{collection("users", `{"validator": `+userValidator+`, "validationLevel": "moderate"}`)},
			steps: []string{
				`0.0 modifyCollection users BEHAVIORAL {"validator":{"$jsonSchema":{"required":["email","name"]}},"validationLevel":"strict","validationAction":"errorAndLog"} [uuid options server 9.0]`,
				`0.1 modifyCollection users BEHAVIORAL {"prepareConstraintValidationLevel":true} [uuid options server 9.0]`,
				`0.2 modifyCollection users BEHAVIORAL {"validationLevel":"constraint"} [uuid options server 9.0]`,
			},
			edges:    []string{"0.0 modifyCollection -> 0.1 modifyCollection", "0.1 modifyCollection -> 0.2 modifyCollection"},
			receipts: []string{"users: modify in 3 steps (0.0 modifyCollection, 0.1 modifyCollection, 0.2 modifyCollection)"},
		},
		{
			name:    "a new validator under the constraint level, through a visible gap",
			desired: []object{collection("users", `{"validator": `+newValidator+`, "validationLevel": "constraint"}`)},
			current: []object{collection("users", `{"validator": `+userValidator+`, "validationLevel": "constraint"}`)},
			steps: []string{
				`0.0 modifyCollection users DESTRUCTIVE {"validationLevel":"strict"} [uuid options gap]`,
				`0.1 modifyCollection users BEHAVIORAL {"validator":{"$jsonSchema":{"required":["email","name"]}}} [uuid options]`,
				`0.2 modifyCollection users BEHAVIORAL {"prepareConstraintValidationLevel":true} [uuid options server 9.0]`,
				`0.3 modifyCollection users BEHAVIORAL {"validationLevel":"constraint"} [uuid options server 9.0]`,
			},
			edges: []string{
				"0.0 modifyCollection -> 0.1 modifyCollection", "0.1 modifyCollection -> 0.2 modifyCollection",
				"0.2 modifyCollection -> 0.3 modifyCollection",
			},
			receipts: []string{"users: modify in 4 steps (0.0 modifyCollection, 0.1 modifyCollection, 0.2 modifyCollection, 0.3 modifyCollection)"},
		},
		{
			name:    "the constraint level left, in one step",
			desired: []object{collection("users", `{"validator": `+newValidator+`}`)},
			current: []object{collection("users", `{"validator": `+userValidator+`, "validationLevel": "constraint"}`)},
			steps: []string{
				`0.0 modifyCollection users BEHAVIORAL {"validationLevel":"strict"} [uuid options]`,
				`0.1 modifyCollection users BEHAVIORAL {"validator":{"$jsonSchema":{"required":["email","name"]}}} [uuid options]`,
			},
			edges:    []string{"0.0 modifyCollection -> 0.1 modifyCollection"},
			receipts: []string{"users: modify in 2 steps (0.0 modifyCollection, 0.1 modifyCollection)"},
		},
		{
			name:    "a preparation left by an interrupted plan, cleared",
			desired: []object{collection("users", `{"validator": `+newValidator+`}`)},
			current: []object{collection("users", `{"validator": `+userValidator+`, "prepareConstraintValidationLevel": true}`)},
			steps: []string{
				`0.0 modifyCollection users BEHAVIORAL {"prepareConstraintValidationLevel":false} [uuid options server 9.0]`,
				`0.1 modifyCollection users BEHAVIORAL {"validator":{"$jsonSchema":{"required":["email","name"]}}} [uuid options]`,
			},
			edges:    []string{"0.0 modifyCollection -> 0.1 modifyCollection"},
			receipts: []string{"users: modify in 2 steps (0.0 modifyCollection, 0.1 modifyCollection)"},
		},
		{
			name:     "a TTL added to an index",
			desired:  []object{collection("users", `{}`), index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "60"}}`)},
			current:  []object{collection("users", `{}`), index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1"}`)},
			steps:    []string{`0.0 modifyIndex users.seen_1 DESTRUCTIVE {"expireAfterSeconds":60} [uuid index]`},
			receipts: []string{"users.seen_1: modify (0.0 modifyIndex)"},
		},
		{
			name:     "a TTL shortened",
			desired:  []object{collection("users", `{}`), index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "30"}}`)},
			current:  []object{collection("users", `{}`), index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "60"}}`)},
			steps:    []string{`0.0 modifyIndex users.seen_1 DESTRUCTIVE {"expireAfterSeconds":30} [uuid index]`},
			receipts: []string{"users.seen_1: modify (0.0 modifyIndex)"},
		},
		{
			name:     "a TTL lengthened and the index hidden",
			desired:  []object{collection("users", `{}`), index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "600"}, "hidden": true}`)},
			current:  []object{collection("users", `{}`), index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "60"}}`)},
			steps:    []string{`0.0 modifyIndex users.seen_1 BEHAVIORAL {"expireAfterSeconds":600,"hidden":true} [uuid index]`},
			receipts: []string{"users.seen_1: modify (0.0 modifyIndex)"},
		},
		{
			name:    "an index made unique in two steps",
			desired: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true}`)},
			current: []object{collection("users", `{}`), index("users", "email_1", emailIndex)},
			steps: []string{
				`0.0 modifyIndex users.email_1 BEHAVIORAL {"prepareUnique":true} [uuid index]`,
				`0.1 modifyIndex users.email_1 BEHAVIORAL {"unique":true} [uuid index]`,
			},
			edges:    []string{"0.0 modifyIndex -> 0.1 modifyIndex"},
			receipts: []string{"users.email_1: modify in 2 steps (0.0 modifyIndex, 0.1 modifyIndex)"},
		},
		{
			name:     "a preparation left by a failed unique conversion, cleared",
			desired:  []object{collection("users", `{}`), index("users", "email_1", emailIndex)},
			current:  []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "prepareUnique": true}`)},
			steps:    []string{`0.0 modifyIndex users.email_1 BEHAVIORAL {"prepareUnique":false} [uuid index]`},
			receipts: []string{"users.email_1: modify (0.0 modifyIndex)"},
		},
		{
			name:    "an index whose key changes, dropped and created again",
			desired: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "-1"}}, "name": "email_1"}`)},
			current: []object{collection("users", `{}`), index("users", "email_1", emailIndex)},
			steps: []string{
				`0.0 dropIndex users.email_1 BEHAVIORAL rebuild [uuid index]`,
				`0.1 createIndex users.email_1 ADDITIVE {"key":{"email":-1},"name":"email_1"} [uuid]`,
			},
			edges:    []string{"0.0 dropIndex -> 0.1 createIndex"},
			receipts: []string{"users.email_1: drop the index, then create it again (0.0 dropIndex, 0.1 createIndex)"},
		},
		{
			// The drop lifts the unique guarantee until the build ends, so
			// the drop is destructive.
			name: "a unique index whose key changes, dropped and created again",
			desired: []object{collection("users", `{}`),
				index("users", "email_1", `{"key": {"email": {"$numberInt": "-1"}}, "name": "email_1", "unique": true}`)},
			current: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true}`)},
			steps: []string{
				`0.0 dropIndex users.email_1 DESTRUCTIVE rebuild [uuid index]`,
				`0.1 createIndex users.email_1 BEHAVIORAL {"key":{"email":-1},"name":"email_1","unique":true} [uuid]`,
			},
			edges:    []string{"0.0 dropIndex -> 0.1 createIndex"},
			receipts: []string{"users.email_1: drop the index, then create it again (0.0 dropIndex, 0.1 createIndex)"},
		},
		{
			// Documents do not expire until the build ends, so the drop is
			// destructive, and so is the creation of a TTL index.
			name: "a TTL index whose key changes, dropped and created again",
			desired: []object{collection("users", `{}`),
				index("users", "seen_1", `{"key": {"seen": {"$numberInt": "-1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "60"}}`)},
			current: []object{collection("users", `{}`),
				index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "60"}}`)},
			steps: []string{
				`0.0 dropIndex users.seen_1 DESTRUCTIVE rebuild [uuid index]`,
				`0.1 createIndex users.seen_1 DESTRUCTIVE {"key":{"seen":-1},"name":"seen_1","expireAfterSeconds":60} [uuid]`,
			},
			edges:    []string{"0.0 dropIndex -> 0.1 createIndex"},
			receipts: []string{"users.seen_1: drop the index, then create it again (0.0 dropIndex, 0.1 createIndex)"},
		},
		{
			name:    "a renamed index: the old one goes first, since the server refuses two of one key",
			desired: []object{collection("users", `{}`), index("users", "by_email", `{"key": {"email": {"$numberInt": "1"}}, "name": "by_email"}`), gone(index("users", "email_1", ""))},
			current: []object{collection("users", `{}`), index("users", "email_1", emailIndex)},
			steps: []string{
				`0.0 createIndex users.by_email ADDITIVE {"key":{"email":1},"name":"by_email"} [uuid]`,
				`1.0 dropIndex users.email_1 BEHAVIORAL [uuid index]`,
			},
			edges:    []string{"1.0 dropIndex -> 0.0 createIndex"},
			receipts: []string{"users.by_email: create (0.0 createIndex)", "users.email_1: drop (1.0 dropIndex)"},
		},
		{
			name:    "an index swapped for one of another key: the new one first",
			desired: []object{{kind: model.KindCollection, name: "users", doc: `{}`, allIndexes: true}, index("users", "name_1", `{"key": {"name": {"$numberInt": "1"}}, "name": "name_1"}`)},
			current: []object{collection("users", `{}`), index("users", "email_1", emailIndex)},
			steps: []string{
				`0.0 dropIndex users.email_1 BEHAVIORAL [uuid index]`,
				`1.0 createIndex users.name_1 ADDITIVE {"key":{"name":1},"name":"name_1"} [uuid]`,
			},
			edges:    []string{"1.0 createIndex -> 0.0 dropIndex"},
			receipts: []string{"users.email_1: drop (0.0 dropIndex)", "users.name_1: create (1.0 createIndex)"},
		},
		{
			name:     "an index declared without its name, created under its subject's",
			desired:  []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "sparse": true}`)},
			current:  []object{collection("users", `{}`)},
			steps:    []string{`0.0 createIndex users.email_1 ADDITIVE {"key":{"email":1},"name":"email_1","sparse":true} [uuid]`},
			receipts: []string{"users.email_1: create (0.0 createIndex)"},
		},
		{
			name:     "a TTL index created",
			desired:  []object{collection("users", `{}`), index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "60"}}`)},
			current:  []object{collection("users", `{}`)},
			steps:    []string{`0.0 createIndex users.seen_1 DESTRUCTIVE {"key":{"seen":1},"name":"seen_1","expireAfterSeconds":60} [uuid]`},
			receipts: []string{"users.seen_1: create (0.0 createIndex)"},
		},
		{
			name:     "a unique index created",
			desired:  []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true}`)},
			current:  []object{collection("users", `{}`)},
			steps:    []string{`0.0 createIndex users.email_1 BEHAVIORAL {"key":{"email":1},"name":"email_1","unique":true} [uuid]`},
			receipts: []string{"users.email_1: create (0.0 createIndex)"},
		},
		{
			name: "unique and TTL indexes dropped",
			desired: []object{collection("users", `{}`), gone(index("users", "email_1", "")), gone(index("users", "seen_1", "")),
				gone(index("users", "name_1", ""))},
			current: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true}`),
				index("users", "seen_1", `{"key": {"seen": {"$numberInt": "1"}}, "name": "seen_1", "expireAfterSeconds": {"$numberInt": "60"}}`),
				index("users", "name_1", `{"key": {"name": {"$numberInt": "1"}}, "name": "name_1"}`)},
			steps: []string{
				`0.0 dropIndex users.email_1 DESTRUCTIVE [uuid index]`,
				`1.0 dropIndex users.name_1 BEHAVIORAL [uuid index]`,
				`2.0 dropIndex users.seen_1 DESTRUCTIVE [uuid index]`,
			},
			receipts: []string{"users.email_1: drop (0.0 dropIndex)", "users.name_1: drop (1.0 dropIndex)", "users.seen_1: drop (2.0 dropIndex)"},
		},
		{
			// The rename keeps the UUID, so every step after it expects the
			// one the plan read under the old name.
			name: "a collection renamed, its validator changed and an index added under the new name",
			desired: []object{
				{kind: model.KindCollection, name: "people", doc: `{"validator": ` + newValidator + `}`, renamedFrom: "users"},
				index("people", "email_1", emailIndex), index("people", "name_1", `{"key": {"name": {"$numberInt": "1"}}, "name": "name_1"}`),
			},
			current: []object{collection("users", `{"validator": `+userValidator+`}`), index("users", "email_1", emailIndex)},
			steps: []string{
				`0.0 renameCollection users->people BEHAVIORAL [uuid options]`,
				`0.1 modifyCollection people BEHAVIORAL {"validator":{"$jsonSchema":{"required":["email","name"]}}} [uuid options]`,
				`1.0 createIndex people.name_1 ADDITIVE {"key":{"name":1},"name":"name_1"} [uuid]`,
			},
			edges:    []string{"0.0 renameCollection -> 0.1 modifyCollection", "0.1 modifyCollection -> 1.0 createIndex"},
			receipts: []string{"people: rename in 2 steps (0.0 renameCollection, 0.1 modifyCollection)", "people.name_1: create (1.0 createIndex)"},
		},
		{
			name:     "a view's pipeline changed in place",
			desired:  []object{collection("users", `{}`), view("adults", `{"viewOn": "users", "pipeline": [{"$match": {"adult": true}}]}`)},
			current:  []object{collection("users", `{}`), view("adults", `{"viewOn": "users", "pipeline": []}`)},
			steps:    []string{`0.0 modifyView adults BEHAVIORAL {"viewOn":"users","pipeline":[{"$match":{"adult":true}}]} [view]`},
			receipts: []string{"adults: modify (0.0 modifyView)"},
		},
		{
			name: "a view that reads a new view through $lookup, after it",
			desired: []object{
				collection("users", `{}`),
				view("active", `{"viewOn": "users", "pipeline": [{"$match": {"active": true}}]}`),
				view("report", `{"viewOn": "users", "pipeline": [{"$lookup": {"from": "active", "localField": "_id", "foreignField": "_id", "as": "a"}}]}`),
			},
			current: []object{collection("users", `{}`)},
			steps: []string{
				`0.0 createView active ADDITIVE {"viewOn":"users","pipeline":[{"$match":{"active":true}}]}`,
				`1.0 createView report ADDITIVE {"viewOn":"users","pipeline":[{"$lookup":{"from":"active","localField":"_id","foreignField":"_id","as":"a"}}]}`,
			},
			edges:    []string{"0.0 createView -> 1.0 createView"},
			receipts: []string{"active: create (0.0 createView)", "report: create (1.0 createView)"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			result := planned(c, test.desired, test.current)

			c.Assert(refusals(result), qt.HasLen, 0)
			c.Assert(steps(c, result), qt.DeepEquals, test.steps)
			c.Assert(dependencies(result), qt.DeepEquals, test.edges)
			c.Assert(receipts(result), qt.DeepEquals, test.receipts)
		})
	}
}

// A collection drop drops the collection's indexes, and its effects say so,
// so the host's assessment of each index names the step.
func TestPlan_Effects(t *testing.T) {
	c := testcheck.New(t)
	current := []object{collection("users", `{}`), index("users", "_id_", `{"key": {"_id": {"$numberInt": "1"}}, "name": "_id_"}`), index("users", "email_1", emailIndex)}

	result := planned(c, []object{gone(collection("users", ""))}, current)

	c.Assert(effects(result), qt.DeepEquals, []string{"0.0 dropCollection: DROP users, DROP users._id_, DROP users.email_1"})
	c.Assert(objectReceipts(result), qt.DeepEquals, []string{
		"users: changed (0.0 dropCollection)", "users._id_: changed (0.0 dropCollection)", "users.email_1: changed (0.0 dropCollection)",
	})
}

// A rename moves the collection and its indexes from the old name to the
// new one, and its effects say so.
func TestPlan_RenameEffects(t *testing.T) {
	c := testcheck.New(t)
	desired := []object{{kind: model.KindCollection, name: "people", doc: `{}`, renamedFrom: "users"}}
	current := []object{collection("users", `{}`), index("users", "email_1", emailIndex)}

	result := planned(c, desired, current)

	c.Assert(effects(result), qt.DeepEquals, []string{"0.0 renameCollection: DROP users, CREATE people, DROP users.email_1, CREATE people.email_1"})
	c.Assert(objectReceipts(result), qt.DeepEquals, []string{"people: changed (0.0 renameCollection)", "users: changed (0.0 renameCollection)",
		"users.email_1: changed (0.0 renameCollection)"})
}

// A change the planner cannot make safely refuses the batch: the reply
// carries only diagnostics, each naming its change.
func TestPlan_FailurePath(t *testing.T) {
	tests := []struct {
		name             string
		desired, current []object
		want             []string
	}{
		{
			name:    "dropping a collection a declared view reads",
			desired: []object{view("adults", `{"viewOn": "users", "pipeline": []}`), gone(collection("users", ""))},
			current: []object{collection("users", `{}`), view("adults", `{"viewOn": "users", "pipeline": []}`)},
			want:    []string{`INVALID_SCHEMA 0: collection "users": the declared view "adults" reads it`},
		},
		{
			name: "dropping a collection a declared view reads through $unionWith in $facet",
			desired: []object{view("adults", `{"viewOn": "people", "pipeline": [{"$facet": {"all": [{"$unionWith": {"coll": "users"}}]}}]}`),
				collection("people", `{}`), gone(collection("users", ""))},
			current: []object{collection("people", `{}`), collection("users", `{}`)},
			want:    []string{`INVALID_SCHEMA 0: collection "users": the declared view "adults" reads it`},
		},
		{
			name: "dropping anything while a declared view holds a stage the provider cannot read",
			desired: []object{view("found", `{"viewOn": "people", "pipeline": [{"$search": {"text": {"query": "a", "path": "name"}}}]}`), collection("people", `{}`),
				gone(collection("old", ""))},
			current: []object{collection("people", `{}`), collection("old", `{}`), view("found", `{"viewOn": "people", "pipeline": [{"$search": {"text": {"query": "a", "path": "name"}}}]}`)},
			want: []string{`UNSUPPORTED_FEATURE 0: collection "old": the declared view "found" holds a pipeline stage whose reads the plan cannot know, ` +
				`so dropping a namespace could break it`},
		},
		{
			name: "renaming a collection a declared view reads",
			desired: []object{{kind: model.KindCollection, name: "people", doc: `{}`, renamedFrom: "users"},
				view("adults", `{"viewOn": "users", "pipeline": []}`)},
			current: []object{collection("users", `{}`), view("adults", `{"viewOn": "users", "pipeline": []}`)},
			want:    []string{`INVALID_SCHEMA 0: collection "people": the declared view "adults" reads it`},
		},
		{
			name:    "removing a capped collection's max",
			desired: []object{collection("log", `{"capped": true, "size": {"$numberLong": "4096"}}`)},
			current: []object{collection("log", `{"capped": true, "size": {"$numberLong": "4096"}, "max": {"$numberLong": "50"}}`)},
			want: []string{`UNSUPPORTED_FEATURE 0: collection "log": collMod cannot remove a capped collection's max: cappedMax 0 stores 2147483647, ` +
				`measured on 8.0.40 and 9.0.9; declare the max the collection keeps`},
		},
		{
			name: "views that read each other",
			desired: []object{
				collection("users", `{}`),
				view("a", `{"viewOn": "b", "pipeline": []}`),
				view("b", `{"viewOn": "users", "pipeline": [{"$lookup": {"from": "a", "localField": "x", "foreignField": "y", "as": "z"}}]}`),
			},
			current: []object{collection("users", `{}`)},
			want: []string{
				`INVALID_SCHEMA 0: view "a": the declared views read each other in a cycle: a -> b -> a`,
				`INVALID_SCHEMA 1: view "b": the declared views read each other in a cycle: b -> a -> b`,
			},
		},
		{
			name:    "one refusal withholds the steps of every change",
			desired: []object{collection("log", `{"capped": true, "size": {"$numberLong": "4096"}}`), collection("users", `{}`)},
			current: []object{collection("log", `{"capped": true, "size": {"$numberLong": "4096"}, "max": {"$numberLong": "50"}}`)},
			want: []string{`UNSUPPORTED_FEATURE 0: collection "log": collMod cannot remove a capped collection's max: cappedMax 0 stores 2147483647, ` +
				`measured on 8.0.40 and 9.0.9; declare the max the collection keeps`},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			result := planned(c, test.desired, test.current)

			c.Assert(refusals(result), qt.DeepEquals, test.want)
			c.Assert(result.GetContributions(), qt.HasLen, 0)
			c.Assert(result.GetChanges(), qt.HasLen, 0)
		})
	}
}

// A request without the captured objects is not one the SDK lets through,
// and the planner does not guess what the target holds.
func TestPlan_RequiresObjects(t *testing.T) {
	c := testcheck.New(t)
	req := request(c, []object{collection("users", `{}`)}, nil)
	req.DesiredObjects, req.CurrentObjects, req.ContextKinds, req.ChangedSubjects = nil, nil, nil, nil

	result, err := plan.Planner{ProviderID: backend.ProviderID}.Plan(req)

	c.Assert(err, qt.ErrorIs, plan.ErrRequest)
	c.Assert(result, qt.IsNil)
}

// An index whose collection the plan neither finds nor creates is refused:
// createIndexes would create the collection implicitly, with no options.
// The comparison refuses it when nothing declares the collection; the
// planner meets it when the host leaves the collection's creation out.
func TestPlan_IndexWithoutItsCollection(t *testing.T) {
	c := testcheck.New(t)
	req := request(c, []object{collection("users", `{}`), index("users", "email_1", emailIndex)}, nil)
	req.Changes = req.GetChanges()[1:]
	req.ChangedSubjects = []*protocol.ComparisonIdentity{req.GetChanges()[0].GetSubject()}
	c.Assert(provider.ValidatePlanningRequest(backend.Description(), req), qt.IsNil)

	result, err := plan.Planner{ProviderID: backend.ProviderID}.Plan(req)

	c.Assert(err, qt.IsNil)
	c.Assert(refusals(result), qt.DeepEquals, []string{`INVALID_SCHEMA 0: index "email_1" on collection "users": the index's collection is neither ` +
		`on the server nor created by this plan, and createIndexes would create it implicitly`})
}

// Each step of a change expects the definition the steps before it leave,
// as the server reports it after each command: a run that stopped part way
// does not start again from the first step.
func TestPlan_StepExpectations(t *testing.T) {
	for _, test := range []struct {
		name             string
		desired, current []object
		want             []string
	}{
		{
			name:    "a new validator under the constraint level",
			desired: []object{collection("users", `{"validator": `+newValidator+`, "validationLevel": "constraint"}`)},
			current: []object{collection("users", `{"validator": `+userValidator+`, "validationLevel": "constraint"}`)},
			want: []string{
				`0.0 options {"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"constraint"}`,
				`0.1 options {"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"strict"}`,
				`0.2 options {"validator":{"$jsonSchema":{"required":["email","name"]}},"validationLevel":"strict"}`,
				`0.3 options {"validator":{"$jsonSchema":{"required":["email","name"]}},"validationLevel":"strict","prepareConstraintValidationLevel":true}`,
			},
		},
		{
			name: "an index made unique with a TTL",
			desired: []object{
				collection("users", `{}`),
				index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true, "expireAfterSeconds": {"$numberInt": "60"}}`),
			},
			current: []object{collection("users", `{}`), index("users", "email_1", emailIndex)},
			want: []string{
				`0.0 index {"key":{"email":1},"name":"email_1"}`,
				`0.1 index {"key":{"email":1},"name":"email_1","expireAfterSeconds":60}`,
				`0.2 index {"key":{"email":1},"name":"email_1","expireAfterSeconds":60,"prepareUnique":true}`,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			result := planned(c, test.desired, test.current)

			c.Assert(stepExpectations(c, result), qt.DeepEquals, test.want)
		})
	}
}
