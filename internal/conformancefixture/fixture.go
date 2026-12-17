// Package conformancefixture holds what the provider gives the SDK's
// conformance suite beyond the provider itself: the offline calls, each
// answered or refused, the changes the live part applies and reverts on a
// fresh database, and the units it must refuse. The integration tests run
// the suite with these values, and File writes them as the fixture file
// the release runs, so the two cannot disagree.
package conformancefixture

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"ptah.run/provider-sdk/conformance"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/hclsource"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// builder collects the first error of a sequence of steps, so that the
// calls read as a list.
type builder struct{ err error }

func (b *builder) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}

func (b *builder) document(text string) bson.Raw {
	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)
	b.fail(err)
	return doc
}

func (b *builder) payload(o interface{ Payload() ([]byte, error) }) []byte {
	out, err := o.Payload()
	b.fail(err)
	return out
}

// change is a change whose native operation is o, as the planner writes
// one.
func (b *builder) change(id string, o model.Operation) *protocol.Change {
	subject := model.Subject{Kind: o.Op.Kind(), Name: o.Collection}
	if o.Index != "" {
		subject = model.Subject{Kind: model.KindIndex, Collection: o.Collection, Name: o.Index}
	}
	value, err := values.Normalize(&protocol.ValueInput{Id: id, Representation: protocol.ValueInput_OPERATION,
		Value: values.Envelope(backend.ProviderID, protocol.ValueInput_OPERATION, subject.Kind, subject, b.payload(o))})
	b.fail(err)
	return &protocol.Change{Id: id, Object: subject.Reference(), Operation: &protocol.Change_Native{Native: &protocol.NativeOperation{
		Value: value, Role: protocol.NativeOperation_STATEMENT,
	}}}
}

// render renders operations, one change each.
func (b *builder) render(operations ...model.Operation) *protocol.RenderRequest {
	request := &protocol.RenderRequest{Engine: model.Engine}
	for _, o := range operations {
		request.Changes = append(request.Changes, b.change("0."+strconv.Itoa(len(request.Changes))+" "+string(o.Op), o))
	}
	return request
}

// File is a mongodb.json body holding units, each canonical Extended JSON.
func File(units ...string) string {
	return "{\"formatVersion\": {\"$numberInt\": \"1\"}, \"provider\": \"" + backend.ProviderID + "\", \"units\": [\n" + strings.Join(units, ",\n") + "\n]}"
}

// operation returns the native unit of a document operation, split from a
// file of that one unit.
func (b *builder) operation(text string) *protocol.Envelope {
	split := migration.Split(backend.ProviderID, &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: File(text)})
	if split.GetRefusal() != nil || len(split.GetUnits()) != 1 {
		b.fail(fmt.Errorf("the document operation %s does not split into one unit", text))
		return nil
	}
	return split.GetUnits()[0].GetNative()
}

// encode asks for a file of the units in direction.
func encode(direction protocol.EncodeMigrationRequest_Direction, units ...*protocol.Unit) *protocol.EncodeMigrationRequest {
	request := &protocol.EncodeMigrationRequest{Engine: model.Engine, Format: migration.Extension, Direction: direction, Description: "plans"}
	for i, unit := range units {
		unit.ChangeId = strconv.Itoa(i)
		request.Units = append(request.Units, unit)
	}
	return request
}

func native(envelope *protocol.Envelope) *protocol.Unit {
	return &protocol.Unit{Body: &protocol.Unit_Native{Native: envelope}}
}

// SourceFeatures are the features a host negotiates to read and write a
// provider's HCL blocks.
var SourceFeatures = []string{provider.DecodeSourceFeature, provider.EncodeSourceFeature, provider.HCLSourceFeature, provider.HCLNumbersFeature}

// decode is a decode request of one mongodb_collection block named users
// that holds the attribute key, with every part positioned on a line of
// its own as the host's reader does.
func decode(key, value string) *protocol.DecodeSourceRequest {
	span := func(line, column uint32) *protocol.SourceSpan {
		// Every line of the file the host wrote is 120 bytes long.
		offset := uint64(line-1)*120 + uint64(column-1)
		return &protocol.SourceSpan{
			Start: &protocol.SourcePosition{Line: line, Column: column, ByteOffset: offset},
			End:   &protocol.SourcePosition{Line: line, Column: column + 1, ByteOffset: offset + 1},
		}
	}
	block := &protocol.SourceBlock{Type: hclsource.CollectionBlock, Span: span(1, 1),
		Labels: []*protocol.SourceLabel{{Value: "users", Span: span(1, 20)}},
		Attributes: &protocol.SourceMapping{Entries: []*protocol.SourceEntry{{Key: key, KeySpan: span(2, 3),
			Value: &protocol.SourceValue{Value: &protocol.SourceValue_Text{Text: value}, Span: span(2, 30)}}}}}
	document := &protocol.SourceDocument{Id: "schema", Format: protocol.SourceDocument_HCL, File: "schema.hcl", ByteLength: 1 << 16}
	for _, kind := range model.ObjectKinds {
		document.Models = append(document.Models, model.Model(kind, protocol.ValueInput_DESIRED))
	}
	for _, claim := range hclsource.Claims() {
		if claim.GetType() == hclsource.CollectionBlock {
			document.Fragments = append(document.Fragments, &protocol.SourceFragment{Id: "users", Selector: claim.GetSelector(), HclBlock: claim,
				Span: block.GetSpan(), Content: &protocol.SourceFragment_Block{Block: block}})
		}
	}
	return &protocol.DecodeSourceRequest{Engine: model.Engine, TargetFeatures: SourceFeatures, Documents: []*protocol.SourceDocument{document}}
}

