package compare_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

const database = "app"

// object is one record of a test side: kind, collection (for an index),
// name, and the options or specification as canonical Extended JSON. A
// declared collection may own all its indexes or name the collection it is
// renamed from.
type object struct {
	kind, collection, name, doc string
	allIndexes                  bool
	renamedFrom                 string
}

func collection(name, options string) object {
	return object{kind: model.KindCollection, name: name, doc: options}
}
func view(name, options string) object { return object{kind: model.KindView, name: name, doc: options} }
func index(collection, name, spec string) object {
	return object{kind: model.KindIndex, collection: collection, name: name, doc: spec}
}

// owning is a declared collection that owns all its indexes.
func owning(name, options string) object {
	o := collection(name, options)
	o.allIndexes = true
	return o
}

// renamed is a declared collection renamed from another.
func renamed(name, from, options string) object {
	o := collection(name, options)
	o.renamedFrom = from
	return o
}

func (o object) subject() model.Subject {
	return model.Subject{Kind: o.kind, Database: database, Collection: o.collection, Name: o.name}
}

func records(c *qt.C, objects []object, observed bool) []*protocol.ComparisonRecord {
	c.Helper()
	var out []*protocol.ComparisonRecord
	for _, o := range objects {
		doc, err := codec.ParseCanonical([]byte(o.doc), codec.Authored)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", o.doc))
		var payload []byte
		switch o.kind {
		case model.KindCollection:
			collection := model.Collection{Options: doc, AllIndexes: o.allIndexes, RenamedFrom: o.renamedFrom}
			collection.Observed = map[bool]*model.CollectionObservation{true: {Type: "collection"}}[observed]
			payload, err = collection.Payload()
		case model.KindView:
			payload, err = model.View{Options: doc}.Payload()
		default:
			payload, err = model.Index{Spec: doc}.Payload()
		}
		c.Assert(err, qt.IsNil)
		// The host sends a declared object with no database, and an
		// observed one localized: its subject names no database, and its
		// owner names the database it was read in.
		subject := o.subject()
		owner := map[bool]model.Subject{true: subject, false: subject.Local()}[observed]
		out = append(out, &protocol.ComparisonRecord{
			Subject: subject.Local().Identity(), Kind: subject.Kind,
			Value: &protocol.NormalizedValue{Value: &protocol.Envelope{Kind: subject.Kind, Payload: payload, Owner: owner.Reference()}, NormalizedOwner: owner.Reference()},
		})
	}
	return out
}

// coverage says the database was read whole, or with state when that is
// not COMPLETE; everything outside it is uninspected.
func coverage(representation protocol.ValueInput_Representation, state protocol.ModelKnowledge_State) *protocol.ComparisonCoverage {
	result := &protocol.ComparisonCoverage{}
	knowledge := &protocol.ModelKnowledge{State: state}
	if state != protocol.ModelKnowledge_COMPLETE {
		knowledge.Reason = "the test did not read it"
	}
	for _, kind := range model.ObjectKinds {
		result.Kinds = append(result.Kinds, &protocol.ComparisonKindCoverage{
			Model: model.Model(kind, representation),
			Sources: []*protocol.ComparisonKnowledgeSource{{
				Outside: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_UNINSPECTED, Reason: "outside the database"},
				Regions: []*protocol.ComparisonRegion{{
					Scope:     &protocol.ComparisonNamespace{Database: &protocol.ComparisonPart{Source: database, Normalized: database}},
					Knowledge: knowledge,
				}},
			}},
		})
	}
	return result
}

// sides are the two sides of a comparison. absent are the objects the
// declaration declares absent, which it states as subject knowledge and
// not as records, and gone the ones it declares absent by an absent value,
// as a decoded absent = true does; unread are the objects the server holds and the
// inspection does not describe.
type sides struct {
	desired, current           []object
	absent, unread             []object
	gone                       []object
	desiredKnown, currentKnown protocol.ModelKnowledge_State
	exclusions                 []*protocol.ComparisonExclusion
}

func run(c *qt.C, s sides) (*protocol.ComparedModels, error) {
	c.Helper()
	return compare.Comparer{ProviderID: "example.org/mongodb"}.Compare(request(c, s))
}

