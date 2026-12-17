package plan

import (
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// order adds the dependencies between the steps of different changes:
//
//   - a collection or a view is created before the indexes of the
//     collection are created and before a view that reads it is created or
//     changed;
//   - a view is dropped or changed before the namespaces it read are
//     dropped;
//   - a collection is renamed before the indexes under its new name change
//     and before a view that reads the new name is created or changed, and
//     after the indexes under its old name change: a rename moves the
//     indexes with the collection;
//   - on one collection, an index is dropped before another of the same key
//     pattern is created, and created before one of another key pattern is
//     dropped, so a renamed index keeps its collection covered when the
//     server lets both exist.
//
// The coexistence rule is deliberately narrow: the server refuses a second
// index of one key pattern that differs only by name (IndexOptionsConflict,
// 85) and accepts one that differs by unique or partialFilterExpression,
// measured on 8.0.40 and 9.0.9. The plan does not model which options allow
// it, so an index of a key pattern another index of the plan drops always
// waits for that drop.
func (r *run) order() {
	for _, later := range r.changes {
		for _, earlier := range r.changes {
			if earlier != later && len(earlier.steps) != 0 && len(later.steps) != 0 && r.precedes(earlier, later) {
				r.edges = append(r.edges, [2]*step{earlier.steps[len(earlier.steps)-1], later.steps[0]})
			}
		}
	}
}

// precedes reports whether every step of earlier runs before the first step
// of later.
func (r *run) precedes(earlier, later *change) bool {
	switch {
	case earlier.value.Action == model.ActionRename:
		return r.needs(later, earlier.value.To) || later.subject.Kind == model.KindIndex && later.subject.Collection == earlier.value.To
	case later.value.Action == model.ActionRename:
		return earlier.subject.Kind == model.KindIndex && earlier.subject.Collection == later.value.From
	case earlier.value.Action == model.ActionCreate && earlier.subject.Kind != model.KindIndex:
		return r.needs(later, earlier.subject.Name)
	case later.value.Action == model.ActionDrop && later.subject.Kind != model.KindIndex && earlier.subject.Kind == model.KindView:
		return earlier.value.Action != model.ActionCreate && readsNamespace(earlier.value.Before, later.subject.Name)
	case earlier.subject.Kind == model.KindIndex && later.subject.Kind == model.KindIndex && earlier.subject.Collection == later.subject.Collection:
		return indexPrecedes(earlier, later)
	default:
		return false
	}
}

// indexPrecedes orders two index changes of one collection. A drop runs
// before the creation of an index of its key pattern, since the server
// refuses two indexes that differ only by name, and a creation runs before
// the drop of an index of another key pattern, so queries keep an index
// meanwhile.
func indexPrecedes(earlier, later *change) bool {
	if earlier.value.Action == model.ActionDrop && later.value.Action == model.ActionCreate {
		created, dropped := indexKey(later.value.After), indexKey(earlier.value.Before)
		return created != nil && slices.Equal(created, dropped)
	}
	created, dropped := indexKey(earlier.value.After), indexKey(later.value.Before)
	return earlier.value.Action == model.ActionCreate && later.value.Action == model.ActionDrop && created != nil && !slices.Equal(created, dropped)
}

// needs reports whether a change reads the namespace name once it is made:
// an index of the collection, or a view that reads it.
func (r *run) needs(c *change, name string) bool {
	switch {
	case c.value.Action == model.ActionDrop:
		return false
	case c.subject.Kind == model.KindIndex:
		return c.subject.Collection == name
	case c.subject.Kind == model.KindView:
		return readsNamespace(c.value.After, name)
	default:
		return false
	}
}

// readsNamespace reports whether a view payload reads name.
func readsNamespace(payload bson.Raw, name string) bool {
	view, err := model.DecodeView(payload)
	if err != nil {
		return false
	}
	dependencies, err := model.ViewDependencies(view.Options)
	return err == nil && slices.Contains(dependencies.Names, name)
}

// indexKey returns the projected key pattern of an index payload, in which
// 1 and 1.0 are one key, or nil.
func indexKey(payload bson.Raw) []byte {
	if payload == nil {
		return nil
	}
	index, err := model.DecodeIndex(payload)
	if err != nil {
		return nil
	}
	return index.Project(nil).Doc.Lookup("key").Value
}
