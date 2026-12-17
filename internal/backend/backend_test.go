package backend_test

import (
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// The server offers exactly the services its description lists, and the
// description is one the SDK accepts from a host that requires inspection,
// rendering and execution: the default the conformance command requires.
func TestServer(t *testing.T) {
	c := testcheck.New(t)

	c.Assert(backend.Server().Validate(), qt.IsNil)
	c.Assert(provider.ValidateDescription(backend.Description(), []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature}), qt.IsNil)
	c.Assert(backend.Description().GetFeatures(), qt.DeepEquals, []string{
		provider.InspectFeature, provider.NormalizeValuesFeature, provider.CompareModelsFeature, provider.ErrorReasonsFeature,
		provider.RenderFeature, provider.ExecuteFeature, provider.ConvertValuesFeature, provider.PlanFeaturesFeature,
		provider.DecodeSourceFeature, provider.EncodeSourceFeature, provider.HCLSourceFeature, provider.HCLNumbersFeature, provider.PlanningPolicyFeature, provider.PlanningStatementStyleFeature,
		provider.PlanningObjectContextFeature, provider.DatabaseContextFeature,
		provider.TransactionsFeature, provider.HistoryFeature, provider.LocksFeature, provider.MigrationSplitFeature, provider.MigrationFormatFeature,
		provider.RenderFileUnitsFeature, provider.ReverseChangesFeature, provider.NotDescribedFeature,
	})
	c.Assert(backend.Description().GetEngines()[0].GetNotDescribedKinds(), qt.DeepEquals, []string{backend.SearchIndexKind})
	c.Assert(backend.Description().GetMinContract().GetMinor(), qt.Equals, uint32(9))
	c.Assert(backend.Description().GetEngines()[0].GetMigrationFormats()[0].GetExtension(), qt.Equals, "mongodb.json")
}

// MongoDB analyzes no SQL, so a host that requires sql.analyze refuses the
// provider.
func TestDescription_RefusedByAHostThatRequiresSQL(t *testing.T) {
	c := testcheck.New(t)

	err := provider.ValidateDescription(backend.Description(), []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature, provider.AnalyzeSQLFeature})

	c.Assert(err, qt.ErrorMatches, `.*required feature "sql.analyze" is unavailable.*`)
}

func payload(c *qt.C, encode func() ([]byte, error)) []byte {
	c.Helper()
	out, err := encode()
	c.Assert(err, qt.IsNil)
	return out
}

func ejson(c *qt.C, text string) bson.Raw {
	c.Helper()
	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)
	c.Assert(err, qt.IsNil)
	return doc
}

func snapshot(c *qt.C) inspect.Snapshot {
	c.Helper()
	users := model.Subject{Kind: model.KindCollection, Database: "app", Name: "users"}
	email := model.Subject{Kind: model.KindIndex, Database: "app", Collection: "users", Name: "email_1"}
	collection := model.Collection{Options: ejson(c, `{}`), Observed: &model.CollectionObservation{Type: "collection", UUID: make([]byte, 16)}}
	index := model.Index{Spec: ejson(c, `{"v":{"$numberInt":"2"},"key":{"email":{"$numberInt":"1"}},"name":"email_1"}`)}
	return inspect.Snapshot{
		Database: "app",
		Records: []inspect.Record{
			{Object: model.Object{Subject: users, Collection: &collection}, Payload: payload(c, collection.Payload)},
			{Object: model.Object{Subject: email, Index: &index}, Payload: payload(c, index.Payload)},
		},
		Unrepresentable: []inspect.Unrepresentable{{Subject: model.Subject{Kind: model.KindCollection, Database: "app", Name: "system.views"}, Reason: "owned by MongoDB"}},
		IndexesUnread:   []string{"secret"},
	}
}