// Calls are the offline calls of the suite: a value normalization, a
// rendering, a decoded HCL block, files encoded and split in the
// provider's migration format, a reversal, and a refusal of each.
func Calls() ([]conformance.Call, error) {
	var b builder
	users := model.Subject{Kind: model.KindCollection, Database: "app", Name: "users"}
	desired := b.payload(model.Collection{Options: b.document(`{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"moderate"}`)})
	create := model.Operation{Op: model.OpCreateCollection, Collection: "users", Body: b.document(`{"validationLevel":"moderate"}`)}
	// The _id index is never dropped: Render refuses the operation, which a
	// planner of this provider never writes. The payload is written past
	// the operation's own check, which would refuse it.
	idSpec := b.document(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`)
	dropID := b.change("0.0 dropIndex", model.Operation{Op: model.OpDropIndex, Collection: "users", Index: "x_1", Expect: model.Expectation{Index: idSpec}})
	refused := b.payload(model.Operation{Op: model.OpDropIndex, Collection: "users", Index: model.IDIndexName, Expect: model.Expectation{Index: idSpec}})
	if b.err == nil {
		dropID.Object.Name = model.IDIndexName
		dropID.GetNative().GetValue().GetValue().Owner.Name = model.IDIndexName
		dropID.GetNative().GetValue().GetValue().Payload = refused
		dropID.GetNative().GetValue().NormalizedOwner.Name = model.IDIndexName
	}
	// A plan's createIndex, as Render hands it to the host for its file.
	planned := b.change("1.0 createIndex", model.Operation{Op: model.OpCreateIndex, Collection: "users", Index: "email_1",
		Body: b.document(`{"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true}`)}).GetNative().GetValue().GetValue()
	// A plan's change of an existing collection and drop of one of its
	// indexes, bound to the collection's UUID as a plan for schema apply
	// binds them. The FILE form writes them without it; the encoder refuses
	// them as the ANY form writes them.
	uuid := []byte("conformance-uuid")
	options := b.document(`{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"moderate"}`)
	emailSpec := b.document(`{"key":{"email":{"$numberInt":"1"}},"name":"email_1"}`)
	bound := b.render(
		model.Operation{Op: model.OpModifyCollection, Collection: "users", Body: b.document(`{"validationLevel":"strict"}`),
			Expect: model.Expectation{UUID: uuid, Options: options}},
		model.Operation{Op: model.OpDropIndex, Collection: "users", Index: "email_1", Expect: model.Expectation{UUID: uuid, Index: emailSpec}},
	)
	boundUnits := make([]*protocol.Unit, 0, len(bound.GetChanges()))
	for _, change := range bound.GetChanges() {
		boundUnits = append(boundUnits, native(change.GetNative().GetValue().GetValue()))
	}
	// An operation bound by the UUID alone checks nothing once the UUID is
	// gone, so it has no FILE form.
	uuidAlone := b.render(model.Operation{Op: model.OpModifyCollection, Collection: "users", Body: b.document(`{"validationLevel":"strict"}`),
		Expect: model.Expectation{UUID: uuid}})
	uuidAlone.Form = protocol.RenderRequest_FILE
	insert := b.operation(`{"op": "insert", "collection": "plans", "documents": [{"_id": "free", "seats": {"$numberInt": "1"}}]}`)
	backfill := b.operation(`{"op": "backfill", "collection": "users", "filter": {"plan": {"$exists": false}}, "update": {"$set": {"plan": "free"}}, ` +
		`"batchSize": {"$numberInt": "500"}, "timeBudget": "10m", "converges": true}`)
	remove := b.operation(`{"op": "delete", "collection": "plans", "filter": {"_id": "free"}}`)
	created, err := values.Normalize(&protocol.ValueInput{Id: "users", Representation: protocol.ValueInput_CHANGE,
		Value: values.Envelope(backend.ProviderID, protocol.ValueInput_CHANGE, model.ChangeKind(model.KindCollection), users.Local(),
			b.payload(model.Change{Action: model.ActionCreate, After: desired}))})
	b.fail(err)
	reversal := &protocol.ReverseChangesRequest{Engine: model.Engine, ReversalId: backend.ReversalID,
		Identifiers:    &protocol.ComparisonIdentifiers{Rules: backend.Description().GetEngines()[0].GetIdentifiers()},
		TargetFeatures: []string{provider.ReverseChangesFeature},
		Changes:        []*protocol.PlanningChange{{Subject: users.Local().Identity(), Value: created}},
	}
	if b.err != nil {
		return nil, b.err
	}
	return []conformance.Call{
		{Name: "normalize", Request: &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{{
			Id: "users", Representation: protocol.ValueInput_DESIRED, Value: values.Envelope(backend.ProviderID, protocol.ValueInput_DESIRED, model.KindCollection, users, desired),
		}}}},
		{Name: "normalize-refused", Refused: true, Request: &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{{
			Id: "users", Representation: protocol.ValueInput_DESIRED, Value: values.Envelope(backend.ProviderID, protocol.ValueInput_DESIRED, model.KindCollection, users, []byte("not BSON")),
		}}}},
		{Name: "normalize-operation", Request: &protocol.NormalizeValuesRequest{Engine: model.Engine, Values: []*protocol.ValueInput{{
			Id: "backfill", Representation: protocol.ValueInput_OPERATION, Value: backfill,
		}}}},
		{Name: "render", Request: &protocol.RenderRequest{Engine: model.Engine, Changes: []*protocol.Change{b.change("0.0 createCollection", create)}}},
		{Name: "render-refused", Refused: true, Request: &protocol.RenderRequest{Engine: model.Engine, Changes: []*protocol.Change{dropID}}},
		// The suite renders this call again in the FILE form, then encodes
		// and splits the units that form writes.
		{Name: "render-bound", Request: bound},
		// The reply refuses the change by name with NO_FILE_FORM.
		{Name: "render-file-refused", Request: uuidAlone},
		{Name: "decode", Request: decode("validator", `{"$jsonSchema": {"required": ["email"]}}`)},
		{Name: "decode-refused", Refused: true, Request: decode("validator", `{"a": 1, "a": 2}`)},
		{Name: "reverse", Request: reversal},
		{Name: "encode-up", Request: encode(protocol.EncodeMigrationRequest_UP, native(insert), native(planned), native(backfill))},
		{Name: "encode-down", Request: encode(protocol.EncodeMigrationRequest_DOWN, native(remove))},
		// Units bound to a collection's UUID have no place in a file: the
		// reply refuses the first and names it.
		{Name: "encode-uuid-bound", Request: encode(protocol.EncodeMigrationRequest_UP, boundUnits...)},
		// A SQL unit has no place in the format: the reply refuses it.
		{Name: "encode-sql", Request: encode(protocol.EncodeMigrationRequest_UP, &protocol.Unit{Body: &protocol.Unit_Sql{Sql: "SELECT 1"}})},
		{Name: "split", Request: &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: File(
			`{"op": "assert", "collection": "plans", "filter": {}, "expect": "absent"}`,
			`{"op": "insert", "collection": "plans", "documents": [{"_id": "free"}]}`,
		)}},
		// Relaxed Extended JSON does not say which type the author meant:
		// the reply refuses the unit.
		{Name: "split-relaxed", Request: &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: File(
			`{"op": "insert", "collection": "plans", "documents": [{"_id": "free", "seats": 1}]}`,
		)}},
		// A file holds no command the provider does not model: the reply
		// refuses the unit.
		{Name: "split-unknown-op", Request: &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: File(
			`{"op": "runCommand", "collection": "plans", "command": {"drop": "plans"}}`,
		)}},
	}, nil
}

