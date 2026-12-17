package docop_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

const providerID = "github.com/stokaro/ptah-mongodb-plugin"

// parse reads an operation from its canonical Extended JSON.
func parse(c *qt.C, text string) (docop.Operation, error) {
	doc, err := codec.ParseCanonical([]byte(text), codec.Payload)
	c.Assert(err, qt.IsNil)
	return docop.Parse(doc)
}

// canonical returns the canonical Extended JSON of an operation's payload.
func canonical(c *qt.C, operation docop.Operation) string {
	payload, err := operation.Encode()
	c.Assert(err, qt.IsNil)
	text, err := codec.FormatCanonical(payload)
	c.Assert(err, qt.IsNil)
	return string(text)
}

// Each operation reads from any key order and spelling of a flag and writes
// one canonical document: the common fields first, then the operation's in
// a fixed order, a false flag left out, a count as a 64-bit integer and a
// time budget as Go prints a duration.
func TestParse_HappyPath(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{{
		name: "insert",
		text: `{"collection": "users", "op": "insert", "documents": [{"_id": {"$numberInt": "1"}}, {"_id": {"$numberInt": "2"}}]}`,
		want: `{"op":"insert","collection":"users","documents":[{"_id":{"$numberInt":"1"}},{"_id":{"$numberInt":"2"}}]}`,
	}, {
		name: "update with operators, multi, its bound, a time limit and a visible bypass",
		text: `{"op": "update", "collection": "users", "filter": {"status": "new"}, "update": {"$set": {"status": "active"}}, "multi": true, "bypassDocumentValidation": true,
			"maxTime": "1m30s", "expectedAtMost": {"$numberInt": "500"}}`,
		want: `{"op":"update","collection":"users","filter":{"status":"new"},"update":{"$set":{"status":"active"}},"multi":true,` +
			`"expectedAtMost":{"$numberLong":"500"},"maxTime":"1m30s","bypassDocumentValidation":true}`,
	}, {
		name: "update with a pipeline and a false flag",
		text: `{"op": "update", "collection": "users", "filter": {}, "update": [{"$set": {"n": {"$add": ["$n", {"$numberInt": "1"}]}}}], "multi": false}`,
		want: `{"op":"update","collection":"users","filter":{},"update":[{"$set":{"n":{"$add":["$n",{"$numberInt":"1"}]}}}]}`,
	}, {
		name: "delete",
		text: `{"op": "delete", "collection": "users", "filter": {"status": "gone"}, "multi": true, "expectedAtMost": {"$numberLong": "20"}}`,
		want: `{"op":"delete","collection":"users","filter":{"status":"gone"},"multi":true,"expectedAtMost":{"$numberLong":"20"}}`,
	}, {
		name: "delete of one document with a time limit",
		text: `{"op": "delete", "collection": "users", "filter": {"_id": "a"}, "maxTime": "250ms"}`,
		want: `{"op":"delete","collection":"users","filter":{"_id":"a"},"maxTime":"250ms"}`,
	}, {
		name: "assert a count written as an int32",
		text: `{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberInt": "3"}}`,
		want: `{"op":"assert","collection":"users","filter":{},"count":{"$numberLong":"3"}}`,
	}, {
		name: "assert absent",
		text: `{"op": "assert", "collection": "users", "filter": {"email": null}, "expect": "absent"}`,
		want: `{"op":"assert","collection":"users","filter":{"email":null},"expect":"absent"}`,
	}, {
		name: "backfill with every field",
		text: `{"op": "backfill", "collection": "users", "minServerVersion": "8.0", "minFeatureCompatibilityVersion": "8.0",
			"collectionUUID": {"$binary": {"base64": "AAECAwQFBgcICQoLDA0ODw==", "subType": "04"}},
			"filter": {"v": {"$exists": false}}, "update": {"$set": {"v": {"$numberInt": "2"}}},
			"batchSize": {"$numberInt": "500"}, "timeBudget": "90s", "converges": true}`,
		want: `{"op":"backfill","collection":"users","collectionUUID":{"$binary":{"base64":"AAECAwQFBgcICQoLDA0ODw==","subType":"04"}},` +
			`"minServerVersion":"8.0","minFeatureCompatibilityVersion":"8.0","filter":{"v":{"$exists":false}},"update":{"$set":{"v":{"$numberInt":"2"}}},` +
			`"batchSize":{"$numberInt":"500"},"timeBudget":"1m30s","converges":true}`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			operation, err := parse(c, tc.text)
			c.Assert(err, qt.IsNil)
			c.Assert(canonical(c, operation), qt.Equals, tc.want)
		})
	}
}