// An inspection reply carries each object with complete coverage, each
// object it does not describe with its reason, and knowledge of the
// session's database alone; the host's normalization of the reply matches
// its coverage.
func TestSchema(t *testing.T) {
	c := testcheck.New(t)
	description := backend.Description()

	schema := backend.Schema(snapshot(c), nil)

	c.Assert(provider.ValidateSchema(schema), qt.IsNil)
	c.Assert(provider.ValidateModelCoverage(description, model.Engine, schema.GetCoverage()), qt.IsNil)
	c.Assert(schema.GetComplete(), qt.IsTrue)
	c.Assert(schema.GetNativeObjects(), qt.HasLen, 2)
	var states []string
	for _, subject := range schema.GetCoverage().GetSubjects() {
		states = append(states, subject.GetSubject().GetName()+" "+subject.GetKnowledge().GetState().String())
	}
	c.Assert(states, qt.DeepEquals, []string{"users COMPLETE", "email_1 COMPLETE", "system.views UNREPRESENTABLE"})
	// The indexes of a collection the server refused to list, and of one
	// the reply does not describe, are not known.
	var regions []string
	for _, region := range schema.GetCoverage().GetKinds()[2].GetRegions() {
		regions = append(regions, partSource(region.GetScope().GetPathPrefix())+" "+region.GetKnowledge().GetState().String())
	}
	c.Assert(regions, qt.DeepEquals, []string{" COMPLETE", "secret UNINSPECTED", "system.views UNINSPECTED"})

	request := &protocol.InspectRequest{SessionId: "s"}
	batch, err := provider.InspectionValues(description, request, schema)
	c.Assert(err, qt.IsNil)
	normalized, err := backend.New().NormalizeValues(c.Context(), batch)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateNormalizedInspection(description, request, schema, normalized), qt.IsNil)
}

// partSource joins the source spelling of a path.
func partSource(parts []*protocol.NamespaceComponent) string {
	var out []string
	for _, part := range parts {
		out = append(out, part.GetSource())
	}
	return strings.Join(out, ".")
}

// An inspection of a session that negotiated schema.not-described says that
// it does not describe the database's Search indexes, which the provider
// does not read; one that did not records nothing. The SDK accepts both.
func TestSchema_NotDescribed(t *testing.T) {
	all := backend.Description().GetEngines()[0].GetFeatures()
	without := slices.DeleteFunc(slices.Clone(all), func(feature string) bool { return feature == provider.NotDescribedFeature })
	for _, test := range []struct {
		name     string
		features []string
		want     []string
	}{
		{"negotiated", all, []string{"search_index  unsupported derived-from-target"}},
		{"not negotiated", without, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			schema := backend.Schema(snapshot(c), test.features)

			_, err := provider.InspectionValues(backend.Description(), &protocol.InspectRequest{SessionId: "s"}, schema)
			c.Assert(err, qt.IsNil)
			c.Assert(schema.GetTargetFeatures(), qt.DeepEquals, test.features)
			var got []string
			for _, limit := range schema.GetNotDescribed() {
				got = append(got, limit.GetKind()+" "+limit.GetName()+" "+limit.GetReason()+" "+limit.GetProvenance())
			}
			c.Assert(got, qt.DeepEquals, test.want)
		})
	}
}