// view is the definition of a view the refused units expect: it reads a
// collection that need not exist.
const view = `{"viewOn":"conformance_base","pipeline":[{"$match":{"active":true}}]}`

// Changes are the changes the live part of the release's suite applies and
// reverts on a fresh database. A change carries no collection UUID, which
// only a database the suite has read can supply: the drop expects the
// collection by its options, as a generated file does. The change is a
// collection rather than a view, because dropping a database's last view
// leaves the system.views collection behind, and the database then reads
// differently from before the change.
func Changes() ([]conformance.Change, error) {
	var b builder
	options := b.document(`{"validator":{"$jsonSchema":{"required":["active"]}},"validationLevel":"moderate"}`)
	changes := []conformance.Change{{
		Name:   "collection",
		Apply:  conformance.Step{Render: b.render(model.Operation{Op: model.OpCreateCollection, Collection: "conformance_collection", Body: options})},
		Revert: conformance.Step{Render: b.render(model.Operation{Op: model.OpDropCollection, Collection: "conformance_collection", Expect: model.Expectation{Options: options}})},
	}}
	return changes, b.err
}

// Refused are units the server refuses on a fresh database: a view drop
// whose view is not there, and an insert into a collection that is not
// there.
func Refused(ctx context.Context) ([]*protocol.Unit, error) {
	var b builder
	drop := b.render(model.Operation{Op: model.OpDropView, Collection: "absent_view", Expect: model.Expectation{View: b.document(view)}})
	insert := b.operation(`{"op": "insert", "collection": "absent", "documents": [{}]}`)
	if b.err != nil {
		return nil, b.err
	}
	rendered, err := backend.New().Render(ctx, drop)
	if err != nil {
		return nil, err
	}
	return append(rendered.GetUnits(), &protocol.Unit{ChangeId: "1", Body: &protocol.Unit_Native{Native: insert}}), nil
}
