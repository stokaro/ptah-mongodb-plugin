package backend_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// The database an address targets is its URI path, read without connecting
// or resolving a name, and it is the database declared objects bind to.
func TestResolveDatabaseContext_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, address, want string
	}{
		{"a host and a database", "mongodb://user:s3cret@db.example.com:27017/app?authSource=admin", "app"},
		{"a seed list", "mongodb://a.example.com,b.example.com/shop?replicaSet=rs0", "shop"},
		{"a DNS seed list, not resolved", "mongodb+srv://user:s3cret@cluster.example.invalid/orders?retryWrites=true", "orders"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			request := &protocol.DatabaseContextRequest{Engine: model.Engine, Address: test.address}

			result, err := backend.New().ResolveDatabaseContext(c.Context(), request)

			c.Assert(err, qt.IsNil)
			c.Assert(result, qt.CmpEquals(protocmp.Transform()), &protocol.DatabaseContext{Database: test.want, SourceDatabase: test.want})
		})
	}
}

func TestResolveDatabaseContext_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, engine, address, reason string
	}{
		{"another engine", "postgres", "mongodb://localhost/app", "the provider serves the mongodb engine alone"},
		{"no database", model.Engine, "mongodb://user:s3cret@localhost/?authSource=app",
			"the address names no database: write the target database as the URI path, as in mongodb://host:27017/app; authSource names the database that holds the credentials, not the target"},
		{"a database MongoDB owns", model.Engine, "mongodb://user:s3cret@localhost/config", "the address targets a database MongoDB owns (admin, local or config)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			result, err := backend.New().ResolveDatabaseContext(c.Context(), &protocol.DatabaseContextRequest{Engine: test.engine, Address: test.address})

			c.Assert(status.Code(err), qt.Equals, codes.InvalidArgument)
			c.Assert(reason(c, err), qt.Equals, test.reason)
			c.Assert(result, qt.IsNil)
		})
	}
}

// operationValue is a normalized operation value, as a plan step carries it.
func operationValue(c *qt.C, providerID string, operation model.Operation) *protocol.NormalizedValue {
	c.Helper()
	subject := model.Subject{Kind: operation.Op.Kind(), Name: operation.Collection}
	envelope := values.Envelope(providerID, protocol.ValueInput_OPERATION, subject.Kind, subject, payload(c, operation.Payload))
	normalized, err := values.Normalize(&protocol.ValueInput{Id: "0.0 createCollection", Representation: protocol.ValueInput_OPERATION, Value: envelope})
	c.Assert(err, qt.IsNil)
	return normalized
}

// A planned operation renders as a native unit holding the operation's
// envelope, which Execute reads back.
func TestRender(t *testing.T) {
	c := testcheck.New(t)
	planned := operationValue(c, backend.ProviderID, model.Operation{Op: model.OpCreateCollection, Collection: "users", Body: ejson(c, `{}`)})
	request := &protocol.RenderRequest{Engine: model.Engine, Changes: []*protocol.Change{{Id: "0.0 createCollection", Object: (model.Subject{Kind: model.KindCollection, Name: "users"}).Reference(), Operation: &protocol.Change_Native{Native: &protocol.NativeOperation{Value: planned, Role: protocol.NativeOperation_STATEMENT}}}}}
	c.Assert(provider.ValidateRenderRequest(backend.Description(), request), qt.IsNil)

	result, err := backend.New().Render(c.Context(), request)

	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateRenderedBatch(backend.Description(), request, result), qt.IsNil)
	c.Assert(result.GetUnits(), qt.HasLen, 1)
	c.Assert(result.GetUnits()[0].GetNative(), qt.CmpEquals(protocmp.Transform()), planned.GetValue())
}

// Render and Execute refuse a unit that is not one of this provider's
// operations, before any session is touched.
func TestRender_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	foreign := operationValue(c, "example.org/other", model.Operation{Op: model.OpCreateCollection, Collection: "users", Body: ejson(c, `{}`)})

	result, err := backend.New().Render(c.Context(), &protocol.RenderRequest{Engine: model.Engine,
		Changes: []*protocol.Change{{Id: "0.0 createCollection", Object: (model.Subject{Kind: model.KindCollection, Name: "users"}).Reference(), Operation: &protocol.Change_Native{Native: &protocol.NativeOperation{Value: foreign, Role: protocol.NativeOperation_STATEMENT}}}}})

	c.Assert(status.Code(err), qt.Equals, codes.InvalidArgument)
	c.Assert(reason(c, err), qt.Equals, "change 0: invalid MongoDB payload: the unit belongs to another provider")
	c.Assert(result, qt.IsNil)
}

// A planned operation bound by its UUID alone has no precondition a file
// can carry, so its FILE form is refused by name with NO_FILE_FORM rather
// than written as a unit that checks nothing.
func TestRender_FileFormFailurePath(t *testing.T) {
	c := testcheck.New(t)
	request := &protocol.RenderRequest{Engine: model.Engine, Form: protocol.RenderRequest_FILE, Changes: []*protocol.Change{
		renderedChange(c, "0.0 createCollection", model.Operation{Op: model.OpCreateCollection, Collection: "logs", Body: ejson(c, `{}`)}),
		renderedChange(c, "1.0 modifyCollection", model.Operation{Op: model.OpModifyCollection, Collection: "users", Body: ejson(c, `{"validationAction": "warn"}`),
			Expect: model.Expectation{UUID: []byte("0123456789abcdef")}}),
	}}
	c.Assert(provider.ValidateRenderRequest(backend.Description(), request), qt.IsNil)

	result, err := backend.New().Render(c.Context(), request)

	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateRender(request, result), qt.IsNil)
	c.Assert(result.GetUnits(), qt.HasLen, 0)
	c.Assert(result.GetRefusal().GetChangeId(), qt.Equals, "1.0 modifyCollection")
	c.Assert(result.GetRefusal().GetReason(), qt.Equals, protocol.RenderRefusal_NO_FILE_FORM)
	c.Assert(result.GetRefusal().GetMessage(), qt.Equals, "the operation binds to one collection by its UUID alone and states no definition "+
		"a migration file can check")
}

// An export converts observed values to desired ones, and nothing else.
func TestConvertValues_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	declared := model.Subject{Kind: model.KindCollection, Name: "users"}
	normalized, err := values.Normalize(value(c, "x", protocol.ValueInput_DESIRED, model.KindCollection, declared, payload(c, model.Collection{Options: ejson(c, `{}`)}.Payload)))
	c.Assert(err, qt.IsNil)

	result, err := backend.New().ConvertValues(c.Context(), &protocol.ConvertValuesRequest{
		Engine: model.Engine, From: protocol.ValueInput_DESIRED, To: protocol.ValueInput_OBSERVED, Values: []*protocol.NormalizedValue{normalized},
	})

	c.Assert(status.Code(err), qt.Equals, codes.InvalidArgument)
	c.Assert(reason(c, err), qt.Matches, `value 0: .*converts observed values to desired ones only.*`)
	c.Assert(result, qt.IsNil)
}