func request(c *qt.C, s sides) *protocol.CompareModelsRequest {
	c.Helper()
	desired, current := coverage(protocol.ValueInput_DESIRED, s.desiredKnown), coverage(protocol.ValueInput_OBSERVED, s.currentKnown)
	for _, o := range s.absent {
		desired.Subjects = append(desired.Subjects, &protocol.ComparisonSubjectCoverage{
			Kind: o.kind, Subject: o.subject().Local().Identity(), Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_ABSENT},
		})
	}
	for _, o := range s.unread {
		current.Subjects = append(current.Subjects, &protocol.ComparisonSubjectCoverage{
			Kind: o.kind, Subject: o.subject().Identity(), Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_UNREPRESENTABLE, Reason: "the test does not describe it"},
		})
	}
	desiredRecords := records(c, s.desired, false)
	for _, o := range s.gone {
		payload, err := model.AbsentPayload()
		c.Assert(err, qt.IsNil)
		owner := o.subject().Local().Reference()
		desiredRecords = append(desiredRecords, &protocol.ComparisonRecord{
			Subject: o.subject().Local().Identity(), Kind: o.kind,
			Value: &protocol.NormalizedValue{Value: &protocol.Envelope{Kind: o.kind, Payload: payload, Owner: owner}, NormalizedOwner: owner},
		})
	}
	return &protocol.CompareModelsRequest{
		Engine: model.Engine, ComparisonId: "objects", Kinds: model.ObjectKinds, Exclusions: s.exclusions, DatabasePath: database,
		Desired: &protocol.ComparisonState{Representation: protocol.ValueInput_DESIRED, Records: desiredRecords, Coverage: desired},
		Current: &protocol.ComparisonState{Representation: protocol.ValueInput_OBSERVED, Records: records(c, s.current, true), Coverage: current},
	}
}

// The spellings below rewrite a request as Ptah's host sends it: a part with
// no value is an empty message rather than left out.

// emptyIdentityParts gives every record's subject an empty database,
// catalog, schema and parent.
func emptyIdentityParts(request *protocol.CompareModelsRequest) {
	for _, state := range []*protocol.ComparisonState{request.GetDesired(), request.GetCurrent()} {
		for _, record := range state.GetRecords() {
			record.Subject.Database, record.Subject.Catalog = &protocol.ComparisonPart{}, &protocol.ComparisonPart{}
			record.Subject.Schema, record.Subject.Parent = &protocol.ComparisonPart{}, &protocol.ComparisonPart{}
		}
	}
}

// absentByEmptyDatabase establishes that the server holds no index name_1
// on users by one subject record whose database is an empty part.
func absentByEmptyDatabase(request *protocol.CompareModelsRequest) {
	subject := model.Subject{Kind: model.KindIndex, Collection: "users", Name: "name_1"}.Identity()
	subject.Database = &protocol.ComparisonPart{}
	request.Current.Coverage.Subjects = append(request.Current.Coverage.Subjects, &protocol.ComparisonSubjectCoverage{
		Kind: model.KindIndex, Subject: subject, Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_ABSENT},
	})
}

// emptyAbsentDatabase gives every subject the declaration declares absent
// an empty database part.
func emptyAbsentDatabase(request *protocol.CompareModelsRequest) {
	for _, subject := range request.GetDesired().GetCoverage().GetSubjects() {
		subject.Subject.Database = &protocol.ComparisonPart{}
	}
}

// emptyDatabaseRegions scopes every region by an empty database part
// rather than the comparison's database.
func emptyDatabaseRegions(request *protocol.CompareModelsRequest) {
	for _, state := range []*protocol.ComparisonState{request.GetDesired(), request.GetCurrent()} {
		for _, kind := range state.GetCoverage().GetKinds() {
			for _, source := range kind.GetSources() {
				for _, region := range source.GetRegions() {
					region.Scope.Database = &protocol.ComparisonPart{}
				}
			}
		}
	}
}

// summary renders the changes as "action kind collection/name [fields]" and
// the undecided entries as "undecided kind collection/name".
func summary(c *qt.C, result *protocol.ComparedModels) []string {
	c.Helper()
	var out []string
	for _, change := range result.GetChanges() {
		subject, err := model.ParseReference(change.GetValue().GetValue().GetOwner())
		c.Assert(err, qt.IsNil)
		decoded, err := model.DecodeChange(subject.Kind, change.GetValue().GetValue().GetPayload())
		c.Assert(err, qt.IsNil)
		line := decoded.Action + " " + label(subject)
		if len(decoded.Fields) != 0 {
			line += " [" + strings.Join(decoded.Fields, " ") + "]"
		}
		out = append(out, line)
	}
	for _, undecided := range result.GetUndecided() {
		out = append(out, "undecided "+strings.TrimPrefix(undecided.GetKind(), "ptah.run/mongodb/")+" "+identityLabel(undecided.GetSubject()))
	}
	return out
}

func label(s model.Subject) string {
	name := s.Name
	if s.Collection != "" {
		name = s.Collection + "/" + name
	}
	return strings.TrimPrefix(s.Kind, "ptah.run/mongodb/") + " " + name
}

