package plan_test

import (
	"fmt"
	"slices"
	"strings"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/plan"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

const database = "app"

// object is one object of a test side: kind, collection (for an index),
// name, and the options or specification as canonical Extended JSON. An
// observed collection carries a UUID unless noUUID is set. A declared
// object may be declared absent, and a declared collection may own all its
// indexes or name the collection it is renamed from.
type object struct {
	kind, collection, name, doc string
	noUUID, absent, allIndexes  bool
	renamedFrom                 string
}

// gone declares o absent.
func gone(o object) object {
	o.absent = true
	return o
}

func collection(name, options string) object {
	return object{kind: model.KindCollection, name: name, doc: options}
}
func view(name, options string) object { return object{kind: model.KindView, name: name, doc: options} }
func index(collection, name, spec string) object {
	return object{kind: model.KindIndex, collection: collection, name: name, doc: spec}
}

// uuidOf is the UUID the test server reports for a collection.
func uuidOf(name string) []byte {
	uuid := make([]byte, 16)
	copy(uuid, name)
	return uuid
}

// normalized builds the value the host sends for o: a declared object with
// no database, an observed one owned by the database it was read in.
func normalized(c *qt.C, o object, representation protocol.ValueInput_Representation) *protocol.NormalizedValue {
	c.Helper()
	observed := representation == protocol.ValueInput_OBSERVED
	doc, err := codec.ParseCanonical([]byte(o.doc), codec.Authored)
	c.Assert(err, qt.IsNil, qt.Commentf("%s", o.doc))
	var payload []byte
	switch o.kind {
	case model.KindCollection:
		collection := model.Collection{Options: doc, AllIndexes: o.allIndexes, RenamedFrom: o.renamedFrom}
		if observed {
			collection.Observed = &model.CollectionObservation{Type: "collection"}
			if !o.noUUID {
				collection.Observed.UUID = uuidOf(o.name)
			}
		}
		payload, err = collection.Payload()
	case model.KindView:
		payload, err = model.View{Options: doc}.Payload()
	default:
		payload, err = model.Index{Spec: doc}.Payload()
	}
	c.Assert(err, qt.IsNil)
	subject := model.Subject{Kind: o.kind, Collection: o.collection, Name: o.name}
	if observed {
		subject.Database = database
	}
	value, err := values.Normalize(&protocol.ValueInput{Id: subject.String(), Representation: representation,
		Value: values.Envelope(backend.ProviderID, representation, o.kind, subject, payload)})
	c.Assert(err, qt.IsNil)
	return value
}

// state is one side, read whole in the database.
func state(c *qt.C, objects []object, representation protocol.ValueInput_Representation) *protocol.ComparisonState {
	c.Helper()
	s := &protocol.ComparisonState{Representation: representation, Coverage: &protocol.ComparisonCoverage{}}
	for _, kind := range model.ObjectKinds {
		s.Coverage.Kinds = append(s.Coverage.Kinds, &protocol.ComparisonKindCoverage{
			Model: model.Model(kind, representation),
			Sources: []*protocol.ComparisonKnowledgeSource{{
				Outside: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_UNINSPECTED, Reason: "outside the database"},
				Regions: []*protocol.ComparisonRegion{{
					Scope:     &protocol.ComparisonNamespace{Database: &protocol.ComparisonPart{Source: database, Normalized: database}},
					Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_COMPLETE},
				}},
			}},
		})
	}
	for _, o := range objects {
		subject := model.Subject{Kind: o.kind, Collection: o.collection, Name: o.name}
		if o.absent {
			s.Coverage.Subjects = append(s.Coverage.Subjects, &protocol.ComparisonSubjectCoverage{
				Kind: o.kind, Subject: subject.Identity(), Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_ABSENT},
			})
			continue
		}
		s.Records = append(s.Records, &protocol.ComparisonRecord{Kind: o.kind, Subject: subject.Identity(), Value: normalized(c, o, representation)})
	}
	slices.SortFunc(s.Records, func(a, b *protocol.ComparisonRecord) int {
		return provider.CompareIdentities(a.GetSubject(), b.GetSubject())
	})
	return s
}

