//go:build integration

package integration_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"ptah.run/provider-sdk/conformance"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	providerruntime "ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/hclsource"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// requires is what a host requires of every provider by default:
// inspection, rendering and execution.
var requires = []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature}

// operationEnvelope returns the native unit of a document operation, split
// from a file of that one unit.
func operationEnvelope(c *qt.C, text string) *protocol.Envelope {
	c.Helper()
	split := migration.Split(backend.ProviderID, &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: file(text)})
	c.Assert(split.GetRefusal(), qt.IsNil)
	c.Assert(split.GetUnits(), qt.HasLen, 1)
	return split.GetUnits()[0].GetNative()
}

// encodeRequest asks for a file of the units in direction.
func encodeRequest(direction protocol.EncodeMigrationRequest_Direction, units ...*protocol.Unit) *protocol.EncodeMigrationRequest {
	request := &protocol.EncodeMigrationRequest{Engine: model.Engine, Format: migration.Extension, Direction: direction, Description: "plans"}
	for i, unit := range units {
		unit.ChangeId = strconv.Itoa(i)
		request.Units = append(request.Units, unit)
	}
	return request
}

func nativeUnit(native *protocol.Envelope) *protocol.Unit {
	return &protocol.Unit{Body: &protocol.Unit_Native{Native: native}}
}