func identityLabel(identity *protocol.ComparisonIdentity) string {
	name := identity.GetName().GetNormalized()
	for _, part := range identity.GetPath() {
		name = part.GetNormalized() + "/" + name
	}
	return name
}

const (
	complete    = protocol.ModelKnowledge_COMPLETE
	uninspected = protocol.ModelKnowledge_UNINSPECTED
)

var (
	idIndex      = `{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`
	validator    = `{"validator":{"$jsonSchema":{"required":["email"]}}}`
	emailDecl    = `{"key":{"email":{"$numberInt":"1"}},"unique":true}`
	emailIndex   = `{"v":{"$numberInt":"2"},"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true}`
	activeView   = `{"viewOn":"users","pipeline":[{"$match":{"active":true}}]}`
	ttl60Index   = `{"v":{"$numberInt":"2"},"key":{"at":{"$numberInt":"1"}},"name":"at_1","expireAfterSeconds":{"$numberInt":"60"}}`
	usersCurrent = []object{collection("users", validator), index("users", "_id_", idIndex), index("users", "email_1", emailIndex)}
)

func TestCompare_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name  string
		sides sides
		want  []string
	}{
		{
			"a declaration the server matches",
			sides{
				desired: []object{collection("users", validator), index("users", "email_1", emailDecl), view("active", activeView)},
				current: append([]object{view("active", activeView)}, usersCurrent...), desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
		{
			"server defaults written out",
			sides{
				desired: []object{collection("users", `{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"strict","validationAction":"error","capped":false}`),
					index("users", "email_1", `{"key":{"email":{"$numberLong":"1"}},"unique":true,"hidden":false}`)},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
		{
			"objects the server lacks",
			sides{
				desired:      []object{collection("users", validator), index("users", "_id_", `{"key":{"_id":{"$numberInt":"1"}}}`), index("users", "email_1", emailDecl), view("active", activeView)},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"create collection users", "create view active", "create index users/email_1"},
		},
		{
			// A declaration owns what it declares: the server's other
			// objects are left alone, and nothing reports them.
			"objects the declaration lacks",
			sides{
				current:      append([]object{view("active", activeView), collection("logs", `{}`), index("logs", "_id_", idIndex)}, usersCurrent...),
				desired:      []object{collection("users", validator), index("users", "_id_", `{"key":{"_id":{"$numberInt":"1"}}}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
		{
			"objects declared absent",
			sides{
				current: append([]object{view("active", activeView), collection("logs", `{}`), index("logs", "_id_", idIndex)}, usersCurrent...),
				desired: []object{collection("users", validator)},
				absent: []object{collection("logs", ""), view("active", ""), index("users", "email_1", ""), collection("gone", ""), view("missing", ""),
					index("users", "gone_1", "")},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"drop collection logs", "drop view active", "drop index users/email_1"},
		},
		{
			"objects declared absent by absent values",
			sides{
				current: append([]object{view("active", activeView), collection("logs", `{}`), index("logs", "_id_", idIndex)}, usersCurrent...),
				desired: []object{collection("users", validator)},
				gone: []object{collection("logs", ""), view("active", ""), index("users", "email_1", ""), collection("gone", ""), view("missing", ""),
					index("users", "gone_1", "")},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"drop collection logs", "drop view active", "drop index users/email_1"},
		},
		{
			"an absent value and absent knowledge of one subject",
			sides{
				current: []object{collection("logs", `{}`)}, gone: []object{collection("logs", "")}, absent: []object{collection("logs", "")},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"drop collection logs"},
		},
		{
			"an absent value of an object the inspection does not describe",
			sides{
				gone:   []object{collection("secret", ""), index("hidden", "a_1", "")},
				unread: []object{collection("secret", ""), index("hidden", "a_1", "")}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection secret", "undecided index hidden/a_1"},
		},
		{
			// The collection's drop removes the index; the index's own drop
			// records the definition a rollback creates again.
			"a dropped collection's indexes, never its _id index",
			sides{
				current:      []object{collection("logs", `{}`), index("logs", "_id_", idIndex), index("logs", "at_1", `{"v":{"$numberInt":"2"},"key":{"at":{"$numberInt":"1"}},"name":"at_1"}`)},
				absent:       []object{collection("logs", "")},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"drop collection logs", "drop index logs/at_1"},
		},
		{
			"a collection that owns all its indexes",
			sides{
				current: append([]object{collection("logs", `{}`), index("logs", "at_1", `{"v":{"$numberInt":"2"},"key":{"at":{"$numberInt":"1"}},"name":"at_1"}`),
					index("users", "name_1", `{"v":{"$numberInt":"2"},"key":{"name":{"$numberInt":"1"}},"name":"name_1"}`)}, usersCurrent...),
				desired:      []object{owning("users", validator), index("users", "email_1", emailDecl), collection("logs", `{}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"drop index users/name_1"},
		},
		{
			"an object declared absent that the inspection does not describe",
			sides{
				absent: []object{collection("secret", ""), index("hidden", "a_1", "")},
				unread: []object{collection("secret", ""), index("hidden", "a_1", "")}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection secret", "undecided index hidden/a_1"},
		},
		{
			"an index of a collection declared absent",
			sides{
				desired: []object{index("logs", "at_1", `{"key":{"at":{"$numberInt":"1"}}}`)},
				current: []object{collection("logs", `{}`)}, absent: []object{collection("logs", "")}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"drop collection logs", "undecided index logs/at_1"},
		},
		{
			// The source stands in for the declared collection: its indexes
			// move with it, and what differs is changed after the rename.
			"a collection renamed from another",
			sides{
				desired: []object{renamed("people", "users", `{"validator":{"$jsonSchema":{"required":["email","name"]}}}`), index("people", "email_1", emailDecl),
					index("people", "name_1", `{"key":{"name":{"$numberInt":"1"}}}`)},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"rename collection people [validator]", "create index people/name_1"},
		},
		{
			"a rename that changes nothing else",
			sides{
				desired: []object{renamed("people", "users", validator), index("people", "_id_", `{"key":{"_id":{"$numberInt":"1"}}}`)},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"rename collection people"},
		},
		{
			"a renamed collection that owns all its indexes",
			sides{
				desired: []object{{kind: model.KindCollection, name: "people", doc: validator, renamedFrom: "users", allIndexes: true}},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"rename collection people", "drop index people/email_1"},
		},
		{
			"a renamed collection the server holds under its new name",
			sides{
				desired: []object{renamed("people", "users", validator)},
				current: []object{collection("people", validator)}, desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
		{
			"a renamed collection the server holds under neither name",
			sides{desired: []object{renamed("people", "users", validator)}, desiredKnown: complete, currentKnown: complete},
			[]string{"create collection people"},
		},
		{
			"a rename whose new name the server holds too",
			sides{
				desired: []object{renamed("people", "users", validator), index("people", "email_1", emailDecl)},
				current: append([]object{collection("people", `{}`)}, usersCurrent...), desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection people"},
		},
		{
			"a rename from a collection the inspection does not describe",
			sides{
				desired: []object{renamed("people", "users", validator)},
				unread:  []object{collection("users", "")}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection people"},
		},
		{
			"a rename from a view",
			sides{
				desired: []object{renamed("people", "active", validator)},
				current: []object{view("active", activeView)}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection people"},
		},
		{
			"a rename from a collection the declaration declares",
			sides{
				desired: []object{renamed("people", "users", validator), collection("users", validator)},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection people"},
		},
		{
			"a server that was not inspected",
			sides{desired: []object{collection("users", validator)}, desiredKnown: complete, currentKnown: uninspected},
			[]string{"undecided collection users"},
		},
		{
			"a declaration that does not speak for the database",
			sides{current: usersCurrent, desiredKnown: uninspected, currentKnown: complete},
			nil,
		},
		{
			"a changed validator",
			sides{
				desired: []object{collection("users", `{"validator":{"$jsonSchema":{"required":["email","name"]}},"validationLevel":"moderate"}`), index("users", "email_1", emailDecl)},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"modify collection users [validationLevel validator]"},
		},
		{
			"constraint validation",
			sides{
				desired: []object{collection("users", `{"validator":{"$jsonSchema":{"required":["email"]}},"validationLevel":"constraint"}`), index("users", "email_1", emailDecl)},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"modify collection users [validationLevel]"},
		},
		{
			"an option collMod cannot change",
			sides{
				desired: []object{collection("users", `{"validator":{"$jsonSchema":{"required":["email"]}},"collation":{"locale":"fr"}}`), index("users", "email_1", emailDecl)},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			// The index inherits the collation the collection cannot change
			// to, so neither is planned.
			[]string{"undecided collection users", "undecided index users/email_1"},
		},
		{
			"a new index inheriting a collation the collection cannot change to",
			sides{
				desired: []object{
					collection("users", `{"validator":{"$jsonSchema":{"required":["email"]}},"collation":{"locale":"fr"}}`), index("users", "email_1", emailDecl),
					index("users", "name_1", `{"key":{"name":{"$numberInt":"1"}}}`),
					index("users", "code_1", `{"key":{"code":{"$numberInt":"1"}},"collation":{"locale":"simple"}}`),
				},
				current: usersCurrent, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"create index users/code_1", "undecided collection users", "undecided index users/email_1", "undecided index users/name_1"},
		},
		{
			"a capped collection's limits",
			sides{
				desired:      []object{collection("log", `{"capped":true,"size":{"$numberInt":"131072"},"max":{"$numberInt":"20"}}`)},
				current:      []object{collection("log", `{"capped":true,"size":{"$numberInt":"65536"},"max":{"$numberInt":"10"}}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"modify collection log [max size]"},
		},
		{
			"a capped option on a standard collection",
			sides{
				desired:      []object{collection("log", `{"size":{"$numberInt":"131072"}}`)},
				current:      []object{collection("log", `{}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection log"},
		},
		{
			"another collection shape",
			sides{
				desired: []object{collection("users", `{"timeseries":{"timeField":"t"}}`)},
				current: []object{collection("users", `{}`), index("users", "_id_", idIndex)}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection users"},
		},
		{
			"index changes",
			sides{
				desired: []object{
					collection("users", validator),
					index("users", "email_1", `{"key":{"email":{"$numberInt":"-1"}},"unique":true}`),
					index("users", "at_1", `{"key":{"at":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"120"},"hidden":true}`),
					index("users", "b_1", `{"key":{"b":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"0"}}`),
					index("users", "c_1", `{"key":{"c":{"$numberInt":"1"}}}`),
					index("users", "d_1", `{"key":{"d":{"$numberInt":"1"}},"unique":true}`),
					index("users", "e_1", `{"key":{"e":{"$numberInt":"1"}}}`),
					index("users", "f_1", `{"key":{"f":{"$numberInt":"1"}}}`),
				},
				current: append([]object{
					index("users", "at_1", ttl60Index),
					index("users", "b_1", `{"v":{"$numberInt":"2"},"key":{"b":{"$numberInt":"1"}},"name":"b_1"}`),
					index("users", "c_1", `{"v":{"$numberInt":"2"},"key":{"c":{"$numberInt":"1"}},"name":"c_1","expireAfterSeconds":{"$numberInt":"5"}}`),
					index("users", "d_1", `{"v":{"$numberInt":"2"},"key":{"d":{"$numberInt":"1"}},"name":"d_1"}`),
					index("users", "e_1", `{"v":{"$numberInt":"2"},"key":{"e":{"$numberInt":"1"}},"name":"e_1","unique":true}`),
					index("users", "f_1", `{"v":{"$numberInt":"2"},"key":{"f":{"$numberInt":"1"}},"name":"f_1","prepareUnique":true}`),
				}, usersCurrent...),
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{
				"modify index users/at_1 [expireAfterSeconds hidden]", "modify index users/b_1 [expireAfterSeconds]",
				"replace index users/c_1 [expireAfterSeconds]", "modify index users/d_1 [unique]", "replace index users/e_1 [unique]",
				"replace index users/email_1 [key]", "modify index users/f_1 [prepareUnique]",
			},
		},
		{
			"view changes",
			sides{
				desired: []object{view("active", `{"viewOn":"users","pipeline":[{"$match":{"active":false}}]}`), view("byname", `{"viewOn":"users","pipeline":[],"collation":{"locale":"fr"}}`)},
				current: []object{view("active", activeView), view("byname", `{"viewOn":"users","pipeline":[]}`)}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"modify view active [pipeline]", "undecided view byname"},
		},
		{
			"a name collections and views share",
			sides{
				desired: []object{view("users", activeView)},
				current: []object{collection("users", `{}`)}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided view users"},
		},
		{
			"MongoDB's own collections",
			sides{
				desired: []object{collection("system.js", `{}`)},
				current: []object{collection("system.views", `{}`), index("users", "_id_", idIndex)}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection system.js"},
		},
		{
			"an excluded object",
			sides{
				current: []object{collection("legacy", `{}`)}, desiredKnown: complete, currentKnown: complete,
				exclusions: []*protocol.ComparisonExclusion{{Kind: model.KindCollection, Name: "legacy"}},
			},
			nil,
		},
		{
			"an index on a view",
			sides{
				desired: []object{view("active", activeView), index("active", "a_1", `{"key":{"a":{"$numberInt":"1"}}}`)},
				current: []object{view("active", activeView)}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided index active/a_1"},
		},
		{
			"the _id index of a held collection",
			sides{
				desired: []object{collection("users", `{}`), index("users", "_id_", `{"key":{"_id":{"$numberInt":"1"}},"collation":{"locale":"fr"}}`)},
				current: []object{collection("users", `{}`), index("users", "_id_", idIndex)}, desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided index users/_id_"},
		},
		{
			"an index collation left to the locale's defaults",
			sides{
				desired: []object{collection("users", `{}`), index("users", "n_1", `{"key":{"n":{"$numberInt":"1"}},"collation":{"locale":"da"}}`)},
				current: []object{collection("users", `{}`), index("users", "n_1", `{"v":{"$numberInt":"2"},"key":{"n":{"$numberInt":"1"}},"name":"n_1",`+
					`"collation":{"locale":"da","caseLevel":false,"caseFirst":"upper","strength":{"$numberInt":"3"},"numericOrdering":false,"alternate":"non-ignorable",`+
					`"maxVariable":"punct","normalization":false,"backwards":false,"version":"57.1"}}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided index users/n_1"},
		},
		{
			"an index of a time-series collection",
			sides{
				desired:      []object{collection("weather", `{"timeseries":{"timeField":"t","metaField":"m"}}`), index("weather", "m_1", `{"key":{"m":{"$numberInt":"1"}}}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"create collection weather", "undecided index weather/m_1"},
		},
		{
			// Measured on 8.0.40 and 9.0.9: the server names the clustered
			// index _id_, adds its version, stores expireAfterSeconds as an
			// int64, and lists the clustered index with clustered: true.
			"a clustered collection as the server stores it",
			sides{
				desired: []object{collection("events", `{"clusteredIndex":{"unique":true,"key":{"_id":{"$numberInt":"1"}}},"expireAfterSeconds":{"$numberInt":"60"}}`)},
				current: []object{
					collection("events", `{"clusteredIndex":{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_","unique":true},`+
						`"expireAfterSeconds":{"$numberLong":"60"}}`),
					index("events", "_id_", `{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_","unique":true,"clustered":true}`),
				},
				desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
		{
			"a clustered index under a name of its own is never dropped",
			sides{
				desired: []object{collection("events", `{"clusteredIndex":{"key":{"_id":{"$numberInt":"1"}},"unique":true,"name":"byId"}}`)},
				current: []object{
					collection("events", `{"clusteredIndex":{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"byId","unique":true}}`),
					index("events", "byId", `{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"byId","unique":true,"clustered":true}`),
				},
				desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
		{
			"a declared index that the server holds as the clustered index",
			sides{
				desired: []object{
					collection("events", `{"clusteredIndex":{"key":{"_id":{"$numberInt":"1"}},"unique":true,"name":"byId"}}`),
					index("events", "byId", `{"key":{"_id":{"$numberInt":"1"}},"unique":true}`),
				},
				current: []object{
					collection("events", `{"clusteredIndex":{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"byId","unique":true}}`),
					index("events", "byId", `{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"byId","unique":true,"clustered":true}`),
				},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided index events/byId"},
		},
		{
			// Measured: 8.0.40 adds granularity and the span; 9.0.9 also
			// adds fixedBucketing: true. The server creates the index on
			// the meta and time fields itself.
			"a time-series collection as each line stores it",
			sides{
				desired: []object{
					collection("weather", `{"timeseries":{"timeField":"t","metaField":"m"}}`),
					collection("hourly", `{"timeseries":{"timeField":"t","granularity":"hours"},"expireAfterSeconds":{"$numberInt":"86400"}}`),
					collection("custom", `{"timeseries":{"timeField":"t","bucketMaxSpanSeconds":{"$numberLong":"120"},"bucketRoundingSeconds":{"$numberInt":"120"}}}`),
				},
				current: []object{
					collection("weather", `{"timeseries":{"timeField":"t","metaField":"m","granularity":"seconds","bucketMaxSpanSeconds":{"$numberInt":"3600"}}}`),
					index("weather", "m_1_t_1", `{"v":{"$numberInt":"2"},"key":{"m":{"$numberInt":"1"},"t":{"$numberInt":"1"}},"name":"m_1_t_1"}`),
					collection("hourly", `{"expireAfterSeconds":{"$numberLong":"86400"},"timeseries":{"timeField":"t","granularity":"hours",`+
						`"bucketMaxSpanSeconds":{"$numberInt":"2592000"},"fixedBucketing":true}}`),
					collection("custom", `{"timeseries":{"timeField":"t","bucketRoundingSeconds":{"$numberInt":"120"},"bucketMaxSpanSeconds":{"$numberInt":"120"},`+
						`"fixedBucketing":true}}`),
				},
				desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
		{
			"a time-series collection whose bucketing the server changed",
			sides{
				desired:      []object{collection("weather", `{"timeseries":{"timeField":"t"}}`)},
				current:      []object{collection("weather", `{"timeseries":{"timeField":"t","granularity":"seconds","bucketMaxSpanSeconds":{"$numberInt":"3600"},"fixedBucketing":false}}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			[]string{"undecided collection weather"},
		},
		{
			"capped sizes in another integer type",
			sides{
				desired:      []object{collection("log", `{"capped":true,"size":{"$numberLong":"70000"},"max":{"$numberDouble":"5.0"}}`)},
				current:      []object{collection("log", `{"capped":true,"size":{"$numberInt":"70000"},"max":{"$numberInt":"5"}}`)},
				desiredKnown: complete, currentKnown: complete,
			},
			nil,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			result, err := run(c, test.sides)

			c.Assert(err, qt.IsNil)
			c.Assert(result.GetComplete(), qt.IsTrue)
			c.Assert(summary(c, result), qt.DeepEquals, test.want)
		})
	}
}

// A host may spell a part it has no value for as an empty message, and the
// comparison reads it as no part: an empty parent is no parent, an empty
// database binds a subject to the comparison's database, and an empty scope
// part restricts nothing. Each spelling compares as the request without it.
func TestCompare_EmptyParts(t *testing.T) {
	matched := sides{
		desired: []object{collection("users", validator), index("users", "email_1", emailDecl)},
		current: append([]object{collection("logs", `{}`)}, usersCurrent...), absent: []object{collection("logs", "")}, desiredKnown: complete, currentKnown: complete,
	}
	declared := sides{
		desired: []object{collection("users", validator), index("users", "email_1", emailDecl), index("users", "name_1", `{"key":{"name":{"$numberInt":"1"}}}`)},
		current: usersCurrent, desiredKnown: complete, currentKnown: complete,
	}
	created := sides{
		desired: []object{collection("users", validator), index("users", "email_1", emailDecl), index("users", "name_1", `{"key":{"name":{"$numberInt":"1"}}}`)},
		current: usersCurrent, desiredKnown: complete, currentKnown: uninspected,
	}
	for _, test := range []struct {
		name  string
		sides sides
		spell func(*protocol.CompareModelsRequest)
		want  []string
	}{
		{"empty identity parts", matched, emptyIdentityParts, []string{"drop collection logs"}},
		{"subject coverage with an empty database", created, absentByEmptyDatabase, []string{"create index users/name_1"}},
		{"an absent subject with an empty database", matched, emptyAbsentDatabase, []string{"drop collection logs"}},
		{"regions with an empty database", declared, emptyDatabaseRegions, []string{"create index users/name_1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			spelled := request(c, test.sides)
			test.spell(spelled)

			result, err := compare.Comparer{ProviderID: "example.org/mongodb"}.Compare(spelled)

			c.Assert(err, qt.IsNil)
			c.Assert(summary(c, result), qt.DeepEquals, test.want)
		})
	}
}

// A drop of an object only the server holds names it as the current record
// does, database included: a host relates each change to a record it sent
// by that identity.
func TestCompare_DropIdentity(t *testing.T) {
	c := testcheck.New(t)
	request := request(c, sides{
		current:      append([]object{index("users", "name_1", `{"v":{"$numberInt":"2"},"key":{"name":{"$numberInt":"1"}},"name":"name_1"}`)}, usersCurrent...),
		desired:      []object{owning("users", validator), index("users", "email_1", emailDecl)},
		desiredKnown: complete, currentKnown: complete,
	})
	for _, record := range request.GetCurrent().GetRecords() {
		record.Subject.Database = &protocol.ComparisonPart{Source: database, Normalized: database}
	}

	result, err := compare.Comparer{ProviderID: "example.org/mongodb"}.Compare(request)

	c.Assert(err, qt.IsNil)
	c.Assert(result.GetChanges(), qt.HasLen, 1)
	c.Assert(result.GetChanges()[0].GetSubject().GetDatabase().GetNormalized(), qt.Equals, database)
	c.Assert(identityLabel(result.GetChanges()[0].GetSubject()), qt.Equals, "users/name_1")
}

// A change value is a complete envelope: the change kind, the owner, the
// change model's digest and format, a projection, and what the change does.
func TestCompare_ChangeValue(t *testing.T) {
	c := testcheck.New(t)

	result, err := run(c, sides{current: []object{collection("logs", `{}`)}, absent: []object{collection("logs", "")}, desiredKnown: complete, currentKnown: complete})

	c.Assert(err, qt.IsNil)
	c.Assert(result.GetChanges(), qt.HasLen, 1)
	value := result.GetChanges()[0].GetValue()
	changeModel := model.Model(model.ChangeCollection, protocol.ValueInput_CHANGE)
	c.Assert(value.GetValue().GetKind(), qt.Equals, model.ChangeCollection)
	c.Assert(value.GetValue().GetProviderId(), qt.Equals, "example.org/mongodb")
	c.Assert(value.GetValue().GetEncoding(), qt.Equals, codec.PayloadEncoding)
	c.Assert(value.GetValue().GetDefinitionSha256(), qt.Equals, changeModel.GetDefinitionSha256())
	c.Assert(value.GetCanonicalFormat(), qt.Equals, changeModel.GetCanonicalFormat())
	c.Assert(string(value.GetCanonicalProjection()), qt.Equals, `{"action":"drop","before":{"options":{},"observed":{"type":"collection","readOnly":false}}}`)
	c.Assert(value.GetChangeSemantics().GetImpact(), qt.Equals, protocol.ChangeSemantics_DESTRUCTIVE)
	c.Assert(value.GetChangeSemantics().GetRemovesState(), qt.IsTrue)
}

func TestCompare_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*protocol.CompareModelsRequest)
	}{
		{"a record of another kind", func(r *protocol.CompareModelsRequest) { r.Desired.Records[0].Kind = model.KindView }},
		{"a value of another kind", func(r *protocol.CompareModelsRequest) { r.Desired.Records[0].Value.Value.Kind = model.KindIndex }},
		{"a payload that is not BSON", func(r *protocol.CompareModelsRequest) { r.Desired.Records[0].Value.Value.Payload = []byte("x") }},
		{"a desired value with an observation", func(r *protocol.CompareModelsRequest) {
			r.Desired.Records[0].Value.Value.Payload = r.Current.Records[0].Value.Value.Payload
		}},
		{"a subject with a parent", func(r *protocol.CompareModelsRequest) {
			r.Desired.Records[0].Subject.Parent = &protocol.ComparisonPart{Source: "p", Normalized: "p"}
		}},
		{"a subject with a schema", func(r *protocol.CompareModelsRequest) {
			r.Desired.Records[0].Subject.Schema = &protocol.ComparisonPart{Source: "s", Normalized: "s"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			objects := []object{collection("users", `{}`)}
			request := &protocol.CompareModelsRequest{
				Engine: model.Engine, ComparisonId: "objects", Kinds: model.ObjectKinds,
				Desired: &protocol.ComparisonState{Representation: protocol.ValueInput_DESIRED, Records: records(c, objects, false)},
				Current: &protocol.ComparisonState{Representation: protocol.ValueInput_OBSERVED, Records: records(c, objects, true)},
			}
			test.mutate(request)

			result, err := compare.Comparer{ProviderID: "example.org/mongodb"}.Compare(request)

			c.Assert(err, qt.ErrorIs, compare.ErrRecord)
			c.Assert(result, qt.IsNil)
		})
	}
}

// A rename belongs to the collection the declaration names: its new name
// forward, its old one in reverse.
func TestReadChange_HappyPath(t *testing.T) {
	for _, name := range []string{"people", "users"} {
		t.Run(name, func(t *testing.T) {
			c := testcheck.New(t)
			want := renameChange(c)
			payload, err := want.Payload()
			c.Assert(err, qt.IsNil)

			got, err := compare.ReadChange(model.Subject{Kind: model.KindCollection, Name: name}, payload)

			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.DeepEquals, want)
		})
	}
}

// A rename read under a collection it does not move is refused.
func TestReadChange_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	payload, err := renameChange(c).Payload()
	c.Assert(err, qt.IsNil)

	got, err := compare.ReadChange(model.Subject{Kind: model.KindCollection, Name: "orders"}, payload)

	c.Assert(err, qt.ErrorIs, model.ErrPayload)
	c.Assert(err, qt.ErrorMatches, `invalid MongoDB payload: a rename of collection "orders" moves another collection`)
	c.Assert(got, qt.DeepEquals, model.Change{})
}

// renameChange renames users to people and changes nothing else.
func renameChange(c *qt.C) model.Change {
	c.Helper()
	options, err := codec.ParseCanonical([]byte(`{}`), codec.Authored)
	c.Assert(err, qt.IsNil)
	before, err := model.Collection{Options: options, Observed: &model.CollectionObservation{Type: "collection"}}.Payload()
	c.Assert(err, qt.IsNil)
	after, err := model.Collection{Options: options}.Payload()
	c.Assert(err, qt.IsNil)
	return model.Change{Action: model.ActionRename, Before: before, After: after, From: "users", To: "people"}
}
