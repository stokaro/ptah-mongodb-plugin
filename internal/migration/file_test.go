package migration_test

import (
	"math"
	"os"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

const providerID = backend.ProviderID

// header is the start of every body, up to the units.
const header = `{"formatVersion": {"$numberInt": "1"}, "provider": "github.com/stokaro/ptah-mongodb-plugin", "units": [`

// splitRequest is the request a host sends for body.
func splitRequest(body string) *protocol.SplitMigrationRequest {
	return &protocol.SplitMigrationRequest{Engine: "mongodb", Format: migration.Extension, Body: body}
}

// split splits body and checks the reply as the SDK does.
func split(c *qt.C, body string) *protocol.MigrationSplit {
	request := splitRequest(body)
	result := migration.Split(providerID, request)
	c.Assert(provider.ValidateMigrationSplit(backend.Description(), request, result), qt.IsNil)
	return result
}

// docsExample returns the example file docs/document-operations.md shows.
func docsExample(c *qt.C) string {
	page, err := os.ReadFile("../../docs/document-operations.md")
	c.Assert(err, qt.IsNil)
	_, after, found := strings.Cut(string(page), "<!-- example: 1767225600_plans.up.mongodb.json -->\n```json\n")
	c.Assert(found, qt.IsTrue)
	body, _, found := strings.Cut(after, "```\n")
	c.Assert(found, qt.IsTrue)
	return body
}

// The documented example splits into its units, each running outside a
// transaction, each with its exact text as source.
func TestSplit_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	body := docsExample(c)
	result := split(c, body)
	c.Assert(result.GetRefusal(), qt.IsNil)
	c.Assert(result.GetUnits(), qt.HasLen, 6)
	ops := make([]string, 0, len(result.GetUnits()))
	for _, unit := range result.GetUnits() {
		c.Assert(unit.GetPlacement(), qt.Equals, protocol.MigrationUnit_OUTSIDE)
		c.Assert(strings.Count(body, unit.GetSource()), qt.Equals, 1)
		c.Assert(unit.GetNative().GetKind(), qt.Equals, docop.Kind)
		operation, err := docop.FromEnvelope(providerID, unit.GetNative())
		c.Assert(err, qt.IsNil)
		ops = append(ops, string(operation.Op))
	}
	c.Assert(ops, qt.DeepEquals, []string{"assert", "insert", "update", "backfill", "delete", "assert"})
	c.Assert(result.GetUnits()[0].GetSource(), qt.Equals, `{"op": "assert", "collection": "users", "filter": {"status": "legacy"}, "expect": "absent"}`)
}

// A file with no unit splits into none.
func TestSplit_HappyPath_Empty(t *testing.T) {
	c := testcheck.New(t)
	result := split(c, header+"]}")
	c.Assert(result.GetRefusal(), qt.IsNil)
	c.Assert(result.GetUnits(), qt.HasLen, 0)
}

// A body the format does not hold is refused whole, its range the whole
// body.
func TestSplit_FailurePath_Body(t *testing.T) {
	tests := []struct {
		name   string
		format string
		body   string
		reason string
	}{
		{"the SQL form", "", header + "]}", `MongoDB migrations are mongodb.json files; the engine has no SQL form`},
		{"not JSON", migration.Extension, `formatVersion: 1`, `the body is not one JSON document of the format`},
		{"an array", migration.Extension, `[]`, `the body is not one JSON document of the format`},
		{"text after the document", migration.Extension, header + "]} {}", `the body is not one JSON document of the format`},
		{"a relaxed number", migration.Extension, `{"formatVersion": 1, "provider": "github.com/stokaro/ptah-mongodb-plugin", "units": []}`, `the text is not canonical Extended JSON v2: .*`},
		{"a repeated top-level key", migration.Extension, header + `], "units": []}`, `a key repeats in one document`},
		{"an unknown top-level key", migration.Extension, header + `], "description": "x"}`, `the body holds a top-level field the format does not define; .*`},
		{"another format version", migration.Extension, `{"formatVersion": {"$numberInt": "2"}, "provider": "github.com/stokaro/ptah-mongodb-plugin", "units": []}`, `the body names no format version this provider reads: .*`},
		{"a format version as int64", migration.Extension, `{"formatVersion": {"$numberLong": "1"}, "provider": "github.com/stokaro/ptah-mongodb-plugin", "units": []}`, `the body names no format version this provider reads: .*`},
		{"no format version", migration.Extension, `{"provider": "github.com/stokaro/ptah-mongodb-plugin", "units": []}`, `the body names no format version this provider reads: .*`},
		{"another provider", migration.Extension, `{"formatVersion": {"$numberInt": "1"}, "provider": "example.com/other", "units": []}`, `the body names another provider; .*`},
		{"units that are not an array", migration.Extension, `{"formatVersion": {"$numberInt": "1"}, "provider": "github.com/stokaro/ptah-mongodb-plugin", "units": {}}`, `the body holds its units as an array`},
		{"no units", migration.Extension, `{"formatVersion": {"$numberInt": "1"}, "provider": "github.com/stokaro/ptah-mongodb-plugin"}`, `the body holds its units as an array`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			request := &protocol.SplitMigrationRequest{Engine: "mongodb", Format: tc.format, Body: tc.body}
			result := migration.Split(providerID, request)
			c.Assert(provider.ValidateMigrationSplitReply(backend.Description(), request, result), qt.IsNil)
			c.Assert(result.GetUnits(), qt.HasLen, 0)
			c.Assert(result.GetRefusal().GetStart(), qt.Equals, uint32(0))
			c.Assert(int(result.GetRefusal().GetEnd()), qt.Equals, len(tc.body))
			c.Assert(result.GetRefusal().GetReason(), qt.Matches, tc.reason)
		})
	}
}