// conformanceConfig is the offline configuration of the suite: a value
// normalization, a rendering, a decoded HCL block, files encoded and split
// in the provider's migration format, refusals of each, and an unreachable
// address whose password is the suite's canary.
func conformanceConfig(c *qt.C) conformance.Config {
	c.Helper()
	binary, digest := providerBinary(c)
	users := model.Subject{Kind: model.KindCollection, Database: "app", Name: "users"}
	desired := declaration{kind: model.KindCollection, name: "users", doc: `{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"moderate"}`}
	create := model.Operation{Op: model.OpCreateCollection, Collection: "users", Body: ejson(c, `{"validationLevel":"moderate"}`)}
	// The _id index is never dropped: Render refuses the operation, which a
	// planner of this provider never writes.
	dropID := operationChange(c, "0.0 dropIndex", model.Operation{Op: model.OpDropIndex, Collection: "users", Index: "x_1",
		Expect: model.Expectation{UUID: make([]byte, 16), Index: ejson(c, `{"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`)}})
	refused, err := model.Operation{Op: model.OpDropIndex, Collection: "users", Index: model.IDIndexName,
		Expect: model.Expectation{UUID: make([]byte, 16), Index: ejson(c, `{"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`)}}.Payload()
	c.Assert(err, qt.IsNil)
	dropID.Object.Name = model.IDIndexName
	dropID.GetNative().GetValue().GetValue().Owner.Name = model.IDIndexName
	dropID.GetNative().GetValue().GetValue().Payload = refused
	dropID.GetNative().GetValue().NormalizedOwner.Name = model.IDIndexName
	// A plan's createIndex, as Render hands it to the host for its file.
	planned := operationChange(c, "1.0 createIndex", model.Operation{Op: model.OpCreateIndex, Collection: "users", Index: "email_1",
		Body: ejson(c, `{"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true}`)}).GetNative().GetValue().GetValue()
	insert := operationEnvelope(c, `{"op": "insert", "collection": "plans", "documents": [{"_id": "free", "seats": {"$numberInt": "1"}}]}`)
	backfill := operationEnvelope(c, `{"op": "backfill", "collection": "users", "filter": {"plan": {"$exists": false}}, "update": {"$set": {"plan": "free"}}, `+
		`"batchSize": {"$numberInt": "500"}, "timeBudget": "10m", "converges": true}`)
	remove := operationEnvelope(c, `{"op": "delete", "collection": "plans", "filter": {"_id": "free"}}`)
	sql := &protocol.Unit{Body: &protocol.Unit_Sql{Sql: "SELECT 1"}}
	return conformance.Config{
		Target:            conformance.Executable(binary, digest),
		ProviderID:        backend.ProviderID,
		RequiredFeatures:  requires,
		CredentialAddress: "mongodb://conformance:" + conformance.Canary + "@127.0.0.1:1/conformance?serverSelectionTimeoutMS=500",
		Calls: []conformance.Call{
			{Name: "normalize", Request: &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{{
				Id: "users", Representation: protocol.ValueInput_DESIRED, Value: envelope(model.KindCollection, protocol.ValueInput_DESIRED, users.Reference(), desired.payload(c)),
			}}}},
			{Name: "normalize-refused", Refused: true, Request: &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{{
				Id: "users", Representation: protocol.ValueInput_DESIRED, Value: envelope(model.KindCollection, protocol.ValueInput_DESIRED, users.Reference(), []byte("not BSON")),
			}}}},
			{Name: "render", Request: &protocol.RenderRequest{Engine: model.Engine, Changes: []*protocol.Change{operationChange(c, "0.0 createCollection", create)}}},
			{Name: "render-refused", Refused: true, Request: &protocol.RenderRequest{Engine: model.Engine, Changes: []*protocol.Change{dropID}}},
			{Name: "decode", Request: decodeRequest(c, text("validator", `{"$jsonSchema": {"required": ["email"]}}`))},
			{Name: "decode-refused", Refused: true, Request: decodeRequest(c, text("validator", `{"a": 1, "a": 2}`))},
			{Name: "normalize-operation", Request: &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{{
				Id: "backfill", Representation: protocol.ValueInput_OPERATION, Value: backfill,
			}}}},
			{Name: "encode-up", Request: encodeRequest(protocol.EncodeMigrationRequest_UP, nativeUnit(insert), nativeUnit(planned), nativeUnit(backfill))},
			{Name: "encode-down", Request: encodeRequest(protocol.EncodeMigrationRequest_DOWN, nativeUnit(remove))},
			// A SQL unit has no place in the format: the reply refuses it.
			{Name: "encode-sql", Request: encodeRequest(protocol.EncodeMigrationRequest_UP, sql)},
			{Name: "split", Request: &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: file(
				`{"op": "assert", "collection": "plans", "filter": {}, "expect": "absent"}`,
				`{"op": "insert", "collection": "plans", "documents": [{"_id": "free"}]}`,
			)}},
			// Relaxed Extended JSON does not say which type the author meant:
			// the reply refuses the unit.
			{Name: "split-relaxed", Request: &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: file(
				`{"op": "insert", "collection": "plans", "documents": [{"_id": "free", "seats": 1}]}`,
			)}},
		},
	}
}

// The provider passes the SDK's conformance suite with no database: the
// handshake, the description and its negotiation, every RPC the description
// offers or does not, offline calls under every host profile, and what its
// refusals say.
func TestConformanceOfflineSubprocess(t *testing.T) {
	c := testcheck.New(t)

	report, err := conformance.Check(c.Context(), conformanceConfig(c))

	c.Assert(err, qt.IsNil)
	c.Assert(report.Err(), qt.IsNil)
	c.Assert(report.Provider.ID, qt.Equals, backend.ProviderID)
}