// The provider's storage collections are reserved objects: a collection or
// view of their names is unrepresentable, their indexes are left
// uninspected, and none of them is a native object the host could drop.
func TestSchema_Reserved(t *testing.T) {
	c := testcheck.New(t)
	description := backend.Description()
	snapshot := inspect.Snapshot{Database: "app", Reserved: []inspect.Reserved{
		{Name: model.CheckpointCollection, Purpose: model.CheckpointStorage},
		{Name: model.HistoryCollection, Purpose: model.HistoryStorage},
		{Name: model.LockCollection, Purpose: model.LockStorage},
	}}

	schema := backend.Schema(snapshot, nil)

	c.Assert(provider.ValidateSchema(schema), qt.IsNil)
	c.Assert(provider.ValidateModelCoverage(description, model.Engine, schema.GetCoverage()), qt.IsNil)
	c.Assert(schema.GetNativeObjects(), qt.HasLen, 0)
	var reserved []string
	for _, object := range schema.GetReservedObjects() {
		reserved = append(reserved, object.GetObject().GetName()+" "+object.GetPurpose().String())
	}
	c.Assert(reserved, qt.DeepEquals, []string{"ptah.checkpoints HISTORY", "ptah.history HISTORY", "ptah.locks LOCK"})
	var states []string
	for _, subject := range schema.GetCoverage().GetSubjects() {
		states = append(states, subject.GetSubject().GetKind()+" "+subject.GetSubject().GetName()+" "+subject.GetKnowledge().GetState().String())
	}
	c.Assert(states, qt.HasLen, 6)
	c.Assert(states[2:4], qt.DeepEquals, []string{"ptah.run/mongodb/collection ptah.history UNREPRESENTABLE", "ptah.run/mongodb/view ptah.history UNREPRESENTABLE"})
	index := schema.GetCoverage().GetKinds()[2]
	c.Assert(index.GetRegions(), qt.HasLen, 4)
	c.Assert(index.GetRegions()[3].GetScope().GetPathPrefix()[0].GetSource(), qt.Equals, "ptah.locks")
	c.Assert(index.GetRegions()[3].GetKnowledge().GetState(), qt.Equals, protocol.ModelKnowledge_UNINSPECTED)

	request := &protocol.InspectRequest{SessionId: "s"}
	batch, err := provider.InspectionValues(description, request, schema)
	c.Assert(err, qt.IsNil)
	normalized, err := backend.New().NormalizeValues(c.Context(), batch)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateNormalizedInspection(description, request, schema, normalized), qt.IsNil)
}

// A backfill that stops between batches is reported UNKNOWN rather than
// PARTIAL. PARTIAL counts whole units: a reply of PARTIAL with no unit
// applied is malformed, and the SDK reads it as UNKNOWN without the reason.
func TestCheckExecution_PartialOfOneUnit(t *testing.T) {
	c := testcheck.New(t)

	err := provider.CheckExecution(1, &protocol.Execution{
		Outcome: protocol.Execution_PARTIAL, Diagnostic: &protocol.ProviderDiagnostic{Reason: "the call ended between batches after 2 batches"},
	})

	var failed *provider.ExecutionError
	c.Assert(err, qt.ErrorAs, &failed)
	c.Assert(*failed, qt.DeepEquals, provider.ExecutionError{Outcome: protocol.Execution_UNKNOWN})
}

// A refused listCollections leaves every kind uninspected in the database:
// the reply is no empty database.
func TestSchema_CollectionsUnread(t *testing.T) {
	c := testcheck.New(t)

	schema := backend.Schema(inspect.Snapshot{Database: "app", CollectionsUnread: true}, nil)

	c.Assert(provider.ValidateModelCoverage(backend.Description(), model.Engine, schema.GetCoverage()), qt.IsNil)
	c.Assert(schema.GetNativeObjects(), qt.HasLen, 0)
	for _, kind := range schema.GetCoverage().GetKinds() {
		c.Assert(kind.GetRegions()[0].GetKnowledge().GetState(), qt.Equals, protocol.ModelKnowledge_UNINSPECTED)
	}
}

func value(c *qt.C, id string, representation protocol.ValueInput_Representation, kind string, owner model.Subject, body []byte) *protocol.ValueInput {
	c.Helper()
	m := model.Model(kind, representation)
	return &protocol.ValueInput{Id: id, Representation: representation, Value: &protocol.Envelope{
		ProviderId: backend.ProviderID, Kind: kind, SchemaVersion: m.GetSchemaVersion(), Encoding: m.GetEncoding(),
		Owner: owner.Reference(), Payload: body, DefinitionSha256: m.GetDefinitionSha256(),
	}}
}

var users = model.Subject{Kind: model.KindCollection, Database: "app", Name: "users"}

