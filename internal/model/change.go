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
	// collMod cannot make. It is the one change that replaces its object
	// (ReplacesOwner), and an index is the one kind it takes. A host
	// replaces a collection as a leaf object, since its indexes name it by
	// namespace path rather than as their parent, so a replacement of a
	// collection would have to plan the creation of every index its drop
	// removes. The provider plans none: a collection difference collMod
	// cannot make, such as its shape or its collation, is undecided, and a
	// view's collation likewise.
	ActionReplace = "replace"
	// ActionRename renames a collection in its database and then changes
	// what differs in place.
	ActionRename = "rename"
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
	// create and drop, and on a rename that changes nothing else.
	Fields []string
	// From and To are a rename's collection names, in the same database:
	// the collection Before describes, and the name After declares. The
	// change's subject is one of them. Empty on every other action.
	From, To string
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
	if c.Action == ActionRename {
		d = append(d, bson.E{Key: "from", Value: c.From}, bson.E{Key: "to", Value: c.To})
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
	if err := onlyKeys(doc, "action", "before", "after", "fields", "from", "to"); err != nil {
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
	for key, target := range map[string]*string{"from": &change.From, "to": &change.To} {
		if v, ok := lookup(doc, key); ok {
			if *target, ok = v.StringValueOK(); !ok {
				return Change{}, fmt.Errorf("%w: %s is a collection name", ErrPayload, key)
			}
		}
	}
	if err := change.validate(kind); err != nil {
		return Change{}, err
	}
	return change, nil
}

func (c Change) validate(kind string) error {
	actions := []string{ActionCreate, ActionDrop, ActionModify}
	switch kind {
	case KindIndex:
		actions = append(actions, ActionReplace)
	case KindCollection:
		actions = append(actions, ActionRename)
	}
	if !slices.Contains(actions, c.Action) {
		return fmt.Errorf("%w: the action is not one a %s change takes (%s)", ErrPayload, shortKind(kind), strings.Join(actions, ", "))
	}
	if err := c.validateNames(); err != nil {
		return err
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
	case ActionRename:
		return c.validateRename()
	default:
		if c.Before == nil || c.After == nil || len(c.Fields) == 0 {
			return fmt.Errorf("%w: a %s carries both values and the fields that differ", ErrPayload, c.Action)
		}
	}
	return nil
}

// validateRename refuses a rename without both values, or whose names are
// not two collection names a rename may move between.
func (c Change) validateRename() error {
	if c.Before == nil || c.After == nil || c.From == "" || c.To == "" {
		return fmt.Errorf("%w: a rename carries both values and both names", ErrPayload)
	}
	if err := ValidateRenameName(c.From); err != nil {
		return err
	}
	if err := ValidateRenameName(c.To); err != nil {
		return err
	}
	if c.From == c.To {
		return fmt.Errorf("%w: a rename moves a collection to another name", ErrPayload)
	}
	return nil
}

// validateNames refuses names on any action but a rename.
func (c Change) validateNames() error {
	if c.Action != ActionRename && (c.From != "" || c.To != "") {
		return fmt.Errorf("%w: only a rename names a collection's old and new name", ErrPayload)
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
		return createEffect(kind, after)
	case ActionDrop:
		return dropEffect(kind, before)
	case ActionRename:
		// What the rename changes besides the name is rated as a modify
		// rates it, from the operands.
		if changed := (Change{Action: ActionModify, Before: c.Before, After: c.After}).effect(kind); changed.impact == protocol.ChangeSemantics_DESTRUCTIVE {
			return effect{changed.impact, "renames the collection, and " + changed.reason, changed.removes, false}
		}
		return effect{protocol.ChangeSemantics_BEHAVIORAL, "renames the collection in its database; a reader or writer of the old name finds no collection", false, false}
	case ActionReplace:
		// The replacement drops the index first, so until the new one is
		// built the collection has neither: what the old one enforced
		// lapses for that window.
		switch {
		case shortens(after, before, "expireAfterSeconds"):
			return effect{protocol.ChangeSemantics_DESTRUCTIVE, "builds the index again with a new or shorter TTL, which deletes documents", true, true}
		case trueField(before, "unique"):
			return effect{protocol.ChangeSemantics_DESTRUCTIVE, "drops a unique index and builds it again: until the build ends the server accepts " +
				"documents that share its key, and a build over them fails", false, true}
		case hasField(before, "expireAfterSeconds"):
			return effect{protocol.ChangeSemantics_DESTRUCTIVE, "drops a TTL index and builds it again: documents do not expire until the build ends, " +
				"or at all when the new index has no TTL", false, true}
		}
		return effect{protocol.ChangeSemantics_BEHAVIORAL, "drops the index and builds it again with the declared specification; queries have neither " +
			"index until the build ends", false, true}
	}
	return modifyEffect(kind, before, after)
}

// createEffect is the effect of creating an object of kind with the after
// operand.
func createEffect(kind string, after bson.Raw) effect {
	switch {
	case kind == KindIndex && hasField(after, "expireAfterSeconds"):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "creates a TTL index, which deletes the documents it expires, existing ones included", true, false}
	case kind == KindIndex && trueField(after, "unique"):
		return effect{protocol.ChangeSemantics_BEHAVIORAL, "creates a unique index, which refuses duplicate writes and fails to build on duplicates", false, false}
	default:
		return effect{protocol.ChangeSemantics_ADDITIVE, "creates the " + shortKind(kind), false, false}
	}
}

// dropEffect is the effect of dropping an object of kind that holds the
// before operand.
func dropEffect(kind string, before bson.Raw) effect {
	switch {
	case kind == KindCollection:
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "drops the collection and every document in it", true, false}
	case kind == KindIndex && trueField(before, "unique"):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "drops a unique index: the server stops refusing documents that share its key", false, false}
	case kind == KindIndex && hasField(before, "expireAfterSeconds"):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "drops a TTL index: documents stop expiring, so data the retention removes is kept", false, false}
	}
	return effect{protocol.ChangeSemantics_BEHAVIORAL, "drops the " + shortKind(kind) + "; no stored document is removed", false, false}
}

// modifyEffect is the effect of changing an object of kind in place, from
// the before operand to the after one.
func modifyEffect(kind string, before, after bson.Raw) effect {
	switch {
	case kind == KindIndex && shortens(after, before, "expireAfterSeconds"):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "a new or shorter TTL deletes documents; restoring it does not bring them back", true, false}
	case kind == KindCollection && (shortens(after, before, "size") || shortens(after, before, "max")):
		return effect{protocol.ChangeSemantics_DESTRUCTIVE, "a lower capped limit removes the oldest documents", true, false}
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
