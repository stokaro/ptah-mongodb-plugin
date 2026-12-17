package backend_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// renderedChange is a change whose native operation is planned.
func renderedChange(c *qt.C, id string, operation model.Operation) *protocol.Change {
	c.Helper()
	subject := model.Subject{Kind: operation.Op.Kind(), Name: operation.Collection}
	if operation.Index != "" {
		subject = model.Subject{Kind: model.KindIndex, Collection: operation.Collection, Name: operation.Index}
	}
	envelope := values.Envelope(backend.ProviderID, protocol.ValueInput_OPERATION, subject.Kind, subject, payload(c, operation.Payload))
	value, err := values.Normalize(&protocol.ValueInput{Id: id, Representation: protocol.ValueInput_OPERATION, Value: envelope})
	c.Assert(err, qt.IsNil)
	return &protocol.Change{Id: id, Object: subject.Reference(), Operation: &protocol.Change_Native{Native: &protocol.NativeOperation{
		Value: value, Role: protocol.NativeOperation_STATEMENT,
	}}}
}

// The units a plan renders are written to a mongodb.json file as native
// units, one line each, and split back into the same units, as the SDK's
// round-trip law requires.
func TestEncodeMigration_RenderedUnits(t *testing.T) {
	c := testcheck.New(t)
	p := backend.New()
	rendered, err := p.Render(c.Context(), &protocol.RenderRequest{Engine: model.Engine, Changes: []*protocol.Change{
		renderedChange(c, "0.0 createCollection", model.Operation{Op: model.OpCreateCollection, Collection: "users",
			Body: ejson(c, `{"validator": {"email": {"$type": "string"}}}`)}),
		renderedChange(c, "1.0 createIndex", model.Operation{Op: model.OpCreateIndex, Collection: "users", Index: "email_1",
			Body: ejson(c, `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true}`), Expect: model.Expectation{Fresh: true}}),
	}})
	c.Assert(err, qt.IsNil)
	request := &protocol.EncodeMigrationRequest{Engine: model.Engine, Format: migration.Extension, Direction: protocol.EncodeMigrationRequest_UP, Units: rendered.GetUnits()}
	c.Assert(provider.ValidateEncodeMigrationRequest(backend.Description(), request), qt.IsNil)

	encoded, err := p.EncodeMigration(c.Context(), request)

	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateEncodedMigration(backend.Description(), request, encoded), qt.IsNil)
	c.Assert(encoded.GetBody(), qt.Equals, `{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op":"native","kind":"ptah.run/mongodb/collection","schemaVersion":{"$numberLong":"1"},"owner":{"engine":"mongodb","kind":"ptah.run/mongodb/collection","name":"users"},"definitionSha256":"21dc80817815a4368ae3d55943d6e63879a304c05c40cb02dda6f13b18f61718","payload":{"op":"createCollection","collection":"users","body":{"validator":{"email":{"$type":"string"}}}}},
    {"op":"native","kind":"ptah.run/mongodb/index","schemaVersion":{"$numberLong":"1"},"owner":{"engine":"mongodb","path":["users"],"kind":"ptah.run/mongodb/index","name":"email_1"},"definitionSha256":"df63ad39c378e560c1b0abbdd52092f3a3ccce30a8d898cd0cf6275ac30fbfa6","payload":{"op":"createIndex","collection":"users","index":"email_1","body":{"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true},"expect":{"fresh":true}}}
  ]
}
`)
	split, err := p.SplitMigration(c.Context(), &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: encoded.GetBody()})
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateMigrationRoundTrip(request, split), qt.IsNil)
	c.Assert(split.GetUnits()[1].GetNative(), qt.CmpEquals(protocmp.Transform()), rendered.GetUnits()[1].GetNative())
}
