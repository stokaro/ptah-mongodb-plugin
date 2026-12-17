// Package compare decides what separates a desired MongoDB schema from the
// observed one: which collections, views and indexes to create, drop, change
// in place or rebuild, and which differences it cannot decide.
//
// One comparison owns all three object kinds, so it sees a collection and a
// view that want the same name, an index whose collection is a view, and the
// collation an index inherits from its collection. It never drops what
// MongoDB owns (system collections, the _id index) and never acts on what
// coverage does not establish: a desired object the server was not inspected
// for is undecided rather than created, and an observed object the
// declaration does not speak for is left alone rather than dropped.
package compare

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// ErrRecord reports a comparison record the provider cannot read.
var ErrRecord = errors.New("invalid comparison record")

// entry is one object of one side.
type entry struct {
	object  model.Object
	payload []byte
	// identity is the subject as the record names it, which a change of an
	// object only this side holds names too: a host relates a change to the
	// records it sent by the identity they carry, and an observed record
	// may name its database.
	identity *protocol.ComparisonIdentity
}

// side is the objects of one representation, keyed by subject, and on the
// desired side the subjects declared absent by an absent value.
type side struct {
	objects  map[model.Subject]entry
	absent   map[model.Subject]bool
	coverage *protocol.ComparisonCoverage
}

// Comparer compares desired and observed states for one provider.
type Comparer struct {
	// ProviderID is the provider identifier the change envelopes carry.
	ProviderID string
}

// Compare answers request. It refuses a record it cannot read; every other
// outcome is a complete reply whose undecided entries say what it could not
// decide.
func (c Comparer) Compare(request *protocol.CompareModelsRequest) (*protocol.ComparedModels, error) {
	database := request.GetDatabasePath()
	desired, err := readSide(request.GetDesired(), model.Desired, database)
	if err != nil {
		return nil, err
	}
	current, err := readSide(request.GetCurrent(), model.Observed, database)
	if err != nil {
		return nil, err
	}
	run := &comparison{kinds: request.GetKinds(), desired: desired, current: current, exclusions: request.GetExclusions(), database: database}
	run.compare()
	result := &protocol.ComparedModels{Complete: true, Desired: proto.CloneOf(request.GetDesired()), Undecided: run.undecided}
	for i, planned := range run.changes {
		value, err := c.changeValue(strconv.Itoa(i), planned)
		if err != nil {
			return nil, err
		}
		result.Changes = append(result.Changes, &protocol.ComparedChange{Kind: planned.subject.Kind, Subject: planned.identityOf(), Value: value})
	}
	return result, nil
}

func readSide(state *protocol.ComparisonState, from model.Side, database string) (side, error) {
	result := side{objects: make(map[model.Subject]entry, len(state.GetRecords())), absent: make(map[model.Subject]bool), coverage: state.GetCoverage()}
	for _, record := range state.GetRecords() {
		subject, err := subjectOf(record.GetSubject())
		if err != nil {
			return side{}, err
		}
		if err := bindDatabase(subject, record.GetValue().GetValue().GetOwner().GetDatabase(), database); err != nil {
			return side{}, err
		}
		subject = subject.Local()
		if _, repeated := result.objects[subject]; repeated || result.absent[subject] {
			return side{}, fmt.Errorf("%w: %s is recorded twice", ErrRecord, subject)
		}
		if record.GetKind() != subject.Kind || record.GetValue().GetValue().GetKind() != subject.Kind {
			return side{}, fmt.Errorf("%w: %s: the record's value is not of the subject's kind", ErrRecord, subject)
		}
		payload := record.GetValue().GetValue().GetPayload()
		object, err := model.DecodeObject(subject, payload, from)
		if err != nil {
			return side{}, fmt.Errorf("%w: %s: %w", ErrRecord, subject, err)
		}
		if object.Absent {
			result.absent[subject] = true
			continue
		}
		result.objects[subject] = entry{object: object, payload: payload, identity: record.GetSubject()}
	}
	return result, nil
}

// bindDatabase refuses a record that names another database than the one
// compared. A declared object names none and binds to it; an observed one
// names the database it was read in, in its subject or only in its owner
// once the host localized the subject.
func bindDatabase(subject model.Subject, owner, database string) error {
	for _, named := range []string{subject.Database, owner} {
		if named != "" && database != "" && named != database {
			return fmt.Errorf("%w: %s was read in another database than the one compared", ErrRecord, subject.Local())
		}
	}
	return nil
}

// subjectOf reads a comparison identity as a subject, by the normalized
// spelling of each part.
func subjectOf(identity *protocol.ComparisonIdentity) (model.Subject, error) {
	subject, err := model.ParseIdentity(identity)
	if err != nil {
		return model.Subject{}, fmt.Errorf("%w: %w", ErrRecord, err)
	}
	return subject, nil
}

// planned is a change the comparison decided, and the identity it names
// when it is not the subject's local one.
type planned struct {
	subject  model.Subject
	change   model.Change
	identity *protocol.ComparisonIdentity
}

