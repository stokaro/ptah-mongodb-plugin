package backend_test

import (
	"fmt"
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
			Body: ejson(c, `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true}`)}),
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
    {"op":"native","kind":"ptah.run/mongodb/collection","schemaVersion":{"$numberLong":"1"},"owner":{"engine":"mongodb","kind":"ptah.run/mongodb/collection","name":"users"},"definitionSha256":"43e00bd6ac376fb17a9daa8058517b6314f3091296f7561423f4feb14b3bf94d","payload":{"op":"createCollection","collection":"users","body":{"validator":{"email":{"$type":"string"}}}}},
    {"op":"native","kind":"ptah.run/mongodb/index","schemaVersion":{"$numberLong":"1"},"owner":{"engine":"mongodb","path":["users"],"kind":"ptah.run/mongodb/index","name":"email_1"},"definitionSha256":"1397c6ec335ba964eeb722561ac62a8851fd0d6b69e2505d713486dffa127484","payload":{"op":"createIndex","collection":"users","index":"email_1","body":{"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true}}}
  ]
}
`)
	split, err := p.SplitMigration(c.Context(), &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: encoded.GetBody()})
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateMigrationRoundTrip(request, split), qt.IsNil)
	c.Assert(split.GetUnits()[1].GetNative(), qt.CmpEquals(protocmp.Transform()), rendered.GetUnits()[1].GetNative())
}

// boundOperations are planned operations that expect the UUID of the
// collection the plan read and the definition of what they change.
func boundOperations(c *qt.C) []model.Operation {
	c.Helper()
	uuid := []byte("0123456789abcdef")
	return []model.Operation{
		{Op: model.OpModifyCollection, Collection: "users", Body: ejson(c, `{"validationAction": "warn"}`),
			Expect: model.Expectation{UUID: uuid, Options: ejson(c, `{"validator": {"email": {"$type": "string"}}}`)}},
		{Op: model.OpDropIndex, Collection: "users", Index: "email_1",
			Expect: model.Expectation{UUID: uuid, Index: ejson(c, `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1"}`)}},
	}
}

// A file holds the units Render writes in the FILE form: each operation
// without the UUID of the collection the plan read, with the definition it
// expects. The encoder writes them unchanged, and the split returns them,
// as the SDK's round-trip law requires.
func TestEncodeMigration_FileUnits(t *testing.T) {
	c := testcheck.New(t)
	planned := boundOperations(c)
	request := encodeRequest(c, protocol.RenderRequest_FILE, planned...)

	encoded, err := backend.New().EncodeMigration(c.Context(), request)

	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateEncodedMigration(backend.Description(), request, encoded), qt.IsNil)
	c.Assert(encoded.GetBody(), qt.Not(qt.Contains), `"uuid"`)
	split, err := backend.New().SplitMigration(c.Context(), &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: encoded.GetBody()})
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateMigrationRoundTrip(request, split), qt.IsNil)
	c.Assert(splitOperations(c, encoded.GetBody()), qt.DeepEquals, []model.Operation{planned[0].Portable(), planned[1].Portable()})
}

// A unit that expects a collection's UUID is bound to the database the plan
// read. The encoder refuses it and names it, rather than write it without
// the UUID: the split would then differ from the unit it was given.
func TestEncodeMigration_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	request := encodeRequest(c, protocol.RenderRequest_ANY, boundOperations(c)...)

	encoded, err := backend.New().EncodeMigration(c.Context(), request)

	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateEncodedMigration(backend.Description(), request, encoded), qt.IsNil)
	c.Assert(encoded.GetBody(), qt.Equals, "")
	c.Assert(encoded.GetRefusal().GetChangeId(), qt.Equals, "0.0 modifyCollection")
	c.Assert(encoded.GetRefusal().GetReason(), qt.Equals, "the operation expects the UUID of a collection of the database the plan read, "+
		"and a migration file binds no collection; Ptah writes a file from the units Render returns in the FILE form")
}

// encodeRequest renders operations in form as the units of an up file.
func encodeRequest(c *qt.C, form protocol.RenderRequest_Form, operations ...model.Operation) *protocol.EncodeMigrationRequest {
	c.Helper()
	changes := make([]*protocol.Change, 0, len(operations))
	for i, operation := range operations {
		changes = append(changes, renderedChange(c, fmt.Sprintf("%d.0 %s", i, operation.Op), operation))
	}
	render := &protocol.RenderRequest{Engine: model.Engine, Form: form, Changes: changes}
	c.Assert(provider.ValidateRenderRequest(backend.Description(), render), qt.IsNil)
	rendered, err := backend.New().Render(c.Context(), render)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateRender(render, rendered), qt.IsNil)
	request := &protocol.EncodeMigrationRequest{Engine: model.Engine, Format: migration.Extension, Direction: protocol.EncodeMigrationRequest_UP, Units: rendered.GetUnits()}
	c.Assert(provider.ValidateEncodeMigrationRequest(backend.Description(), request), qt.IsNil)
	return request
}

// splitOperations splits a body and decodes the operation of each unit.
func splitOperations(c *qt.C, body string) []model.Operation {
	c.Helper()
	split, err := backend.New().SplitMigration(c.Context(), &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: body})
	c.Assert(err, qt.IsNil)
	var out []model.Operation
	for _, unit := range split.GetUnits() {
		subject, err := model.ParseReference(unit.GetNative().GetOwner())
		c.Assert(err, qt.IsNil)
		operation, err := model.DecodeOperation(subject.Kind, unit.GetNative().GetPayload())
		c.Assert(err, qt.IsNil)
		out = append(out, operation)
	}
	return out
}
