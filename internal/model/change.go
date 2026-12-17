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

// Semantics returns what c does to its object, for a host deciding whether
// to apply it. Dropping a collection removes its documents; dropping a view
// or an index removes no stored data but changes what queries see or how
// fast they run; replacing an index rebuilds it under the same name.
// Changing a capped collection's size or max may remove its oldest
// documents, so such a modify is destructive whichever way it goes.
func (c Change) Semantics(kind string) *protocol.ChangeSemantics {
	semantics := &protocol.ChangeSemantics{
		ReplacesOwner: new(false),
		RemovesState:  new(false),
		Access:        protocol.ChangeSemantics_UNCHANGED,
		AccessReason:  "a MongoDB " + shortKind(kind) + " grants and revokes no privilege",
	}
	switch c.Action {
	case ActionCreate:
		semantics.Impact = protocol.ChangeSemantics_ADDITIVE
		semantics.Reason = "creates the " + shortKind(kind)
	case ActionDrop:
		if kind == KindCollection {
			semantics.Impact = protocol.ChangeSemantics_DESTRUCTIVE
			semantics.RemovesState = new(true)
			semantics.Reason = "drops the collection and every document in it"
		} else {
			semantics.Impact = protocol.ChangeSemantics_BEHAVIORAL
			semantics.Reason = "drops the " + shortKind(kind) + "; no stored document is removed"
		}
	case ActionModify:
		if kind == KindCollection && (slices.Contains(c.Fields, "size") || slices.Contains(c.Fields, "max")) {
			semantics.Impact = protocol.ChangeSemantics_DESTRUCTIVE
			semantics.RemovesState = new(true)
			semantics.Reason = "changes the capped collection's size or document limit; a lower limit removes the oldest documents"
		} else {
			semantics.Impact = protocol.ChangeSemantics_BEHAVIORAL
			semantics.Reason = "changes the " + shortKind(kind) + " in place"
		}
	case ActionReplace:
		semantics.Impact = protocol.ChangeSemantics_BEHAVIORAL
		semantics.ReplacesOwner = new(true)
		semantics.Reason = "drops the index and builds it again with the declared specification"
	default:
		semantics.Impact = protocol.ChangeSemantics_BEHAVIORAL
		semantics.Reason = "changes the " + shortKind(kind) + " in place"
	}
	return semantics
}
