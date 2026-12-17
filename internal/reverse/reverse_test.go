package reverse_test

import (
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/reverse"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

const database = "app"

// object is one object of a test side: kind, collection (for an index),
// name, and the options or specification as canonical Extended JSON, as
// the server reports it and as a declaration states it. A declared object
// may be declared absent, and a declared collection may name the
// collection it is renamed from.
type object struct {
	kind, collection, name, doc string
	absent                      bool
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

func (o object) subject() model.Subject {
	return model.Subject{Kind: o.kind, Collection: o.collection, Name: o.name}
}

// normalized builds the value the host sends for o: a declared object with
// no database, an observed one owned by the database it was read in, with
// the UUID the server reports for a collection.
func normalized(c *qt.C, o object, representation protocol.ValueInput_Representation) *protocol.NormalizedValue {
	c.Helper()
	observed := representation == protocol.ValueInput_OBSERVED
	doc, err := codec.ParseCanonical([]byte(o.doc), codec.Authored)
	c.Assert(err, qt.IsNil, qt.Commentf("%s", o.doc))
	var payload []byte
	switch o.kind {
	case model.KindCollection:
		collection := model.Collection{Options: doc, RenamedFrom: o.renamedFrom}
		if observed {
			collection.Observed = &model.CollectionObservation{Type: "collection", UUID: []byte("0123456789abcdef")}
		}
		payload, err = collection.Payload()
	case model.KindView:
		payload, err = model.View{Options: doc}.Payload()
	default:
		payload, err = model.Index{Spec: doc}.Payload()
	}
	c.Assert(err, qt.IsNil)
	subject := o.subject()
	if observed {
		subject.Database = database
	}
	value, err := values.Normalize(&protocol.ValueInput{Id: subject.String(), Representation: representation,
		Value: values.Envelope(backend.ProviderID, representation, o.kind, subject, payload)})
	c.Assert(err, qt.IsNil)
	return value
}

// record is a captured object with its value.
type record struct {
	subject *protocol.ComparisonIdentity
	value   *protocol.NormalizedValue
}

// records builds the captured objects of one side. An object declared
// absent has no record.
func records(c *qt.C, objects []object, representation protocol.ValueInput_Representation) []record {
	c.Helper()
	out := make([]record, 0, len(objects))
	for _, o := range objects {
		if !o.absent {
			out = append(out, record{subject: o.subject().Identity(), value: normalized(c, o, representation)})
		}
	}
	return out
}

// absentCoverage states that the objects declared absent hold no value.
func absentCoverage(objects []object) []*protocol.ComparisonSubjectCoverage {
	var out []*protocol.ComparisonSubjectCoverage
	for _, o := range objects {
		if o.absent {
			out = append(out, &protocol.ComparisonSubjectCoverage{Kind: o.kind, Subject: o.subject().Identity(),
				Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_ABSENT}})
		}
	}
	return out
}

// state is one side, read whole in the database.
func state(list []record, representation protocol.ValueInput_Representation) *protocol.ComparisonState {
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
	for _, r := range list {
		s.Records = append(s.Records, &protocol.ComparisonRecord{Kind: r.value.GetValue().GetKind(), Subject: r.subject, Value: r.value})
	}
	slices.SortFunc(s.Records, func(a, b *protocol.ComparisonRecord) int {
		return provider.CompareIdentities(a.GetSubject(), b.GetSubject())
	})
	return s
}

var identifiers = &protocol.ComparisonIdentifiers{Rules: backend.Description().GetEngines()[0].GetIdentifiers()}

// changes compares a declaration with what the server holds, as the host
// does, and returns the changes.
func changes(c *qt.C, desired []object, current []record) []*protocol.ComparedChange {
	c.Helper()
	declared := state(records(c, desired, protocol.ValueInput_DESIRED), protocol.ValueInput_DESIRED)
	declared.Coverage.Subjects = absentCoverage(desired)
	compared, err := compare.Comparer{ProviderID: backend.ProviderID}.Compare(&protocol.CompareModelsRequest{
		Engine: model.Engine, ComparisonId: backend.ComparisonID, Kinds: model.ObjectKinds, DatabasePath: database, Identifiers: identifiers,
		Desired: declared, Current: state(current, protocol.ValueInput_OBSERVED),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(compared.GetUndecided(), qt.HasLen, 0)
	return compared.GetChanges()
}

// planning returns compared changes as the host hands them on.
func planning(list []*protocol.ComparedChange) []*protocol.PlanningChange {
	out := make([]*protocol.PlanningChange, 0, len(list))
	for _, change := range list {
		out = append(out, &protocol.PlanningChange{Subject: change.GetSubject(), Value: change.GetValue()})
	}
	return out
}

// undoing returns the reverse changes that run a statement as changes of
// their own.
func undoing(list []*protocol.ReversedChange) []*protocol.PlanningChange {
	var out []*protocol.PlanningChange
	for _, change := range list {
		if change.GetValue() != nil {
			out = append(out, &protocol.PlanningChange{Subject: change.GetSubject(), Value: change.GetValue()})
		}
	}
	return out
}

// reversed reverses forward changes through the provider and checks the
// request and the reply against the SDK's rules.
func reversed(c *qt.C, forward []*protocol.PlanningChange) []*protocol.ReversedChange {
	c.Helper()
	request := &protocol.ReverseChangesRequest{Engine: model.Engine, ReversalId: backend.ReversalID, Identifiers: identifiers,
		TargetFeatures: []string{provider.ReverseChangesFeature}, Changes: forward}
	c.Assert(provider.ValidateReverseChangesRequest(backend.Description(), request), qt.IsNil)
	result, err := reverse.Reverser{ProviderID: backend.ProviderID}.Reverse(request)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateReversedChanges(backend.Description(), request, result), qt.IsNil)
	return result.GetChanges()
}

// left is the state the forward changes leave: the start, with each
// forward state in place of its subject's object.
func left(start []record, reverses []*protocol.ReversedChange) []record {
	var out []record
	for _, r := range start {
		if !slices.ContainsFunc(reverses, func(reversed *protocol.ReversedChange) bool {
			return provider.CompareIdentities(reversed.GetSubject(), r.subject) == 0
		}) {
			out = append(out, r)
		}
	}
	for _, reversed := range reverses {
		for _, forward := range reversed.GetForwardState() {
			if forward.GetValue() != nil {
				out = append(out, record{subject: reversed.GetSubject(), value: forward.GetValue()})
			}
		}
	}
	return out
}

// declaring is the declaration of start that a comparison with what target
// leaves reverses: start, and every object target declares that start
// lacks, declared absent.
func declaring(start, target []object) []object {
	out := slices.Clone(start)
	for _, o := range target {
		if !o.absent && !slices.ContainsFunc(start, func(s object) bool { return s.subject() == o.subject() }) {
			out = append(out, gone(o))
		}
	}
	return out
}

// label names a subject as the model's errors do.
func label(identity *protocol.ComparisonIdentity) string {
	subject, err := model.ParseIdentity(identity)
	if err != nil {
		return err.Error()
	}
	return subject.String()
}

// lines renders each change as "subject: canonical projection".
func lines(subjects []*protocol.ComparisonIdentity, list []*protocol.NormalizedValue) []string {
	out := make([]string, 0, len(list))
	for i, value := range list {
		if value != nil {
			out = append(out, label(subjects[i])+": "+string(value.GetCanonicalProjection()))
		}
	}
	return out
}

func comparedLines(list []*protocol.ComparedChange) []string {
	subjects, changeValues := make([]*protocol.ComparisonIdentity, 0, len(list)), make([]*protocol.NormalizedValue, 0, len(list))
	for _, change := range list {
		subjects, changeValues = append(subjects, change.GetSubject()), append(changeValues, change.GetValue())
	}
	return lines(subjects, changeValues)
}

func reversedLines(list []*protocol.ReversedChange) []string {
	subjects, changeValues := make([]*protocol.ComparisonIdentity, 0, len(list)), make([]*protocol.NormalizedValue, 0, len(list))
	for _, change := range list {
		subjects, changeValues = append(subjects, change.GetSubject()), append(changeValues, change.GetValue())
	}
	return lines(subjects, changeValues)
}

// summaries renders each reverse as "subject: strategy [limitations]".
func summaries(list []*protocol.ReversedChange) []string {
	out := make([]string, 0, len(list))
	for _, change := range list {
		line := label(change.GetSubject()) + ": " + change.GetStrategy()
		for _, limitation := range change.GetLimitations() {
			line += " [" + limitation + "]"
		}
		out = append(out, line)
	}
	return out
}

// The reverse of every change kind is a round trip: the state each reverse
// names as the one its forward change leaves is the declaration the
// forward changes apply, the reverse changes are what a comparison of the
// starting point, declared, with that state returns, and the state the
// reverse changes leave compares equal to the starting point.
func TestReverse_RoundTrip(t *testing.T) {
	const (
		validator = `{"validator": {"$jsonSchema": {"required": ["email"]}}}`
		emailSpec = `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1"}`
		adults    = `{"viewOn": "users", "pipeline": [{"$match": {"age": {"$gte": {"$numberInt": "18"}}}}]}`
	)
	for _, test := range []struct {
		name          string
		start, target []object
		want          []string
	}{
		{
			name:   "a collection, its index and a view created",
			target: []object{collection("users", validator), index("users", "email_1", emailSpec), view("adults", adults)},
			want: []string{
				`collection "users": drop the collection the forward change creates`,
				`view "adults": drop the view the forward change creates`,
				`index "email_1" on collection "users": drop the index the forward change creates`,
			},
		},
		{
			name:   "a collection with its index, and a view, dropped",
			start:  []object{collection("users", validator), index("users", "email_1", emailSpec), view("adults", adults)},
			target: []object{gone(collection("users", "")), gone(index("users", "email_1", "")), gone(view("adults", ""))},
			want: []string{
				`collection "users": create the collection the forward change drops, from its definition ` +
					"[documents the forward change removes are not restored; the rollback restores definitions only]",
				`view "adults": create the view the forward change drops, from its definition`,
				`index "email_1" on collection "users": create the index the forward change drops, from its definition`,
			},
		},
		{
			name:   "a validator, its level and its action changed",
			start:  []object{collection("users", validator)},
			target: []object{collection("users", `{"validator": {"$jsonSchema": {"required": ["email", "name"]}}, "validationLevel": "moderate", "validationAction": "warn"}`)},
			want:   []string{`collection "users": change the collection back in place`},
		},
		{
			name:   "the constraint level reached, and left again",
			start:  []object{collection("users", `{"validator": {"$jsonSchema": {"required": ["email"]}}, "validationLevel": "moderate"}`)},
			target: []object{collection("users", `{"validator": {"$jsonSchema": {"required": ["email", "name"]}}, "validationLevel": "constraint"}`)},
			want:   []string{`collection "users": change the collection back in place`},
		},
		{
			name:   "the constraint level left, and reached again",
			start:  []object{collection("users", `{"validator": {"$jsonSchema": {"required": ["email"]}}, "validationLevel": "constraint"}`)},
			target: []object{collection("users", validator)},
			want:   []string{`collection "users": change the collection back in place`},
		},
		{
			name:   "a capped limit raised",
			start:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "8192"}, "max": {"$numberLong": "50"}}`)},
			target: []object{collection("log", `{"capped": true, "size": {"$numberLong": "16384"}, "max": {"$numberLong": "50"}}`)},
			want:   []string{`collection "log": change the collection back in place`},
		},
		{
			name:   "a capped limit lowered",
			start:  []object{collection("log", `{"capped": true, "size": {"$numberLong": "16384"}, "max": {"$numberLong": "50"}}`)},
			target: []object{collection("log", `{"capped": true, "size": {"$numberLong": "8192"}, "max": {"$numberLong": "50"}}`)},
			want: []string{`collection "log": change the collection back in place ` +
				"[documents the forward change removes are not restored; the rollback restores definitions only]"},
		},
		{
			name:   "a view's pipeline changed",
			start:  []object{collection("users", `{}`), view("adults", adults)},
			target: []object{collection("users", `{}`), view("adults", `{"viewOn": "users", "pipeline": []}`)},
			want:   []string{`view "adults": change the view back in place`},
		},
		{
			name:   "an index hidden and given a TTL",
			start:  []object{collection("users", `{}`), index("users", "email_1", emailSpec)},
			target: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "hidden": true, "expireAfterSeconds": {"$numberInt": "60"}}`)},
			want: []string{`index "email_1" on collection "users": drop the index and create it again with the specification the forward change found ` +
				"[documents the forward change removes are not restored; the rollback restores definitions only]"},
		},
		{
			name:   "an index made unique",
			start:  []object{collection("users", `{}`), index("users", "email_1", emailSpec)},
			target: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "unique": true}`)},
			want:   []string{`index "email_1" on collection "users": drop the index and create it again with the specification the forward change found`},
		},
		{
			name:   "an index made visible",
			start:  []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "hidden": true}`)},
			target: []object{collection("users", `{}`), index("users", "email_1", emailSpec)},
			want:   []string{`index "email_1" on collection "users": change the index back in place`},
		},
		{
			name:   "an index whose key changes",
			start:  []object{collection("users", `{}`), index("users", "email_1", emailSpec)},
			target: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "-1"}}, "name": "email_1"}`)},
			want:   []string{`index "email_1" on collection "users": drop the index and create it again with the specification the forward change found`},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			start := records(c, test.start, protocol.ValueInput_OBSERVED)
			forward := changes(c, test.target, start)

			reverses := reversed(c, planning(forward))

			c.Assert(summaries(reverses), qt.DeepEquals, test.want)
			after := left(start, reverses)
			c.Assert(changes(c, test.target, after), qt.HasLen, 0)
			c.Assert(reversedLines(reverses), qt.DeepEquals, comparedLines(changes(c, declaring(test.start, test.target), after)))
			back := left(after, reversed(c, undoing(reverses)))
			c.Assert(changes(c, test.start, back), qt.HasLen, 0)
		})
	}
}

// A forward change that clears what only the server writes has a reverse
// with no statement, and a limitation that says the rollback leaves it
// cleared; a time-series collection dropped comes back without the indexes
// the provider does not model.
func TestReverse_Limitations(t *testing.T) {
	for _, test := range []struct {
		name          string
		start, target []object
		want          []string
	}{
		{
			name:   "an index's preparation for unique cleared",
			start:  []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1", "prepareUnique": true}`)},
			target: []object{collection("users", `{}`), index("users", "email_1", `{"key": {"email": {"$numberInt": "1"}}, "name": "email_1"}`)},
			want: []string{`index "email_1" on collection "users": nothing to run: the definition the forward change found is the one it leaves ` +
				"[the forward change clears server state that a declaration cannot write back (prepareUnique), so the rollback leaves it cleared]"},
		},
		{
			name:   "a time-series collection dropped",
			start:  []object{collection("weather", `{"timeseries": {"timeField": "at", "granularity": "seconds", "bucketMaxSpanSeconds": {"$numberInt": "3600"}}}`)},
			target: []object{gone(collection("weather", ""))},
			want: []string{`collection "weather": create the collection the forward change drops, from its definition ` +
				"[documents the forward change removes are not restored; the rollback restores definitions only]" +
				" [indexes of a time-series collection are not modeled, so the rollback does not create them again]"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			forward := changes(c, test.target, records(c, test.start, protocol.ValueInput_OBSERVED))

			reverses := reversed(c, planning(forward))

			c.Assert(summaries(reverses), qt.DeepEquals, test.want)
		})
	}
}