// A unit the format does not hold is refused, its range the unit's text.
// A native unit is read as Execute reads it, so a file whose unit Execute
// would refuse is refused whole, and the units before it never run.
func TestSplit_FailurePath_Unit(t *testing.T) {
	const good = `{"op": "insert", "collection": "users", "documents": [{"_id": "a"}]}`
	digest := model.Model(model.KindIndex, protocol.ValueInput_OPERATION).GetDefinitionSha256()
	tests := []struct {
		name   string
		unit   string
		reason string
	}{
		{"an unknown op", `{"op": "runCommand", "collection": "users"}`, `the unit's op is none of insert, update, delete, assert, backfill and native`},
		{"no op", `{"collection": "users"}`, `the unit's op is none of insert, update, delete, assert, backfill and native`},
		{"a unit that is not a document", `"assert"`, `a unit is a document`},
		{"an unknown field", `{"op": "delete", "collection": "users", "filter": {}, "upsert": true}`, `invalid document operation: a delete holds a field it does not take`},
		{"a repeated key in a unit", `{"op": "delete", "collection": "users", "collection": "other", "filter": {}}`, `a key repeats in one document`},
		{"a relaxed number in a unit", `{"op": "assert", "collection": "users", "filter": {}, "count": 1}`, `the text is not canonical Extended JSON v2: .*`},
		{"a relaxed date in a unit", `{"op": "delete", "collection": "users", "filter": {"at": {"$lt": {"$date": "2026-01-01T00:00:00Z"}}}}`, `the text is not canonical Extended JSON v2: .*`},
		{"server-side JavaScript", `{"op": "delete", "collection": "users", "filter": {"$where": "this.a == 1"}}`, `invalid document operation: .*\$where, \$function and \$accumulator are refused`},
		{"a protected collection", `{"op": "delete", "collection": "ptah.history", "filter": {}}`, `invalid document operation: the collection belongs to MongoDB or holds the provider's own state.*`},
		{"a native unit of a document operation", `{"op": "native", "kind": "ptah.run/mongodb/document-operation", "schemaVersion": {"$numberLong": "1"}, "payload": {}}`, `a document operation is written as its own op, not as a native unit`},
		{"a native unit without a kind", `{"op": "native", "schemaVersion": {"$numberLong": "1"}, "payload": {}}`, `a native unit names its kind`},
		{"a native unit of schema version 0", `{"op": "native", "kind": "ptah.run/mongodb/index", "schemaVersion": {"$numberLong": "0"}, "payload": {}}`, `a native unit names its schemaVersion, a whole number from 1`},
		{"a native unit without a payload", `{"op": "native", "kind": "ptah.run/mongodb/index", "schemaVersion": {"$numberLong": "1"}}`, `a native unit holds its payload as a document`},
		{"a native unit with an unknown field", `{"op": "native", "kind": "ptah.run/mongodb/index", "schemaVersion": {"$numberLong": "1"}, "payload": {}, "sql": "x"}`, `a native unit holds a field the format does not define`},
		{"an owner with an unknown field", `{"op": "native", "kind": "ptah.run/mongodb/index", "schemaVersion": {"$numberLong": "1"}, "owner": {"table": "x"}, "payload": {}}`, `a native unit's owner holds a field the format does not define`},
		{"a native unit with a context", `{"op": "native", "kind": "ptah.run/mongodb/index", "schemaVersion": {"$numberLong": "1"}, "context": {"database": "x"}, "payload": {}}`, `a native unit holds a field the format does not define`},
		{"required features that are not strings", `{"op": "native", "kind": "ptah.run/mongodb/index", "schemaVersion": {"$numberLong": "1"}, "requiredFeatures": [{"$numberInt": "1"}], "payload": {}}`, `requiredFeatures is an array of strings`},
		{"a native unit of no kind the provider plans", `{"op": "native", "kind": "ptah.run/mongodb/no-such-kind", "schemaVersion": {"$numberLong": "1"}, "payload": {"garbage": true}}`,
			`invalid MongoDB object reference: the reference names another engine than mongodb`},
		{"an owner of no kind the provider plans", indexUnit(`"owner": {"engine": "mongodb", "kind": "ptah.run/mongodb/no-such-kind", "name": "users"}`, digest, `{"garbage": true}`),
			`invalid MongoDB object reference: kind "ptah.run/mongodb/no-such-kind" is not a MongoDB object kind`},
		{"a payload that is not an operation", indexUnit(emailOwner, digest, `{"garbage": true}`), `invalid MongoDB payload: .*`},
		{"an operation of another model", indexUnit(emailOwner, strings.Repeat("ab", 32), createEmail), `invalid MongoDB payload: the value is not an operation of its owner's kind`},
		{"an operation of another layout", strings.Replace(indexUnit(emailOwner, digest, createEmail), `"1"`, `"2"`, 1),
			`invalid MongoDB payload: the operation is not in the layout and encoding of the provider's model`},
		{"an operation on another index than its owner", indexUnit(`"owner": {"engine": "mongodb", "kind": "ptah.run/mongodb/index", "path": ["users"], "name": "name_1"}`, digest, createEmail),
			`invalid MongoDB payload: the operation acts on another object than its owner`},
		{"an operation MongoDB would refuse", indexUnit(emailOwner, digest, `{"op": "createIndex", "collection": "users", "index": "email_1", "body": {"key": {}, "name": "email_1"}}`),
			`invalid MongoDB declaration: an index has a nonempty key pattern`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			body := header + "\n" + good + ",\n" + tc.unit + "\n]}"
			start := strings.Index(body, tc.unit)
			request := splitRequest(body)
			result := migration.Split(providerID, request)
			c.Assert(provider.ValidateMigrationSplitReply(backend.Description(), request, result), qt.IsNil)
			c.Assert(result.GetUnits(), qt.HasLen, 0)
			c.Assert(int(result.GetRefusal().GetStart()), qt.Equals, start)
			c.Assert(int(result.GetRefusal().GetEnd()), qt.Equals, start+len(tc.unit))
			c.Assert(result.GetRefusal().GetReason(), qt.Matches, tc.reason)
		})
	}
}

