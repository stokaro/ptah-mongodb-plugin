// Package reverse undoes the changes the comparison returns, offline, so
// that a generated migration has a down file. The reverse of a change is a
// change of the same kind that the planner plans as any other: the reverse
// of a creation drops what it created, the reverse of a drop creates the
// definition it dropped, and the reverse of a change from one definition to
// another changes it back; the reverse of a rename renames the collection
// back to the name it had. Each reverse change names the state the forward
// change leaves, which the reverse plan reads as the current state, and
// what the reverse cannot recover: documents a drop, a TTL or a capped
// limit removed are gone, and a reverse restores definitions only.
package reverse

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// ErrRequest marks a reversal request whose change is not a valid change of
// the provider's models.
var ErrRequest = errors.New("invalid MongoDB reversal request")

// Reverser undoes the changes of one provider.
type Reverser struct {
	// ProviderID is the provider identifier the reverse values carry.
	ProviderID string
}

// Reverse returns one reverse change per change of request, in order. A
// change it cannot read fails the whole call.
func (r Reverser) Reverse(request *protocol.ReverseChangesRequest) (*protocol.ReversedChanges, error) {
	result := &protocol.ReversedChanges{Complete: true}
	for i, change := range request.GetChanges() {
		reversed, err := r.reverse(strconv.Itoa(i), change)
		if err != nil {
			return nil, fmt.Errorf("%w: change %d: %w", ErrRequest, i, err)
		}
		result.Changes = append(result.Changes, reversed)
	}
	return result, nil
}

func (r Reverser) reverse(id string, input *protocol.PlanningChange) (*protocol.ReversedChange, error) {
	envelope := input.GetValue().GetValue()
	subject, err := model.ParseIdentity(input.GetSubject())
	if err != nil {
		return nil, err
	}
	if envelope.GetKind() != model.ChangeKind(subject.Kind) {
		return nil, errors.New("the change is not of its subject's change kind")
	}
	forward, err := compare.ReadChange(subject, envelope.GetPayload())
	if err != nil {
		return nil, err
	}
	left, err := leaves(subject, forward)
	if err != nil {
		return nil, err
	}
	result := &protocol.ReversedChange{Subject: proto.CloneOf(input.GetSubject()), Limitations: limitations(subject, forward)}
	state := &protocol.ForwardState{Placement: protocol.ForwardState_OBJECT, Kind: subject.Kind}
	if left != nil {
		if state.Value, err = r.value("left "+id, protocol.ValueInput_OBSERVED, subject.Kind, envelope, left); err != nil {
			return nil, err
		}
	}
	result.ForwardState = []*protocol.ForwardState{state}
	backward, strategy, err := undo(subject, forward, left)
	if err != nil {
		return nil, err
	}
	result.Strategy = strategy
	if backward == nil {
		result.Limitations = append(result.Limitations,
			"the forward change clears server state that a declaration cannot write back ("+strings.Join(forward.Fields, ", ")+"), so the rollback leaves it cleared")
		return result, nil
	}
	payload, err := backward.Payload()
	if err != nil {
		return nil, err
	}
	if result.Value, err = r.value("reverse "+id, protocol.ValueInput_CHANGE, envelope.GetKind(), envelope, payload); err != nil {
		return nil, err
	}
	return result, nil
}

// value normalizes payload as a value of kind and representation, owned by
// what the forward change's value names. A forward state and a reverse
// change have IDs of their own, since a planning request holds both.
func (r Reverser) value(id string, representation protocol.ValueInput_Representation, kind string, forward *protocol.Envelope, payload []byte) (*protocol.NormalizedValue, error) {
	subject, err := model.ParseReference(forward.GetOwner())
	if err != nil {
		return nil, err
	}
	envelope := values.Envelope(r.ProviderID, representation, kind, subject, payload)
	envelope.Owner = proto.CloneOf(forward.GetOwner())
	return values.Normalize(&protocol.ValueInput{Id: id, Representation: representation, Value: envelope})
}

// leaves returns the observed payload of the object the forward change
// leaves at its subject, or nil when it leaves none. It is predicted from
// the declaration the change applies: a collection the server has not
// created yet has no UUID to predict, and an index the server builds names
// the collation it inherits, which a declaration can leave out.
func leaves(subject model.Subject, change model.Change) ([]byte, error) {
	if change.Action == model.ActionDrop {
		return nil, nil
	}
	switch subject.Kind {
	case model.KindCollection:
		after, err := model.DecodeCollection(change.After, model.Desired)
		if err != nil {
			return nil, err
		}
		kind := "collection"
		if after.Shape() == model.ShapeTimeSeries {
			kind = "timeseries"
		}
		// What the declaration owns and where it came from are not
		// observed: the server holds a collection with its options.
		after.AllIndexes, after.RenamedFrom = false, ""
		after.Observed = &model.CollectionObservation{Type: kind}
		return after.Payload()
	case model.KindView:
		return change.After, nil
	default:
		after, err := model.DecodeIndex(change.After)
		if err != nil {
			return nil, err
		}
		spec := named(after.Spec, subject.Name)
		if change.Before != nil && after.Collation() == nil {
			// The index keeps its collection, and so the collation it
			// inherits.
			before, err := model.DecodeIndex(change.Before)
			if err != nil {
				return nil, err
			}
			spec = withCollation(spec, before.Collation())
		}
		return model.Index{Spec: spec}.Payload()
	}
}