// The reverse of a rename renames the collection back, under the subject
// the forward change names, and changes back what else the forward change
// changed; reversing that again renames it forward.
func TestReverse_Rename(t *testing.T) {
	const (
		required = `{"validator": {"$jsonSchema": {"required": ["email"]}}}`
		stricter = `{"validator": {"$jsonSchema": {"required": ["email", "name"]}}}`
	)
	for _, test := range []struct {
		name, options    string
		summary, reverse string
		again            string
	}{
		{
			name: "a rename alone", options: required,
			summary: `collection "people": rename the collection back to "users"`,
			reverse: `{"action":"rename","before":{"options":{"validator":{"$jsonSchema":{"required":["email"]}}},"observed":{"type":"collection","readOnly":false}},` +
				`"after":{"options":{"validator":{"$jsonSchema":{"required":["email"]}}}},"from":"people","to":"users"}`,
			again: `collection "people": rename the collection back to "people"`,
		},
		{
			name: "a rename that changes the validator", options: stricter,
			summary: `collection "people": rename the collection back to "users", and change it back in place`,
			reverse: `{"action":"rename","before":{"options":{"validator":{"$jsonSchema":{"required":["email","name"]}}},"observed":{"type":"collection","readOnly":false}},` +
				`"after":{"options":{"validator":{"$jsonSchema":{"required":["email"]}}}},"fields":["validator"],"from":"people","to":"users"}`,
			again: `collection "people": rename the collection back to "people", and change it back in place`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			start := records(c, []object{collection("users", required)}, protocol.ValueInput_OBSERVED)
			forward := changes(c, []object{{kind: model.KindCollection, name: "people", doc: test.options, renamedFrom: "users"}}, start)

			reverses := reversed(c, planning(forward))

			c.Assert(summaries(reverses), qt.DeepEquals, []string{test.summary})
			c.Assert(reversedLines(reverses), qt.DeepEquals, []string{`collection "people": ` + test.reverse})
			c.Assert(summaries(reversed(c, undoing(reverses))), qt.DeepEquals, []string{test.again})
		})
	}
}

// A change the provider cannot read refuses the whole call.
func TestReverse_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	forward := planning(changes(c, []object{collection("users", `{}`)}, nil))
	forward[0].Value.Value.Kind = model.ChangeKind(model.KindView)

	result, err := reverse.Reverser{ProviderID: backend.ProviderID}.Reverse(&protocol.ReverseChangesRequest{Engine: model.Engine, Changes: forward})

	c.Assert(err, qt.ErrorIs, reverse.ErrRequest)
	c.Assert(err, qt.ErrorMatches, `invalid MongoDB reversal request: change 0: the change is not of its subject's change kind`)
	c.Assert(result, qt.IsNil)
}