// emailOwner is the owner of an index email_1 on users, and createEmail an
// operation that creates it.
const (
	emailOwner  = `"owner": {"engine": "mongodb", "kind": "ptah.run/mongodb/index", "path": ["users"], "name": "email_1"}`
	createEmail = `{"op": "createIndex", "collection": "users", "index": "email_1", "body": {"key": {"email": {"$numberInt": "1"}}, "name": "email_1"}}`
)

// indexUnit is the text of a native index unit with owner, the model digest
// and payload.
func indexUnit(owner, digest, payload string) string {
	return `{"op": "native", "kind": "ptah.run/mongodb/index", "schemaVersion": {"$numberLong": "1"}, ` + owner +
		`, "definitionSha256": "` + digest + `", "payload": ` + payload + `}`
}

// operationUnit returns the unit of the operation text.
func operationUnit(c *qt.C, changeID, text string) *protocol.Unit {
	doc, err := codec.ParseCanonical([]byte(text), codec.Payload)
	c.Assert(err, qt.IsNil)
	operation, err := docop.Parse(doc)
	c.Assert(err, qt.IsNil)
	envelope, err := docop.Envelope(providerID, operation)
	c.Assert(err, qt.IsNil)
	return &protocol.Unit{ChangeId: changeID, Body: &protocol.Unit_Native{Native: envelope}}
}

