package model

import (
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Object is one decoded value of an object kind: exactly one of Collection,
// View and Index is set, the one Subject.Kind names.
type Object struct {
	Subject    Subject
	Collection *Collection
	View       *View
	Index      *Index
}

// Side says where a value comes from: a declaration or the server.
type Side int

// Sides.
const (
	// Desired is a declared value.
	Desired Side = iota
	// Observed is a value inspection read from the server.
	Observed
)

// DecodeObject reads the payload of an object of subject's kind from side.
// A desired value is also checked as a declaration: what MongoDB would
// refuse and what the server owns are refused.
func DecodeObject(subject Subject, payload []byte, side Side) (Object, error) {
	observed := side == Observed
	object := Object{Subject: subject}
	switch subject.Kind {
	case KindCollection:
		collection, err := DecodeCollection(payload, side)
		if err != nil {
			return Object{}, err
		}
		if !observed {
			if err := collection.ValidateDeclaration(); err != nil {
				return Object{}, err
			}
		}
		object.Collection = &collection
	case KindView:
		view, err := DecodeView(payload)
		if err != nil {
			return Object{}, err
		}
		if !observed {
			if err := view.ValidateDeclaration(); err != nil {
				return Object{}, err
			}
		}
		object.View = &view
	case KindIndex:
		index, err := DecodeIndex(payload)
		if err != nil {
			return Object{}, err
		}
		if observed && index.Name() != subject.Name {
			return Object{}, fmt.Errorf("%w: the observed index is named %q, not %q", ErrPayload, index.Name(), subject.Name)
		}
		if !observed {
			if err := index.ValidateDeclaration(subject.Name); err != nil {
				return Object{}, err
			}
		}
		object.Index = &index
	default:
		return Object{}, fmt.Errorf("%w: kind %q is not a MongoDB object kind", ErrReference, subject.Kind)
	}
	return object, nil
}

// Project returns the canonical comparison projection of o, the one the
// normalization reply carries. An index is projected with its own collation
// alone; a comparison projects it again with its collection's collation.
func (o Object) Project() bson.Raw {
	switch {
	case o.Collection != nil:
		return o.Collection.Project()
	case o.View != nil:
		return o.View.Project()
	default:
		return o.Index.Project(nil).Doc
	}
}