// Every refusal of an operation names what the author wrote wrong.
func TestParse_FailurePath(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		wantErr string
	}{
		{"no op", `{"collection": "users"}`, `.*the op field is missing or not a string`},
		{"an unknown op", `{"op": "runCommand", "collection": "users"}`, `.*the op is not insert, update, delete, assert or backfill`},
		{"an unknown field", `{"op": "delete", "collection": "users", "filter": {}, "hint": {"_id": {"$numberInt": "1"}}}`, `.*a delete holds a field it does not take`},
		{"a field of another op", `{"op": "insert", "collection": "users", "documents": [{}], "multi": true}`, `.*an insert holds a field it does not take`},
		{"no collection", `{"op": "delete", "filter": {}}`, `.*a delete names its collection as a string`},
		{"an invalid collection name", `{"op": "delete", "collection": "a$b", "filter": {}}`, `.*the collection name is not one MongoDB accepts`},
		{"a system collection", `{"op": "delete", "collection": "system.views", "filter": {}}`, `.*the collection belongs to MongoDB or holds the provider's own state.*`},
		{"the history collection", `{"op": "delete", "collection": "ptah.history", "filter": {}}`, `.*the collection belongs to MongoDB or holds the provider's own state.*`},
		{"the lock collection", `{"op": "insert", "collection": "ptah.locks", "documents": [{}]}`, `.*the collection belongs to MongoDB or holds the provider's own state.*`},
		{"the checkpoint collection", `{"op": "assert", "collection": "ptah.checkpoints", "filter": {}, "expect": "absent"}`, `.*the collection belongs to MongoDB or holds the provider's own state.*`},
		{"a UUID of another subtype", `{"op": "delete", "collection": "users", "filter": {}, "collectionUUID": {"$binary": {"base64": "AAECAwQFBgcICQoLDA0ODw==", "subType": "00"}}}`, `.*collectionUUID is a binary value of subtype 4 and 16 bytes`},
		{"a version that is not one", `{"op": "delete", "collection": "users", "filter": {}, "minServerVersion": "eight"}`, `.*minServerVersion is major.minor or major.minor.patch`},
		{"a version that is a number", `{"op": "delete", "collection": "users", "filter": {}, "minFeatureCompatibilityVersion": {"$numberInt": "8"}}`, `.*minFeatureCompatibilityVersion is a string such as "8.0"`},
		{"no documents", `{"op": "insert", "collection": "users", "documents": []}`, `.*an insert holds from 1 to 10000 documents`},
		{"documents not an array", `{"op": "insert", "collection": "users", "documents": {}}`, `.*an insert holds its documents as an array`},
		{"a document that is a string", `{"op": "insert", "collection": "users", "documents": ["x"]}`, `.*every element of documents is a document`},
		{"no filter", `{"op": "delete", "collection": "users"}`, `.*a delete holds its filter as a document`},
		{"$where in a filter", `{"op": "delete", "collection": "users", "filter": {"$where": "true"}}`, `.*\$where, \$function and \$accumulator are refused`},
		{"$function nested in $expr", `{"op": "update", "collection": "users", "filter": {"$expr": {"$function": {"body": "x", "args": [], "lang": "js"}}}, "update": {"$set": {"a": {"$numberInt": "1"}}}}`, `.*\$where, \$function and \$accumulator are refused`},
		{"a JavaScript value", `{"op": "delete", "collection": "users", "filter": {"a": {"$code": "1"}}}`, `.*an operation carries no JavaScript`},
		{"a JavaScript value in a document", `{"op": "insert", "collection": "users", "documents": [{"a": {"$code": "1"}}]}`, `.*an operation carries no JavaScript`},
		{"no update", `{"op": "update", "collection": "users", "filter": {}}`, `.*an update holds its update`},
		{"a replacement document", `{"op": "update", "collection": "users", "filter": {}, "update": {"name": "x"}}`, `.*an update document holds update operators such as \$set only.*`},
		{"an empty update", `{"op": "update", "collection": "users", "filter": {}, "update": {}}`, `.*an update document sets something`},
		{"an update of another type", `{"op": "update", "collection": "users", "filter": {}, "update": "x"}`, `.*an update is a document of update operators or an array of pipeline stages`},
		{"an empty pipeline", `{"op": "update", "collection": "users", "filter": {}, "update": []}`, `.*an update pipeline holds at least one stage`},
		{"$out in a pipeline", `{"op": "update", "collection": "users", "filter": {}, "update": [{"$out": "other"}]}`, `.*\$out and \$merge are refused`},
		{"$merge in a pipeline", `{"op": "backfill", "collection": "users", "filter": {}, "update": [{"$merge": {"into": "other"}}], "batchSize": {"$numberInt": "10"}}`, `.*\$out and \$merge are refused`},
		{"a stage an update does not take", `{"op": "update", "collection": "users", "filter": {}, "update": [{"$lookup": {}}]}`, `.*an update pipeline holds only \$addFields, \$set, \$project, \$unset, \$replaceRoot, \$replaceWith stages`},
		{"a stage of two names", `{"op": "update", "collection": "users", "filter": {}, "update": [{"$set": {}, "$unset": "a"}]}`, `.*every stage of an update pipeline names one stage`},
		{"a stage that is not a document", `{"op": "update", "collection": "users", "filter": {}, "update": ["$set"]}`, `.*every stage of an update pipeline is a document`},
		{"$out nested in an update document", `{"op": "update", "collection": "users", "filter": {}, "update": {"$set": {"a": {"$out": "other"}}}}`,
			`.*an operation does not write elsewhere: \$out and \$merge are refused`},
		{"$accumulator nested in a stage", `{"op": "update", "collection": "users", "filter": {}, "update": [{"$set": {"a": {"$accumulator": {}}}}]}`, `.*\$where, \$function and \$accumulator are refused`},
		{"multi not a boolean", `{"op": "delete", "collection": "users", "filter": {}, "multi": {"$numberInt": "1"}}`, `.*multi is true or false`},
		{"an update of many documents without a bound", `{"op": "update", "collection": "users", "filter": {}, "update": {"$set": {"a": true}}, "multi": true}`,
			`.*an update of many documents \(multi\) states expectedAtMost, the most documents its filter may match`},
		{"a delete of many documents without a bound", `{"op": "delete", "collection": "users", "filter": {}, "multi": true}`,
			`.*a delete of many documents \(multi\) states expectedAtMost, the most documents its filter may match`},
		{"a bound on a write of one document", `{"op": "delete", "collection": "users", "filter": {}, "expectedAtMost": {"$numberInt": "1"}}`,
			`.*expectedAtMost bounds a write of many documents \(multi\); a write of one document needs none`},
		{"a bound of zero", `{"op": "delete", "collection": "users", "filter": {}, "multi": true, "expectedAtMost": {"$numberInt": "0"}}`,
			`.*expectedAtMost is a whole number of documents from 1, written as \$numberInt or \$numberLong`},
		{"a bound that is a double", `{"op": "delete", "collection": "users", "filter": {}, "multi": true, "expectedAtMost": {"$numberDouble": "5.0"}}`,
			`.*expectedAtMost is a whole number of documents from 1.*`},
		{"a time limit in microseconds", `{"op": "delete", "collection": "users", "filter": {}, "maxTime": "1500us"}`, `.*maxTime is a duration such as "30s", in whole milliseconds, from 1ms to 24h0m0s`},
		{"a time limit of zero", `{"op": "delete", "collection": "users", "filter": {}, "maxTime": "0s"}`, `.*maxTime is a duration such as "30s".*`},
		{"a time limit above the bound", `{"op": "update", "collection": "users", "filter": {}, "update": {"$set": {"a": true}}, "maxTime": "25h"}`, `.*maxTime is a duration such as "30s".*`},
		{"a time limit that is a number", `{"op": "delete", "collection": "users", "filter": {}, "maxTime": {"$numberInt": "30"}}`, `.*maxTime is a duration such as "30s".*`},
		{"a time limit on an insert", `{"op": "insert", "collection": "users", "documents": [{}], "maxTime": "30s"}`, `.*an insert holds a field it does not take`},
		{"a bypass not a boolean", `{"op": "insert", "collection": "users", "documents": [{}], "bypassDocumentValidation": "yes"}`, `.*bypassDocumentValidation is true or false`},
		{"an assert with count and expect", `{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberInt": "1"}, "expect": "exists"}`, `.*an assert states exactly one of count and expect`},
		{"an assert with neither", `{"op": "assert", "collection": "users", "filter": {}}`, `.*an assert states exactly one of count and expect`},
		{"a negative count", `{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberLong": "-1"}}`, `.*count is a whole number of documents.*`},
		{"a count that is a double", `{"op": "assert", "collection": "users", "filter": {}, "count": {"$numberDouble": "1.0"}}`, `.*count is a whole number of documents.*`},
		{"an unknown expectation", `{"op": "assert", "collection": "users", "filter": {}, "expect": "some"}`, `.*expect is "exists" or "absent"`},
		{"a backfill without a batch size", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": {"$set": {"a": {"$numberInt": "1"}}}}`, `.*batchSize is a whole number from 1 to 10000`},
		{"a batch size of zero", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": {"$set": {"a": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "0"}}`, `.*batchSize is a whole number from 1 to 10000`},
		{"a batch size above the bound", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": {"$set": {"a": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "10001"}}`, `.*batchSize is a whole number from 1 to 10000`},
		{"a time budget below the bound", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": {"$set": {"a": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "10"}, "timeBudget": "500ms"}`, `.*timeBudget is a duration such as "10m".*`},
		{"a time budget in microseconds", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": {"$set": {"a": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "10"}, "timeBudget": "1.0001s"}`, `.*timeBudget is a duration such as "10m".*`},
		{"a time budget above the bound", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": {"$set": {"a": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "10"}, "timeBudget": "25h"}`, `.*timeBudget is a duration such as "10m".*`},
		{"a converging backfill over every document", `{"op": "backfill", "collection": "users", "filter": {}, "update": {"$set": {"a": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "10"}, "converges": true}`, `.*a converging backfill needs a filter that documents stop matching.*`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			operation, err := parse(c, tc.text)
			c.Assert(err, qt.ErrorIs, docop.ErrOperation)
			c.Assert(err, qt.ErrorMatches, tc.wantErr)
			c.Assert(operation, qt.DeepEquals, docop.Operation{})
		})
	}
}

// An envelope carries the canonical payload, names the collection as its
// owner and reads back to the same operation.
func TestEnvelope_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	operation, err := parse(c, `{"op": "delete", "collection": "users", "filter": {"a": {"$numberInt": "1"}}, "multi": true, "expectedAtMost": {"$numberLong": "3"}, "maxTime": "5s"}`)
	c.Assert(err, qt.IsNil)
	envelope, err := docop.Envelope(providerID, operation)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateUnit(&protocol.Unit{ChangeId: "0", Body: &protocol.Unit_Native{Native: envelope}}), qt.IsNil)
	c.Assert(envelope.GetOwner(), qt.CmpEquals(protocmp.Transform()), &protocol.Reference{Engine: "mongodb", Kind: "ptah.run/mongodb/collection", Name: "users"})
	got, err := docop.FromEnvelope(providerID, envelope)
	c.Assert(err, qt.IsNil)
	c.Assert(canonical(c, got), qt.Equals, canonical(c, operation))
}

func marshal(c *qt.C, doc bson.D) []byte {
	payload, err := bson.Marshal(doc)
	c.Assert(err, qt.IsNil)
	return payload
}

// envelope returns the envelope of a delete with change applied to it.
func envelope(c *qt.C, change func(*protocol.Envelope)) *protocol.Envelope {
	operation, err := parse(c, `{"op": "delete", "collection": "users", "filter": {}}`)
	c.Assert(err, qt.IsNil)
	value, err := docop.Envelope(providerID, operation)
	c.Assert(err, qt.IsNil)
	change(value)
	return value
}

// An envelope is read only when every field is the one Envelope writes.
func TestFromEnvelope_FailurePath(t *testing.T) {
	reordered := marshal(testcheck.New(t), bson.D{{Key: "collection", Value: "users"}, {Key: "op", Value: "delete"}, {Key: "filter", Value: bson.D{}}})
	tests := []struct {
		name    string
		change  func(*protocol.Envelope)
		wantErr string
	}{
		{"another provider", func(e *protocol.Envelope) { e.ProviderId = "example.com/other" }, `.*the unit is not a document operation of this provider's model`},
		{"another kind", func(e *protocol.Envelope) { e.Kind = "ptah.run/mongodb/index" }, `.*the unit is not a document operation of this provider's model`},
		{"another schema version", func(e *protocol.Envelope) { e.SchemaVersion = 2 }, `.*the unit is not a document operation of this provider's model`},
		{"another model", func(e *protocol.Envelope) { e.DefinitionSha256 = "" }, `.*the unit is not a document operation of this provider's model`},
		{"a required feature", func(e *protocol.Envelope) { e.RequiredFeatures = []string{"units.execute"} }, `.*a document operation requires no feature and binds no database context`},
		{"a database context", func(e *protocol.Envelope) { e.Context = &protocol.DatabaseContext{Database: "app"} }, `.*a document operation requires no feature and binds no database context`},
		{"a payload in another key order", func(e *protocol.Envelope) { e.Payload = reordered }, `.*the payload is not the operation's canonical form`},
		{"another owner", func(e *protocol.Envelope) { e.Owner = docop.Owner("other") }, `.*the unit's owner is not the collection the operation names`},
		{"an owner in a database", func(e *protocol.Envelope) { e.Owner.Database = "app" }, `.*the unit's owner is not the collection the operation names`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			got, err := docop.FromEnvelope(providerID, envelope(c, tc.change))
			c.Assert(err, qt.ErrorIs, docop.ErrOperation)
			c.Assert(err, qt.ErrorMatches, tc.wantErr)
			c.Assert(got, qt.DeepEquals, docop.Operation{})
		})
	}
}

// A normalized operation projects its payload and states its effect.
func TestNormalize_HappyPath(t *testing.T) {
	tests := []struct {
		name string
		text string
		want protocol.ChangeSemantics_Impact
	}{
		{"insert", `{"op": "insert", "collection": "users", "documents": [{}]}`, protocol.ChangeSemantics_ADDITIVE},
		{"update", `{"op": "update", "collection": "users", "filter": {}, "update": {"$set": {"a": {"$numberInt": "1"}}}}`, protocol.ChangeSemantics_BEHAVIORAL},
		{"delete", `{"op": "delete", "collection": "users", "filter": {}}`, protocol.ChangeSemantics_DESTRUCTIVE},
		{"assert", `{"op": "assert", "collection": "users", "filter": {}, "expect": "exists"}`, protocol.ChangeSemantics_ADDITIVE},
		{"backfill", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": {"$set": {"a": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "10"}}`, protocol.ChangeSemantics_BEHAVIORAL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			operation, err := parse(c, tc.text)
			c.Assert(err, qt.IsNil)
			value, err := docop.Envelope(providerID, operation)
			c.Assert(err, qt.IsNil)
			got, err := docop.Normalize(providerID, &protocol.ValueInput{Id: "v", Representation: protocol.ValueInput_OPERATION, Value: value})
			c.Assert(err, qt.IsNil)
			c.Assert(got.GetCanonicalProjection(), qt.DeepEquals, []byte(canonical(c, operation)))
			c.Assert(got.GetCanonicalFormat(), qt.Equals, docop.Format)
			c.Assert(got.GetOperationSemantics().GetImpact(), qt.Equals, tc.want)
			c.Assert(got.GetOperationSemantics().GetAccess(), qt.Equals, protocol.ChangeSemantics_UNCHANGED)
			c.Assert(got.GetValue(), qt.CmpEquals(protocmp.Transform()), value)
		})
	}
}