// nativeUnit returns a native unit of another kind, as a plan renders one:
// an index creation whose partial filter holds a date and a decimal, which
// the file writes in their canonical Extended JSON form.
func nativeUnit(c *qt.C, changeID string, change func(*protocol.Envelope)) *protocol.Unit {
	payload, err := (model.Operation{Op: model.OpCreateIndex, Collection: "users", Index: "email_1", Body: indexSpec(c, "email_1", bson.D{
		{Key: "at", Value: bson.D{{Key: "$gt", Value: bson.DateTime(1767225600000)}}},
		{Key: "weight", Value: bson.D{{Key: "$gte", Value: bson.NewDecimal128(0, 1)}}},
	})}).Payload()
	c.Assert(err, qt.IsNil)
	subject := model.Subject{Kind: model.KindIndex, Database: "app", Collection: "users", Name: "email_1"}
	envelope := values.Envelope(providerID, protocol.ValueInput_OPERATION, subject.Kind, subject, payload)
	envelope.RequiredFeatures = []string{"units.execute"}
	change(envelope)
	return &protocol.Unit{ChangeId: changeID, Body: &protocol.Unit_Native{Native: envelope}}
}

// indexSpec is the specification of a unique index on email named name,
// over the documents filter matches.
func indexSpec(c *qt.C, name string, filter bson.D) bson.Raw {
	spec, err := bson.Marshal(bson.D{
		{Key: "key", Value: bson.D{{Key: "email", Value: int32(1)}}},
		{Key: "name", Value: name},
		{Key: "unique", Value: true},
		{Key: "partialFilterExpression", Value: filter},
	})
	c.Assert(err, qt.IsNil)
	return spec
}

func encodeRequest(direction protocol.EncodeMigrationRequest_Direction, units ...*protocol.Unit) *protocol.EncodeMigrationRequest {
	return &protocol.EncodeMigrationRequest{Engine: "mongodb", Format: migration.Extension, Direction: direction, Units: units}
}

// Encoded units split back equal and in order, as the SDK's round-trip law
// requires, in a body laid out the same way every time.
func TestEncode_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	request := encodeRequest(protocol.EncodeMigrationRequest_UP,
		operationUnit(c, "0", `{"op": "insert", "collection": "plans", "documents": [{"_id": "free"}]}`),
		nativeUnit(c, "1", func(*protocol.Envelope) {}),
		nativeUnit(c, "2", func(e *protocol.Envelope) { e.Owner.Database, e.RequiredFeatures = "", nil }),
		operationUnit(c, "3", `{"op": "backfill", "collection": "users", "filter": {"a": null}, "update": [{"$set": {"a": {"$numberInt": "1"}}}], "batchSize": {"$numberInt": "100"}, "converges": true}`),
	)
	body, refusal := migration.Encode(providerID, request.GetUnits())
	c.Assert(refusal, qt.IsNil)
	c.Assert(provider.ValidateEncodedMigration(backend.Description(), request, &protocol.EncodedMigration{Body: body}), qt.IsNil)
	result := split(c, body)
	c.Assert(provider.ValidateMigrationRoundTrip(request, result), qt.IsNil)
	again, _ := migration.Encode(providerID, request.GetUnits())
	c.Assert(again, qt.Equals, body)
	c.Assert(strings.Split(body, "\n")[:5], qt.DeepEquals, []string{
		"{",
		`  "formatVersion": {"$numberInt": "1"},`,
		`  "provider": "github.com/stokaro/ptah-mongodb-plugin",`,
		`  "units": [`,
		`    {"op":"insert","collection":"plans","documents":[{"_id":"free"}]},`,
	})
	c.Assert(result.GetUnits()[0].GetSource(), qt.Equals, `{"op":"insert","collection":"plans","documents":[{"_id":"free"}]}`)
}