func TestNormalizeValues_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	desired := model.Collection{Options: ejson(c, `{"validationLevel":"strict","validator":{}}`)}
	observed := model.Collection{Options: ejson(c, `{}`), Observed: &model.CollectionObservation{Type: "collection"}}
	change := model.Change{Action: model.ActionCreate, After: payload(c, desired.Payload)}
	request := &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{
		value(c, "desired", protocol.ValueInput_DESIRED, model.KindCollection, users, payload(c, desired.Payload)),
		value(c, "observed", protocol.ValueInput_OBSERVED, model.KindCollection, users, payload(c, observed.Payload)),
		value(c, "change", protocol.ValueInput_CHANGE, model.ChangeCollection, users, payload(c, change.Payload)),
	}}
	c.Assert(provider.ValidateValueInputs(backend.Description(), request), qt.IsNil)

	result, err := backend.New().NormalizeValues(c.Context(), request)

	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateNormalizedValues(backend.Description(), request, result), qt.IsNil)
	values := result.GetValues()
	c.Assert(string(values[0].GetCanonicalProjection()), qt.Equals, string(values[1].GetCanonicalProjection()))
	c.Assert(values[0].GetCanonicalFormat(), qt.Equals, "ptah.run/mongodb/collection/projection-v1")
	c.Assert(values[2].GetChangeSemantics().GetImpact(), qt.Equals, protocol.ChangeSemantics_ADDITIVE)
}

// A refusal names the value and the rule and quotes no value: the bytes of
// an invalid document are the driver's to describe, so its reason is fixed.
func TestNormalizeValues_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	observed := model.Collection{Options: ejson(c, `{}`), Observed: &model.CollectionObservation{Type: "collection"}}
	for _, test := range []struct {
		name   string
		input  *protocol.ValueInput
		reason string
	}{
		{
			"a desired value with an observation",
			value(c, "v", protocol.ValueInput_DESIRED, model.KindCollection, users, payload(c, observed.Payload)),
			"value 0: invalid MongoDB declaration: a desired collection carries no observation; its UUID is observed identity, never desired state",
		},
		{
			"bytes that are not BSON",
			value(c, "v", protocol.ValueInput_OBSERVED, model.KindCollection, users, []byte("not BSON at all")),
			"value 0: invalid MongoDB payload: invalid document",
		},
		{
			"an unknown validation level",
			value(c, "v", protocol.ValueInput_DESIRED, model.KindCollection, users,
				payload(c, model.Collection{Options: ejson(c, `{"validationLevel":"s3cret"}`)}.Payload)),
			`value 0: invalid MongoDB declaration: validationLevel is one of ["off" "strict" "moderate" "constraint"]`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			request := &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{test.input}}

			result, err := backend.New().NormalizeValues(c.Context(), request)

			c.Assert(status.Code(err), qt.Equals, codes.InvalidArgument)
			c.Assert(reason(c, err), qt.Equals, test.reason)
			c.Assert(result, qt.IsNil)
		})
	}
}

func reason(c *qt.C, err error) string {
	c.Helper()
	details := status.Convert(err).Details()
	c.Assert(details, qt.HasLen, 1)
	diagnostic, ok := details[0].(*protocol.ProviderDiagnostic)
	c.Assert(ok, qt.IsTrue)
	c.Assert(provider.ValidateDiagnostic(diagnostic), qt.IsNil)
	return diagnostic.GetReason()
}

