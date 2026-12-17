package model

import (
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// Change actions.
const (
	// ActionCreate creates an object the server does not hold.
	ActionCreate = "create"
	// ActionDrop drops an object the declaration does not hold.
	ActionDrop = "drop"
	// ActionModify changes an object in place: collMod on a collection, a
	// view, or an index's expireAfterSeconds or hidden option.
	ActionModify = "modify"
	// ActionReplace drops an index and creates it again, for a difference
	// collMod cannot make.
	ActionReplace = "replace"
)

// Change is the payload of a CHANGE value: what to do to one object, the
// payload of its observed value before and its desired value after, and the
// projection fields that differ.
type Change struct {
	Action string
	// Before is the observed value's payload document; nil on create.
	Before bson.Raw
	// After is the desired value's payload document; nil on drop.
	After bson.Raw
	// Fields names the projection fields that differ, in order; empty on
	// create and drop.
	Fields []string
}

// Payload returns the provider payload of c.
func (c Change) Payload() ([]byte, error) {
	d := bson.D{{Key: "action", Value: c.Action}}
	if c.Before != nil {
		d = append(d, bson.E{Key: "before", Value: c.Before})
	}
	if c.After != nil {
		d = append(d, bson.E{Key: "after", Value: c.After})
	}
	if len(c.Fields) != 0 {
		d = append(d, bson.E{Key: "fields", Value: c.Fields})
	}
	return codec.EncodePayload(d)
}

// DecodeChange reads a change payload of an object kind and checks that its
// action is one the kind has and that before, after and fields agree with it:
// create has only after, drop only before, modify and replace both and at
// least one field.
func DecodeChange(kind string, payload []byte) (Change, error) {
	doc, err := codec.DecodePayload(payload)
	if err != nil {
		return Change{}, fmt.Errorf("%w: %w", ErrPayload, err)
	}
	if err := onlyKeys(doc, "action", "before", "after", "fields"); err != nil {
		return Change{}, err
	}
	action, ok := lookup(doc, "action")
	if !ok || action.Type != bson.TypeString {
		return Change{}, fmt.Errorf("%w: a change names its action", ErrPayload)
	}
	change := Change{Action: action.StringValue()}
	if before, ok := lookup(doc, "before"); ok {
		if change.Before, ok = before.DocumentOK(); !ok {
			return Change{}, fmt.Errorf("%w: before is a document", ErrPayload)
		}
	}
	if after, ok := lookup(doc, "after"); ok {
		if change.After, ok = after.DocumentOK(); !ok {
			return Change{}, fmt.Errorf("%w: after is a document", ErrPayload)
		}
	}
	if fields, ok := lookup(doc, "fields"); ok {
		array, isArray := fields.ArrayOK()
		if !isArray {
			return Change{}, fmt.Errorf("%w: fields is an array of names", ErrPayload)
		}
		values, err := array.Values()
		if err != nil {
			return Change{}, fmt.Errorf("%w: fields is an array of names", ErrPayload)
		}
		for _, name := range values {
			if name.Type != bson.TypeString {
				return Change{}, fmt.Errorf("%w: fields is an array of names", ErrPayload)
			}
			change.Fields = append(change.Fields, name.StringValue())
		}
	}
	if err := change.validate(kind); err != nil {
		return Change{}, err
	}
	return change, nil
}

func (c Change) validate(kind string) error {
	actions := []string{ActionCreate, ActionDrop, ActionModify}
	if kind == KindIndex {
		actions = append(actions, ActionReplace)
	}
	if !slices.Contains(actions, c.Action) {
		return fmt.Errorf("%w: the action is not one a %s change takes (%s)", ErrPayload, shortKind(kind), strings.Join(actions, ", "))
	}
	switch c.Action {
	case ActionCreate:
		if c.Before != nil || c.After == nil || len(c.Fields) != 0 {
			return fmt.Errorf("%w: a create carries the desired value alone", ErrPayload)
		}
	case ActionDrop:
		if c.Before == nil || c.After != nil || len(c.Fields) != 0 {
			return fmt.Errorf("%w: a drop carries the observed value alone", ErrPayload)
		}
	default:
		if c.Before == nil || c.After == nil || len(c.Fields) == 0 {
			return fmt.Errorf("%w: a %s carries both values and the fields that differ", ErrPayload, c.Action)
		}
	}
	return nil
}

// Semantics returns the change's effect, as the host's migration policy
// reads it before planning. It is read from the change's operands, not from
// its field list: creating a TTL index or shortening a TTL, lowering a capped
// limit, dropping a collection, and changing the validator of a collection
// whose constraint level the plan has to lower and restore are destructive.
func (c Change) Semantics(kind string) *protocol.ChangeSemantics {
	e := c.effect(kind)
	return &protocol.ChangeSemantics{
		Impact: e.impact, Reason: e.reason,
		ReplacesOwner: new(e.replaces),
		RemovesState:  new(e.removes),
		Access:        protocol.ChangeSemantics_UNCHANGED,
		AccessReason:  "a MongoDB " + shortKind(kind) + " grants and revokes no privilege",
	}
}

// effect is what a change does: its impact and the reason, whether it
// removes stored state and whether it replaces its object.
type effect struct {
	impact            protocol.ChangeSemantics_Impact
	reason            string
	removes, replaces bool
}

func (c Change) effect(kind string) effect {
	before, after := operand(c.Before, kind), operand(c.After, kind)
	switch c.Action {
	case ActionCreate:
		switch {
		case kind == KindIndex && hasField(after, "expireAfterSeconds"):
			return effect{protocol.ChangeSemantics_DESTRUCTIVE, "creates a TTL index, which deletes the documents it expires, existing ones included", true, false}
		case kind == KindIndex && trueField(after, "unique"):
			return effect{protocol.ChangeSemantics_BEHAVIORAL, "creates a unique index, which refuses duplicate writes and fails to build on duplicates", false, false}
		default:
			return effect{protocol.ChangeSemantics_ADDITIVE, "creates the " + shortKind(kind), false, false}
		}
	case ActionDrop:
		if kind == KindCollection {
			return effect{protocol.ChangeSemantics_DESTRUCTIVE, "drops the collection and every document in it", true, false}
		}
		return effect{protocol.ChangeSemantics_BEHAVIORAL, "drops the " + shortKind(kind) + "; no stored document is removed", false, false}
	case ActionReplace:
		if shortens(after, before, "expireAfterSeconds") {
			return effect{protocol.ChangeSemantics_DESTRUCTIVE, "builds the index again with a new or shorter TTL, which deletes documents", true, true}
		}
		return effect{protocol.ChangeSemantics_BEHAVIORAL, "drops the index and builds it again with the declared specification", false, true}
	}
	switch {
	case kind == KindIndex && shortens(after, before, "expireAfterSeconds"):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "a new or shorter TTL deletes documents; restoring it does not bring them back", true, false}
	case kind == KindCollection && (shortens(after, before, "size") || shortens(after, before, "max")):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "a lower capped limit removes the oldest documents", true, false}
	case kind == KindCollection && shortens(after, before, "expireAfterSeconds"):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "a new or shorter expiry deletes documents", true, false}
	case kind == KindCollection && ConstraintGap(before, after):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "the validator of a collection at the constraint level changes only after the level is " +
			"lowered to strict; enforcement is weaker until the plan restores it", false, false}
	}
	return effect{protocol.ChangeSemantics_BEHAVIORAL, "changes the " + shortKind(kind) + " in place", false, false}
}

// operand returns what a change operand holds of its object: a collection's
// or a view's options, an index's specification.
func operand(payload bson.Raw, kind string) bson.Raw {
	key := "options"
	if kind == KindIndex {
		key = "spec"
	}
	v, ok := lookup(payload, key)
	if !ok || v.Type != bson.TypeEmbeddedDocument {
		return nil
	}
	return v.Document()
}

// ConstraintGap reports whether changing a collection from the before
// options to the after options passes through strict: both are at the
// constraint level, and the validator differs, which MongoDB 9.0 refuses to
// change while the level is constraint.
func ConstraintGap(before, after bson.Raw) bool {
	return stringField(before, "validationLevel") == ValidationConstraint && stringField(after, "validationLevel") == ValidationConstraint &&
		!SameDocument(validatorOf(before), validatorOf(after))
}

// validatorOf returns a collection's validator, the empty document when it
// has none.
func validatorOf(options bson.Raw) bson.Raw {
	if v, ok := lookup(options, "validator"); ok && v.Type == bson.TypeEmbeddedDocument {
		return v.Document()
	}
	return emptyDocument
}