// The units of the documented example encode to a body that splits back to
// them.
func TestEncode_HappyPath_DocsExample(t *testing.T) {
	c := testcheck.New(t)
	units := make([]*protocol.Unit, 0, 6)
	for i, unit := range split(c, docsExample(c)).GetUnits() {
		units = append(units, &protocol.Unit{ChangeId: string(rune('a' + i)), Body: &protocol.Unit_Native{Native: unit.GetNative()}})
	}
	request := encodeRequest(protocol.EncodeMigrationRequest_UP, units...)
	body, refusal := migration.Encode(providerID, units)
	c.Assert(refusal, qt.IsNil)
	c.Assert(provider.ValidateMigrationRoundTrip(request, split(c, body)), qt.IsNil)
	c.Assert(split(c, body).GetUnits()[3].GetNative(), qt.CmpEquals(protocmp.Transform()), units[3].GetNative())
}

// An empty file is the same body in both directions and splits into no
// unit.
func TestEncode_HappyPath_Empty(t *testing.T) {
	c := testcheck.New(t)
	up, refusal := migration.Encode(providerID, nil)
	c.Assert(refusal, qt.IsNil)
	c.Assert(up, qt.Equals, "{\n  \"formatVersion\": {\"$numberInt\": \"1\"},\n  \"provider\": \"github.com/stokaro/ptah-mongodb-plugin\",\n  \"units\": []\n}\n")
	c.Assert(provider.ValidateMigrationRoundTrip(encodeRequest(protocol.EncodeMigrationRequest_DOWN), split(c, up)), qt.IsNil)
}

// A unit the format cannot write back unchanged is refused by its change ID,
// and nothing is written.
func TestEncode_FailurePath(t *testing.T) {
	tests := []struct {
		name   string
		change func(*protocol.Envelope)
		reason string
	}{
		{"another provider", func(e *protocol.Envelope) { e.ProviderId = "example.com/other" }, `the unit belongs to another provider`},
		{"another encoding", func(e *protocol.Envelope) { e.Encoding = "json" }, `the unit's payload is not one BSON document`},
		{"a payload that is not a document", func(e *protocol.Envelope) { e.Payload = []byte("{}") }, `the unit's payload is not one BSON document the format holds`},
		{"a document operation in another form", func(e *protocol.Envelope) {
			e.Kind, e.Owner, e.RequiredFeatures = docop.Kind, docop.Owner("users"), nil
		}, `invalid document operation: the unit is not a document operation of this provider's model`},
		{"a database context", func(e *protocol.Envelope) {
			e.Context = &protocol.DatabaseContext{Database: "app", SourceDatabase: "app"}
		}, `the unit binds a database context, which the format does not write`},
		{"a schema version the reader refuses", func(e *protocol.Envelope) { e.SchemaVersion = 0 }, `the unit does not read back from the format: a native unit names its schemaVersion, a whole number from 1`},
		// Extended JSON writes every NaN as "NaN", which reads back as Go's
		// NaN; a payload holding another NaN would change on the way.
		{"a payload that changes on the way", func(e *protocol.Envelope) {
			filter := bsoncore.NewDocumentBuilder().AppendDouble("$gte", math.Float64frombits(0x7ff8000000000000)).Build()
			spec := bsoncore.NewDocumentBuilder().AppendDocument("key", bsoncore.NewDocumentBuilder().AppendInt32("email", 1).Build()).
				AppendString("name", "email_1").AppendDocument("partialFilterExpression", bsoncore.NewDocumentBuilder().AppendDocument("weight", filter).Build()).Build()
			e.Payload = bsoncore.NewDocumentBuilder().AppendString("op", "createIndex").AppendString("collection", "users").
				AppendString("index", "email_1").AppendDocument("body", spec).Build()
		}, `the unit does not read back unchanged from the format`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			units := []*protocol.Unit{operationUnit(c, "0", `{"op": "delete", "collection": "a", "filter": {}}`), nativeUnit(c, "1", tc.change)}
			body, refusal := migration.Encode(providerID, units)
			c.Assert(body, qt.Equals, "")
			c.Assert(refusal.GetChangeId(), qt.Equals, "1")
			c.Assert(refusal.GetReason(), qt.Matches, tc.reason)
		})
	}
}

// The format holds no SQL.
func TestEncode_FailurePath_SQL(t *testing.T) {
	c := testcheck.New(t)
	body, refusal := migration.Encode(providerID, []*protocol.Unit{{ChangeId: "0", Body: &protocol.Unit_Sql{Sql: "SELECT 1"}}})
	c.Assert(body, qt.Equals, "")
	c.Assert(refusal.GetChangeId(), qt.Equals, "0")
	c.Assert(refusal.GetReason(), qt.Equals, "the format holds native units; MongoDB runs no SQL")
}