// undo returns the change that turns what the forward change leaves back
// into what it found, and the strategy of the reverse, or a nil change when
// nothing a declaration writes differs.
func undo(subject model.Subject, forward model.Change, left []byte) (*model.Change, string, error) {
	label := label(subject.Kind)
	switch forward.Action {
	case model.ActionCreate:
		return &model.Change{Action: model.ActionDrop, Before: left}, "drop the " + label + " the forward change creates", nil
	case model.ActionDrop:
		restored, err := model.DesiredPayload(subject, forward.Before)
		if err != nil {
			return nil, "", err
		}
		return &model.Change{Action: model.ActionCreate, After: restored}, "create the " + label + " the forward change drops, from its definition", nil
	}
	back, err := restoring(subject, forward, left)
	if err != nil {
		return nil, "", err
	}
	restored, desired, current := back.payload, back.desired, back.current
	fields := model.DifferingFields(desired.Project(), current.Project())
	if forward.Action == model.ActionRename {
		strategy := fmt.Sprintf("rename the collection back to %q", forward.From)
		if len(fields) != 0 {
			strategy += ", and change it back in place"
		}
		return &model.Change{Action: model.ActionRename, Before: left, After: restored, Fields: fields, From: forward.To, To: forward.From}, strategy, nil
	}
	if len(fields) == 0 {
		return nil, "nothing to run: the definition the forward change found is the one it leaves", nil
	}
	action, strategy := model.ActionModify, "change the "+label+" back in place"
	if subject.Kind == model.KindIndex && (forward.Action == model.ActionReplace || !model.InPlace(*desired.Index, *current.Index)) {
		action, strategy = model.ActionReplace, "drop the index and create it again with the specification the forward change found"
	}
	return &model.Change{Action: action, Before: left, After: restored, Fields: fields}, strategy, nil
}

// restoration is what a reverse change restores: the declaration of what
// the forward change found, that declaration read, and what the forward
// change leaves, read.
type restoration struct {
	payload          []byte
	desired, current model.Object
}

// restoring returns the restoration of the forward change of subject, which
// leaves the observed payload left.
func restoring(subject model.Subject, forward model.Change, left []byte) (restoration, error) {
	restored, err := model.DesiredPayload(subject, forward.Before)
	if err != nil {
		return restoration{}, err
	}
	desired, err := model.DecodeObject(subject, restored, model.Desired)
	if err != nil {
		return restoration{}, err
	}
	current, err := model.DecodeObject(subject, left, model.Observed)
	if err != nil {
		return restoration{}, err
	}
	return restoration{payload: restored, desired: desired, current: current}, nil
}

// limitations are what the reverse of a change cannot recover: the
// documents the forward change removes, and the indexes of a time-series
// collection, which the provider does not model.
func limitations(subject model.Subject, forward model.Change) []string {
	var out []string
	if forward.Semantics(subject.Kind).GetRemovesState() {
		out = append(out, "documents the forward change removes are not restored; the rollback restores definitions only")
	}
	if subject.Kind == model.KindCollection && forward.Action == model.ActionDrop {
		if before, err := model.DecodeCollection(forward.Before, model.Observed); err == nil && before.Shape() == model.ShapeTimeSeries {
			out = append(out, "indexes of a time-series collection are not modeled, so the rollback does not create them again")
		}
	}
	return out
}

func label(kind string) string {
	switch kind {
	case model.KindCollection:
		return "collection"
	case model.KindView:
		return "view"
	default:
		return "index"
	}
}

// named returns an index specification that carries its name, as the
// server reports it.
func named(spec bson.Raw, name string) bson.Raw {
	if _, err := spec.LookupErr("name"); err == nil {
		return spec
	}
	return with(spec, "name", name)
}

// withCollation returns spec with collation, when there is one.
func withCollation(spec, collation bson.Raw) bson.Raw {
	if collation == nil {
		return spec
	}
	return with(spec, "collation", collation)
}

// with returns doc with one more field.
func with(doc bson.Raw, key string, value any) bson.Raw {
	elements, err := doc.Elements()
	if err != nil {
		return doc
	}
	d := make(bson.D, 0, len(elements)+1)
	for _, element := range elements {
		d = append(d, bson.E{Key: element.Key(), Value: element.Value()})
	}
	raw, err := bson.Marshal(append(d, bson.E{Key: key, Value: value}))
	if err != nil {
		return doc
	}
	return raw
}