// request compares desired with current, as the host does, and builds the
// planning request for the changes, with both sides as captured objects.
func request(c *qt.C, desired, current []object) *protocol.PlanFeaturesRequest {
	c.Helper()
	desiredState, currentState := state(c, desired, protocol.ValueInput_DESIRED), state(c, current, protocol.ValueInput_OBSERVED)
	identifiers := &protocol.ComparisonIdentifiers{Rules: backend.Description().GetEngines()[0].GetIdentifiers()}
	compared, err := compare.Comparer{ProviderID: backend.ProviderID}.Compare(&protocol.CompareModelsRequest{
		Engine: model.Engine, ComparisonId: backend.ComparisonID, Kinds: model.ObjectKinds, DatabasePath: database,
		Identifiers: identifiers, Desired: desiredState, Current: currentState,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(compared.GetUndecided(), qt.HasLen, 0)
	req := &protocol.PlanFeaturesRequest{
		Engine: model.Engine, PlanningId: backend.PlanningID, TargetFeatures: []string{provider.PlanningObjectContextFeature}, Identifiers: identifiers,
		DatabasePath: database, DesiredObjects: desiredState, CurrentObjects: currentState, ContextKinds: model.ObjectKinds,
	}
	for _, change := range compared.GetChanges() {
		req.Changes = append(req.Changes, &protocol.PlanningChange{Subject: change.GetSubject(), Value: change.GetValue()})
		req.ChangedSubjects = append(req.ChangedSubjects, change.GetSubject())
	}
	slices.SortFunc(req.ChangedSubjects, provider.CompareIdentities)
	c.Assert(provider.ValidatePlanningRequest(backend.Description(), req), qt.IsNil)
	return req
}

// planned plans the changes between desired and current and checks the
// reply against the SDK's rules.
func planned(c *qt.C, desired, current []object) *protocol.PlannedFeatures {
	c.Helper()
	req := request(c, desired, current)
	result, err := plan.Planner{ProviderID: backend.ProviderID}.Plan(req)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidatePlannedFeatures(backend.Description(), req, result), qt.IsNil)
	return result
}

// steps renders each step as "name target impact body [preconditions]",
// the body in relaxed Extended JSON.
func steps(c *qt.C, result *protocol.PlannedFeatures) []string {
	c.Helper()
	var out []string
	for _, contribution := range result.GetContributions() {
		for _, step := range contribution.GetSteps() {
			value := step.GetOperation().GetValue()
			subject, err := model.ParseReference(value.GetValue().GetOwner())
			c.Assert(err, qt.IsNil)
			operation, err := model.DecodeOperation(subject.Kind, value.GetValue().GetPayload())
			c.Assert(err, qt.IsNil)
			c.Assert(value.GetId(), qt.Equals, step.GetId().GetName())
			c.Assert(step.GetMetadata().GetImpact(), qt.Equals, value.GetOperationSemantics().GetImpact())
			target := operation.Collection
			if operation.To != "" {
				target += "->" + operation.To
			}
			if operation.Index != "" {
				target += "." + operation.Index
			}
			line := fmt.Sprintf("%s %s %s", step.GetId().GetName(), target, step.GetMetadata().GetImpact())
			if operation.Body != nil {
				text, err := bson.MarshalExtJSON(operation.Body, false, false)
				c.Assert(err, qt.IsNil)
				line += " " + string(text)
			}
			if expect := expectation(operation); expect != "" {
				line += " [" + expect + "]"
			}
			out = append(out, line)
		}
	}
	return out
}

func expectation(o model.Operation) string {
	var parts []string
	if o.Expect.UUID != nil {
		parts = append(parts, "uuid")
	}
	if o.Expect.Options != nil {
		parts = append(parts, "options")
	}
	if o.Expect.View != nil {
		parts = append(parts, "view")
	}
	if o.Expect.Index != nil {
		parts = append(parts, "index")
	}
	if o.Expect.Server != "" {
		parts = append(parts, "server "+o.Expect.Server)
	}
	if o.Gap {
		parts = append(parts, "gap")
	}
	return strings.Join(parts, " ")
}

// stepExpectations renders the definition each step expects as "number
// options {...}" or "number index {...}".
func stepExpectations(c *qt.C, result *protocol.PlannedFeatures) []string {
	c.Helper()
	var out []string
	for _, contribution := range result.GetContributions() {
		for _, step := range contribution.GetSteps() {
			value := step.GetOperation().GetValue().GetValue()
			subject, err := model.ParseReference(value.GetOwner())
			c.Assert(err, qt.IsNil)
			operation, err := model.DecodeOperation(subject.Kind, value.GetPayload())
			c.Assert(err, qt.IsNil)
			number, _, _ := strings.Cut(step.GetId().GetName(), " ")
			for _, expected := range []struct {
				label string
				doc   bson.Raw
			}{{"options", operation.Expect.Options}, {"index", operation.Expect.Index}} {
				if expected.doc != nil {
					out = append(out, number+" "+expected.label+" "+relaxed(expected.doc))
				}
			}
		}
	}
	return out
}

// relaxed writes a document as relaxed Extended JSON.
func relaxed(doc bson.Raw) string {
	text, err := bson.MarshalExtJSON(doc, false, false)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(text)
}

// dependencies renders each dependency as "before -> after".
func dependencies(result *protocol.PlannedFeatures) []string {
	var out []string
	for _, contribution := range result.GetContributions() {
		for _, dependency := range contribution.GetDependencies() {
			out = append(out, dependency.GetBefore().GetName()+" -> "+dependency.GetAfter().GetName())
		}
	}
	slices.Sort(out)
	return out
}

// effects renders each step's effects as "name: ACTION subject, ...".
func effects(result *protocol.PlannedFeatures) []string {
	var out []string
	for _, contribution := range result.GetContributions() {
		for _, step := range contribution.GetSteps() {
			var parts []string
			for _, effect := range step.GetMetadata().GetEffects() {
				parts = append(parts, effect.GetAction().String()+" "+identityLabel(effect.GetSubject()))
			}
			out = append(out, step.GetId().GetName()+": "+strings.Join(parts, ", "))
		}
	}
	return out
}

func identityLabel(identity *protocol.ComparisonIdentity) string {
	label := identity.GetName().GetNormalized()
	for _, part := range slices.Backward(identity.GetPath()) {
		label = part.GetNormalized() + "." + label
	}
	return label
}

// receipts renders the change receipts as "subject: strategy (steps)".
func receipts(result *protocol.PlannedFeatures) []string { return receiptLines(result.GetChanges()) }

// objectReceipts renders the receipts of the captured objects as receipts
// renders those of the changes.
func objectReceipts(result *protocol.PlannedFeatures) []string {
	return receiptLines(result.GetObjects())
}

func receiptLines(list []*protocol.PlanningReceipt) []string {
	var out []string
	for _, receipt := range list {
		var names []string
		for _, step := range receipt.GetSteps() {
			names = append(names, step.GetName())
		}
		out = append(out, fmt.Sprintf("%s: %s (%s)", identityLabel(receipt.GetSubject()), receipt.GetStrategy(), strings.Join(names, ", ")))
	}
	return out
}

// refusals renders the diagnostics as "CODE change: message".
func refusals(result *protocol.PlannedFeatures) []string {
	var out []string
	for _, diagnostic := range result.GetDiagnostics() {
		out = append(out, fmt.Sprintf("%s %d: %s", diagnostic.GetCode(), diagnostic.GetChange(), diagnostic.GetMessage()))
	}
	return out
}
