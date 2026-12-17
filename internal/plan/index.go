package plan

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

func (r *run) indexOperations(c *change) ([]model.Operation, *refusal, error) {
	expect, refused := r.collectionExpectation(c.subject.Collection)
	if refused != nil {
		return nil, refused, nil
	}
	create := func() (model.Operation, error) {
		after, err := model.DecodeIndex(c.value.After)
		if err != nil {
			return model.Operation{}, err
		}
		return model.Operation{Op: model.OpCreateIndex, Collection: c.subject.Collection, Index: c.subject.Name, Body: named(after.Spec, c.subject.Name), Expect: expect}, nil
	}
	drop := func(before model.Index) model.Operation {
		e := expect
		e.Index = before.Spec
		return model.Operation{Op: model.OpDropIndex, Collection: c.subject.Collection, Index: c.subject.Name, Expect: e}
	}
	if c.value.Action == model.ActionDrop && r.requested(model.Subject{Kind: model.KindCollection, Name: c.subject.Collection}, model.ActionDrop) {
		// The collection's drop removes the index with it; the drop step
		// names the index among its effects.
		return nil, nil, nil
	}
	switch c.value.Action {
	case model.ActionCreate:
		operation, err := create()
		return []model.Operation{operation}, nil, err
	case model.ActionDrop:
		before, err := model.DecodeIndex(c.value.Before)
		return []model.Operation{drop(before)}, nil, err
	case model.ActionReplace:
		// A replacement keeps the name, and the server refuses a second
		// index of one name (IndexKeySpecsConflict, 86), so the old index
		// goes first and the collection has neither for a moment.
		before, err := model.DecodeIndex(c.value.Before)
		if err != nil {
			return nil, nil, err
		}
		operation, err := create()
		first := drop(before)
		first.Rebuild = true
		return []model.Operation{first, operation}, nil, err
	default:
		before, err := model.DecodeIndex(c.value.Before)
		if err != nil {
			return nil, nil, err
		}
		after, err := model.DecodeIndex(c.value.After)
		if err != nil {
			return nil, nil, err
		}
		return indexModifications(c.subject, expect, before, after), nil, nil
	}
}

// collectionExpectation returns the precondition of an operation on an index
// of collection: the UUID of the collection the server holds, when it
// reported one. Execute requires the collection either way, so an index of
// a collection this plan creates expects nothing more.
func (r *run) collectionExpectation(collection string) (model.Expectation, *refusal) {
	subject := model.Subject{Kind: model.KindCollection, Name: collection}
	if observed, held := r.current[subject]; held && observed.Collection != nil {
		return model.Expectation{UUID: observedUUID(*observed.Collection)}, nil
	}
	if r.requested(subject, model.ActionCreate) {
		return model.Expectation{}, nil
	}
	if renamed, ok := r.renamedTo(collection); ok {
		// A rename keeps the collection's UUID.
		return model.Expectation{UUID: observedUUID(renamed)}, nil
	}
	return model.Expectation{}, refuse(protocol.PlanningDiagnostic_INVALID_SCHEMA,
		"the index's collection is neither on the server nor created by this plan, and createIndexes would create it implicitly")
}

// renamedTo returns the collection a rename of the request gives the name
// collection, as the server held it before the rename.
func (r *run) renamedTo(collection string) (model.Collection, bool) {
	for _, change := range r.request.GetChanges() {
		subject, err := model.ParseIdentity(change.GetSubject())
		if err != nil || subject.Kind != model.KindCollection {
			continue
		}
		decoded, err := model.DecodeChange(model.KindCollection, change.GetValue().GetValue().GetPayload())
		if err != nil || decoded.Action != model.ActionRename || decoded.To != collection {
			continue
		}
		if before, err := model.DecodeCollection(decoded.Before, model.Observed); err == nil {
			return before, true
		}
	}
	return model.Collection{}, false
}

// requested reports whether a change of the request takes action on subject.
func (r *run) requested(subject model.Subject, action string) bool {
	for _, change := range r.request.GetChanges() {
		changed, err := model.ParseIdentity(change.GetSubject())
		if err != nil || changed.Local() != subject {
			continue
		}
		kind, _ := objectKind(change.GetValue().GetValue().GetKind())
		decoded, err := model.DecodeChange(kind, change.GetValue().GetValue().GetPayload())
		if err == nil && decoded.Action == action {
			return true
		}
	}
	return false
}

// indexModifications plans the collMod commands of an index that keeps its
// key pattern: one for expireAfterSeconds and hidden, then the unique
// conversion, prepareUnique and unique as two commands, as MongoDB requires.
// prepareUnique left set by an earlier conversion is cleared when the
// declaration is not unique. Each command expects the specification the
// commands before it leave.
func indexModifications(subject model.Subject, expect model.Expectation, before, after model.Index) []model.Operation {
	var settings bson.D
	if seconds, ok := after.IntegerOption("expireAfterSeconds"); ok {
		if was, had := before.IntegerOption("expireAfterSeconds"); !had || was != seconds {
			settings = append(settings, bson.E{Key: "expireAfterSeconds", Value: seconds})
		}
	}
	if after.Flag("hidden") != before.Flag("hidden") {
		settings = append(settings, bson.E{Key: "hidden", Value: after.Flag("hidden")})
	}
	var bodies []bson.D
	if len(settings) != 0 {
		bodies = append(bodies, settings)
	}
	switch {
	case after.Flag("unique") && !before.Flag("unique"):
		if !before.Flag("prepareUnique") {
			bodies = append(bodies, bson.D{{Key: "prepareUnique", Value: true}})
		}
		bodies = append(bodies, bson.D{{Key: "unique", Value: true}})
	case before.Flag("prepareUnique") && !after.Flag("unique"):
		bodies = append(bodies, bson.D{{Key: "prepareUnique", Value: false}})
	}
	operations := make([]model.Operation, 0, len(bodies))
	state := before.Spec
	for _, body := range bodies {
		set, e := marshal(body), expect
		e.Index = state
		operations = append(operations, model.Operation{
			Op: model.OpModifyIndex, Collection: subject.Collection, Index: subject.Name, Body: set, Was: before.Spec, Expect: e,
		})
		state = model.IndexAfter(state, set)
	}
	return operations
}

// named returns an index specification that carries its name, as
// createIndexes requires. A declaration may leave the name to the subject.
func named(spec bson.Raw, name string) bson.Raw {
	if _, err := spec.LookupErr("name"); err == nil {
		return spec
	}
	elements, err := spec.Elements()
	if err != nil {
		return spec
	}
	d := make(bson.D, 0, len(elements)+1)
	for _, element := range elements {
		d = append(d, bson.E{Key: element.Key(), Value: element.Value()})
		if element.Key() == "key" {
			d = append(d, bson.E{Key: "name", Value: name})
		}
	}
	return marshal(d)
}
