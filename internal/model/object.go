package model

import (
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// Object is one decoded value of an object kind: exactly one of Collection,
// View and Index is set, the one Subject.Kind names, or none when the value
// declares the object absent.
type Object struct {
	Subject    Subject
	Collection *Collection
	View       *View
	Index      *Index
	// Absent is set on a desired value that declares the object must not
	// exist. It carries no definition.
	Absent bool
}

// absentField is the only field of an absent value's payload.
const absentField = "absent"

// AbsentPayload returns the payload of a desired value that declares its
// object absent: {absent: true}, the same for every kind. A declaration
// states absence as a value rather than as coverage, since a host reads
// the values a source declares and may never ask for its coverage.
func AbsentPayload() ([]byte, error) {
	return codec.EncodePayload(bson.D{{Key: absentField, Value: true}})
}

// absentValue reports whether payload is an absent value. A payload that
// names absent with anything beside it, or with another value than true,
// is refused.
func absentValue(payload []byte) (bool, error) {
	doc, err := codec.DecodePayload(payload)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrPayload, err)
	}
	value, named := lookup(doc, absentField)
	if !named {
		return false, nil
	}
	if flag, ok := value.BooleanOK(); !ok || !flag || len(elements(doc)) != 1 {
		return false, fmt.Errorf("%w: an absent value is {absent: true} and carries nothing else", ErrPayload)
	}
	return true, nil
}

// absentObject reports whether payload declares subject's object absent,
// and refuses an absent value that side or the object cannot carry.
func absentObject(subject Subject, payload []byte, side Side) (bool, error) {
	absent, err := absentValue(payload)
	switch {
	case err != nil || !absent:
		return false, err
	case side == Observed:
		return false, fmt.Errorf("%w: an observed value is never absent; the server holds the object it describes", ErrPayload)
	case subject.Kind == KindIndex && subject.Name == IDIndexName:
		return false, fmt.Errorf("%w: the %s index exists with its collection and is never declared absent", ErrDeclaration, IDIndexName)
	case !slices.Contains(ObjectKinds, subject.Kind):
		return false, fmt.Errorf("%w: kind %q is not a MongoDB object kind", ErrReference, subject.Kind)
	}
	return true, nil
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
	absent, err := absentObject(subject, payload, side)
	switch {
	case err != nil:
		return Object{}, err
	case absent:
		object.Absent = true
		return object, nil
	}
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
	case o.Absent:
		absent, _ := bson.Marshal(bson.D{{Key: absentField, Value: true}})
		return absent
	case o.Collection != nil:
		return o.Collection.Project()
	case o.View != nil:
		return o.View.Project()
	default:
		return o.Index.Project(nil).Doc
	}
}