// An address the provider cannot reach is refused with a reason that names
// the failure and quotes no part of the address.
func TestOpenRefusedOfflineSubprocess(t *testing.T) {
	for _, test := range []struct {
		name, address, want string
	}{
		{"no server", "mongodb://user:s3cret-pass@127.0.0.1:1/app?serverSelectionTimeoutMS=500", "provider open session failed (Unavailable): the MongoDB server did not answer in time"},
		{"an SRV name that does not resolve", "mongodb+srv://user:s3cret-pass@cluster.example.invalid/app",
			"provider open session failed (Unavailable): the SRV record of the address could not be resolved"},
		{"no database", "mongodb://user:s3cret-pass@127.0.0.1:1/?authSource=app",
			"provider open session failed (InvalidArgument): the address names no database: write the target database as the URI path, " +
				"as in mongodb://host:27017/app; authSource names the database that holds the credentials, not the target"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			client := startProvider(c)
			ctx, cancel := context.WithTimeout(c.Context(), time.Minute)
			defer cancel()

			session, err := client.Open(ctx, &protocol.OpenRequest{Engine: model.Engine, Address: test.address})

			c.Assert(err, qt.IsNotNil)
			c.Assert(err.Error(), qt.Equals, test.want)
			c.Assert(session, qt.IsNil)
		})
	}
}

// The provider refuses the handshake of a host that requires sql.analyze,
// which a MongoDB provider does not offer, before any session.
func TestHostRequiringSQLRefusesOfflineSubprocess(t *testing.T) {
	c := testcheck.New(t)
	binary, digest := providerBinary(c)

	client, err := providerruntime.Start(c.Context(), providerruntime.Options{
		Executable: binary, SHA256: digest, ProviderID: backend.ProviderID,
		RequiredFeatures: []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature, provider.AnalyzeSQLFeature},
	})

	c.Assert(err, qt.ErrorMatches, `provider negotiate failed \(FailedPrecondition\)`)
	c.Assert(client, qt.IsNil)
}

// operationChange is a change whose native operation is o, as the planner
// writes one.
func operationChange(c *qt.C, id string, o model.Operation) *protocol.Change {
	c.Helper()
	subject := model.Subject{Kind: o.Op.Kind(), Name: o.Collection}
	if o.Index != "" {
		subject = model.Subject{Kind: model.KindIndex, Collection: o.Collection, Name: o.Index}
	}
	payload, err := o.Payload()
	c.Assert(err, qt.IsNil)
	value, err := values.Normalize(&protocol.ValueInput{Id: id, Representation: protocol.ValueInput_OPERATION,
		Value: values.Envelope(backend.ProviderID, protocol.ValueInput_OPERATION, subject.Kind, subject, payload)})
	c.Assert(err, qt.IsNil)
	return &protocol.Change{Id: id, Object: subject.Reference(), Operation: &protocol.Change_Native{Native: &protocol.NativeOperation{Value: value, Role: protocol.NativeOperation_STATEMENT}}}
}

func text(key, value string) *protocol.SourceEntry {
	return &protocol.SourceEntry{Key: key, Value: &protocol.SourceValue{Value: &protocol.SourceValue_Text{Text: value}}}
}

// decodeRequest is a decode request of one mongodb_collection block named
// users that holds entries.
func decodeRequest(c *qt.C, entries ...*protocol.SourceEntry) *protocol.DecodeSourceRequest {
	c.Helper()
	block := &protocol.SourceBlock{Type: hclsource.CollectionBlock, Labels: []*protocol.SourceLabel{{Value: "users"}}, Attributes: &protocol.SourceMapping{Entries: entries}}
	line := uint32(1)
	positioned(block, &line)
	document := &protocol.SourceDocument{Id: "schema", Format: protocol.SourceDocument_HCL, File: "schema.hcl", ByteLength: 1 << 16}
	for _, kind := range model.ObjectKinds {
		document.Models = append(document.Models, model.Model(kind, protocol.ValueInput_DESIRED))
	}
	for _, claim := range hclsource.Claims() {
		if claim.GetType() == hclsource.CollectionBlock {
			document.Fragments = append(document.Fragments, &protocol.SourceFragment{Id: "users", Selector: claim.GetSelector(), HclBlock: claim, Span: block.GetSpan(),
				Content: &protocol.SourceFragment_Block{Block: block}})
		}
	}
	return &protocol.DecodeSourceRequest{Engine: model.Engine, TargetFeatures: sourceFeatures, Documents: []*protocol.SourceDocument{document}}
}