// A document operation has no desired or observed form.
func TestNormalize_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	got, err := docop.Normalize(providerID, &protocol.ValueInput{Id: "v", Representation: protocol.ValueInput_DESIRED, Value: envelope(c, func(*protocol.Envelope) {})})
	c.Assert(err, qt.ErrorMatches, `.*a document operation has the operation representation only`)
	c.Assert(got, qt.IsNil)
}

// The model the description lists is the one an envelope names.
func TestValueModel_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	got := docop.ValueModel()
	c.Assert(got.GetKind(), qt.Equals, docop.Kind)
	c.Assert(got.GetRepresentation(), qt.Equals, protocol.ValueInput_OPERATION)
	c.Assert(got.GetDefinitionSha256(), qt.Equals, envelope(c, func(*protocol.Envelope) {}).GetDefinitionSha256())
}

// A version compares by its numbers; a suffix after - or + is ignored.
func TestAtLeast_HappyPath(t *testing.T) {
	tests := []struct {
		version, minimum string
		want             bool
	}{
		{"8.0.40", "8.0", true},
		{"9.0.9", "8.0.40", true},
		{"8.0.4", "8.0.40", false},
		{"8.0", "8.0", true},
		{"7.0.12", "8.0", false},
		{"8.2.0-rc1", "8.2", true},
		{"10.0.0", "9.0", true},
	}
	for _, tc := range tests {
		t.Run(tc.version+" "+tc.minimum, func(t *testing.T) {
			c := testcheck.New(t)
			got, err := docop.AtLeast(tc.version, tc.minimum)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

// A text that is not a version is refused.
func TestAtLeast_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	got, err := docop.AtLeast("8", "8.0")
	c.Assert(err, qt.ErrorMatches, "not a version")
	c.Assert(got, qt.IsFalse)
}