// The comparison reply passes the SDK's checks of a reply to its request.
func TestCompareModels(t *testing.T) {
	c := testcheck.New(t)
	desired := model.Collection{Options: ejson(c, `{"validationLevel":"moderate"}`)}
	observed := model.Collection{Options: ejson(c, `{}`), Observed: &model.CollectionObservation{Type: "collection"}}
	complete := func(representation protocol.ValueInput_Representation) *protocol.ComparisonCoverage {
		var kinds []*protocol.ComparisonKindCoverage
		for _, kind := range model.ObjectKinds {
			kinds = append(kinds, &protocol.ComparisonKindCoverage{Model: model.Model(kind, representation), Sources: []*protocol.ComparisonKnowledgeSource{{
				Outside: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_COMPLETE},
			}}})
		}
		return &protocol.ComparisonCoverage{Kinds: kinds}
	}
	record := func(representation protocol.ValueInput_Representation, body []byte) *protocol.ComparisonRecord {
		input := value(c, "x", representation, model.KindCollection, users, body)
		return &protocol.ComparisonRecord{Subject: users.Identity(), Kind: model.KindCollection, Value: &protocol.NormalizedValue{
			Id: "x", Value: input.GetValue(), NormalizedOwner: users.Reference(), CanonicalFormat: model.ProjectionFormat(model.KindCollection),
			CanonicalProjection: []byte("{}"),
		}}
	}
	request := &protocol.CompareModelsRequest{
		Engine: model.Engine, ComparisonId: backend.ComparisonID, Kinds: model.ObjectKinds,
		Identifiers: &protocol.ComparisonIdentifiers{Rules: backend.Description().GetEngines()[0].GetIdentifiers()},
		Desired: &protocol.ComparisonState{Representation: protocol.ValueInput_DESIRED,
			Records: []*protocol.ComparisonRecord{record(protocol.ValueInput_DESIRED, payload(c, desired.Payload))}, Coverage: complete(protocol.ValueInput_DESIRED)},
		Current: &protocol.ComparisonState{Representation: protocol.ValueInput_OBSERVED,
			Records: []*protocol.ComparisonRecord{record(protocol.ValueInput_OBSERVED, payload(c, observed.Payload))}, Coverage: complete(protocol.ValueInput_OBSERVED)},
	}
	c.Assert(provider.ValidateComparisonRequest(backend.Description(), request), qt.IsNil)

	result, err := backend.New().CompareModels(c.Context(), request)

	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateComparedModels(backend.Description(), request, result), qt.IsNil)
	c.Assert(result.GetChanges(), qt.HasLen, 1)
	c.Assert(result.GetChanges()[0].GetKind(), qt.Equals, model.KindCollection)
}

func TestSessions_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name    string
		request *protocol.OpenRequest
		code    codes.Code
		reason  string
	}{
		{"another engine", &protocol.OpenRequest{Engine: "postgres", Address: "mongodb://localhost/app"}, codes.InvalidArgument, "the provider serves the mongodb engine alone"},
		{"no database", &protocol.OpenRequest{Engine: model.Engine, Address: "mongodb://user:s3cret@localhost/?authSource=app"}, codes.InvalidArgument,
			"the address names no database: write the target database as the URI path, as in mongodb://host:27017/app; authSource names the database that holds the credentials, not the target"},
		{"a database MongoDB owns", &protocol.OpenRequest{Engine: model.Engine, Address: "mongodb://user:s3cret@localhost/admin"}, codes.InvalidArgument,
			"the address targets a database MongoDB owns (admin, local or config)"},
		{"another scheme", &protocol.OpenRequest{Engine: model.Engine, Address: "postgres://user:s3cret@localhost/app"}, codes.InvalidArgument,
			"the address is not a mongodb:// or mongodb+srv:// URI"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			session, err := backend.New().Open(c.Context(), test.request)

			c.Assert(status.Code(err), qt.Equals, test.code)
			c.Assert(reason(c, err), qt.Equals, test.reason)
			c.Assert(session, qt.IsNil)
		})
	}
}

// Closing a session the provider does not hold does nothing; using one is
// refused as not found.
func TestSessions_Unknown(t *testing.T) {
	c := testcheck.New(t)
	p := backend.New()

	c.Assert(p.Close(c.Context(), &protocol.CloseRequest{SessionId: "missing"}), qt.IsNil)
	schema, err := p.Inspect(c.Context(), &protocol.InspectRequest{SessionId: "missing"})
	c.Assert(status.Code(err), qt.Equals, codes.NotFound)
	c.Assert(schema, qt.IsNil)
}