// identityOf is the identity a planned change names.
func (p planned) identityOf() *protocol.ComparisonIdentity {
	if p.identity != nil {
		return p.identity
	}
	return p.subject.Identity()
}

type comparison struct {
	kinds     []string
	desired   side
	current   side
	changes   []planned
	undecided []*protocol.ComparisonUndecided
	// exclusions name objects the comparison leaves alone on both sides.
	exclusions []*protocol.ComparisonExclusion
	// database is the request's database path, which local objects bind to.
	database string
	// renamed names, by declared name, each collection the comparison
	// renames from the name the server holds it under.
	renamed renames
	// blocked are the declared collections renamed from another that the
	// comparison is undecided about: nothing is planned for them or their
	// indexes.
	blocked []model.Subject
}

// excluded reports whether an exclusion names subject: its kind and its
// exact name. An excluded object is neither created, changed nor dropped.
func (r *comparison) excluded(subject model.Subject) bool {
	return slices.ContainsFunc(r.exclusions, func(exclusion *protocol.ComparisonExclusion) bool {
		return exclusion.GetKind() == subject.Kind && exclusion.GetName() == subject.Name
	})
}

func (r *comparison) compare() {
	r.resolveRenames()
	for _, kind := range model.ObjectKinds {
		if !slices.Contains(r.kinds, kind) {
			continue
		}
		for _, subject := range r.subjects(kind) {
			if r.excluded(subject) || r.isBlocked(subject) {
				continue
			}
			desired, inDesired := r.desired.objects[subject]
			current, inCurrent := r.current.objects[subject]
			switch {
			case inDesired && inCurrent:
				r.comparePair(subject, desired, current)
			case inDesired:
				r.compareDesiredOnly(subject, desired)
			default:
				r.compareCurrentOnly(subject, current)
			}
		}
	}
	r.checkAbsent()
}

// subjects returns the subjects of kind on either side, ordered by
// collection and name.
func (r *comparison) subjects(kind string) []model.Subject {
	var subjects []model.Subject
	for _, objects := range []map[model.Subject]entry{r.desired.objects, r.current.objects} {
		for subject := range objects {
			if subject.Kind == kind && !slices.Contains(subjects, subject) {
				subjects = append(subjects, subject)
			}
		}
	}
	slices.SortFunc(subjects, func(a, b model.Subject) int {
		return cmp.Or(cmp.Compare(a.Database, b.Database), cmp.Compare(a.Collection, b.Collection), cmp.Compare(a.Name, b.Name))
	})
	return subjects
}

func (r *comparison) plan(subject model.Subject, change model.Change) {
	r.changes = append(r.changes, planned{subject: subject, change: change})
}

func (r *comparison) undecide(subject model.Subject, reason string) {
	r.undecided = append(r.undecided, &protocol.ComparisonUndecided{Kind: subject.Kind, Subject: subject.Identity(), Reason: reason})
}

func (c Comparer) changeValue(id string, p planned) (*protocol.NormalizedValue, error) {
	payload, err := p.change.Payload()
	if err != nil {
		return nil, err
	}
	kind := model.ChangeKind(p.subject.Kind)
	changeModel := model.Model(kind, protocol.ValueInput_CHANGE)
	projection, err := codec.FormatCanonical(payload)
	if err != nil {
		return nil, err
	}
	owner := p.subject.Reference()
	return &protocol.NormalizedValue{
		Id: id,
		Value: &protocol.Envelope{ProviderId: c.ProviderID, Kind: kind, SchemaVersion: model.SchemaVersion, Encoding: codec.PayloadEncoding,
			Owner: owner, Payload: payload, DefinitionSha256: changeModel.GetDefinitionSha256()},
		NormalizedOwner:     proto.CloneOf(owner),
		CanonicalFormat:     changeModel.GetCanonicalFormat(),
		CanonicalProjection: projection,
		ChangeSemantics:     p.change.Semantics(p.subject.Kind),
	}, nil
}

// ReadChange reads the payload of a change to subject and checks that the
// values it carries are an observed value before and a desired value after
// of subject's kind.
func ReadChange(subject model.Subject, payload []byte) (model.Change, error) {
	change, err := model.DecodeChange(subject.Kind, payload)
	if err != nil {
		return model.Change{}, err
	}
	// A rename's subject is the collection the declaration names: its new
	// name forward, its old one in reverse.
	if change.Action == model.ActionRename && subject.Name != change.From && subject.Name != change.To {
		return model.Change{}, fmt.Errorf("%w: a rename of %s moves another collection", model.ErrPayload, subject.Local())
	}
	if change.Before != nil {
		if _, err := model.DecodeObject(subject, change.Before, model.Observed); err != nil {
			return model.Change{}, fmt.Errorf("before: %w", err)
		}
	}
	if change.After != nil {
		if _, err := model.DecodeObject(subject, change.After, model.Desired); err != nil {
			return model.Change{}, fmt.Errorf("after: %w", err)
		}
	}
	return change, nil
}
