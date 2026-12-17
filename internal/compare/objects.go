package compare

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// collectionModifiable are the collection options collMod changes in place.
var collectionModifiable = []string{"validator", "validationLevel", "validationAction", "changeStreamPreAndPostImages", "prepareConstraintValidationLevel"}

// cappedModifiable are the options collMod changes in place on a capped
// collection: cappedSize and cappedMax set size and max, measured on 8.0.40
// and 9.0.9.
var cappedModifiable = append(slices.Clone(collectionModifiable), "size", "max")

// viewModifiable are the view options collMod changes in place.
var viewModifiable = []string{"viewOn", "pipeline"}

// indexModifiable are the index options collMod changes in place on an
// index that keeps its key pattern: expireAfterSeconds, which it sets on an
// index without one too, hidden, and unique, which it turns on through
// prepareUnique and never off.
var indexModifiable = []string{"expireAfterSeconds", "hidden", "unique", "prepareUnique"}

func (r *comparison) comparePair(subject model.Subject, desired, current entry) {
	switch subject.Kind {
	case model.KindCollection:
		r.compareCollections(subject, *desired.object.Collection, *current.object.Collection, desired, current)
	case model.KindView:
		fields := differingFields(desired.object.View.Project(), current.object.View.Project())
		r.decide(subject, fields, viewModifiable, desired, current, "a view's collation cannot change; drop the view and create it again")
	case model.KindIndex:
		r.compareIndexes(subject, *desired.object.Index, *current.object.Index, desired, current)
	}
}

func (r *comparison) compareCollections(subject model.Subject, desired, current model.Collection, desiredEntry, currentEntry entry) {
	if desired.Shape() != current.Shape() {
		r.undecide(subject, fmt.Sprintf("the server holds a %s collection and the declaration a %s one; a collection's shape cannot change in place",
			current.Shape(), desired.Shape()))
		return
	}
	fields := differingFields(desired.Project(), current.Project())
	if len(fields) != 0 && desired.Shape() == model.ShapeTimeSeries {
		r.undecide(subject, "time-series collection options are not changed: "+strings.Join(fields, ", "))
		return
	}
	modifiable := collectionModifiable
	if desired.Shape() == model.ShapeCapped {
		modifiable = cappedModifiable
	}
	r.decide(subject, fields, modifiable, desiredEntry, currentEntry,
		"collMod cannot change "+strings.Join(withoutAll(fields, modifiable), ", ")+" of an existing "+string(desired.Shape())+" collection")
}

// decide plans a modify change when every differing field is modifiable,
// and is undecided with reason otherwise.
func (r *comparison) decide(subject model.Subject, fields, modifiable []string, desired, current entry, reason string) {
	if len(fields) == 0 {
		return
	}
	if len(withoutAll(fields, modifiable)) != 0 {
		r.undecide(subject, reason)
		return
	}
	r.plan(subject, model.Change{Action: model.ActionModify, Before: current.payload, After: desired.payload, Fields: fields})
}

func (r *comparison) compareIndexes(subject model.Subject, desired, current model.Index, desiredEntry, currentEntry entry) {
	inherited, inheritedKnown := r.collectionCollation(subject)
	desiredProjection := desired.Project(inherited)
	fields := differingFields(desiredProjection.Doc, current.Project(nil).Doc)
	for _, version := range model.GeneratedVersionFields {
		declared, ok := desired.IntegerOption(version)
		observed, _ := current.IntegerOption(version)
		if ok && declared != observed {
			fields = append(fields, version)
		}
	}
	switch {
	case len(fields) == 0:
		return
	case current.Clustered():
		r.undecide(subject, "the clustered index is its collection's clusteredIndex option and cannot change on its own")
	case desired.Collation() == nil && r.collationConflict(subject):
		r.undecide(subject, inheritedConflict)
	case subject.Name == model.IDIndexName:
		r.undecide(subject, "the _id index cannot change; its collation is the collection's")
	case r.timeSeriesCollection(subject):
		r.undecide(subject, "indexes of a time-series collection are not changed")
	case slices.Equal(fields, []string{"collation"}) && desired.Collation() == nil && !inheritedKnown:
		r.undecide(subject, "the index takes its collection's default collation, which this comparison does not carry")
	case slices.Equal(fields, []string{"collation"}) && r.collationDefaultsOnly(desiredProjection, current):
		r.undecide(subject, "the collations differ only in fields the declaration leaves to the locale's defaults ("+
			strings.Join(desiredProjection.CollationDefaulted, ", ")+"); declare them explicitly")
	case len(withoutAll(fields, indexModifiable)) == 0 && inPlace(desired, current):
		r.plan(subject, model.Change{Action: model.ActionModify, Before: currentEntry.payload, After: desiredEntry.payload, Fields: fields})
	default:
		r.plan(subject, model.Change{Action: model.ActionReplace, Before: currentEntry.payload, After: desiredEntry.payload, Fields: fields})
	}
}

// inPlace reports whether collMod can turn the current index into the
// desired one: it sets expireAfterSeconds and does not remove it, and it
// makes an index unique and never the reverse.
func inPlace(desired, current model.Index) bool {
	_, declared := desired.IntegerOption("expireAfterSeconds")
	_, observed := current.IntegerOption("expireAfterSeconds")
	return (declared || !observed) && (desired.Flag("unique") || !current.Flag("unique"))
}

// collationDefaultsOnly reports whether the projected collations differ
// only in fields the declaration left to collationDefaults.
func (r *comparison) collationDefaultsOnly(desired model.IndexProjection, current model.Index) bool {
	declared, _ := desired.Doc.Lookup("collation").DocumentOK()
	observed, _ := current.Project(nil).Doc.Lookup("collation").DocumentOK()
	if declared == nil || observed == nil {
		return false
	}
	differing := differingFields(declared, observed)
	return len(withoutAll(differing, desired.CollationDefaulted)) == 0
}

// collectionCollation returns the default collation of the collection an
// index belongs to, the declared collection's when the declaration has it
// and the observed one's otherwise, and whether either side carries the
// collection.
func (r *comparison) collectionCollation(subject model.Subject) (bson.Raw, bool) {
	owner := model.Subject{Kind: model.KindCollection, Database: subject.Database, Name: subject.Collection}
	if desired, ok := r.desired.objects[owner]; ok {
		return desired.object.Collection.Collation(), true
	}
	if current, ok := r.current.objects[owner]; ok {
		return current.object.Collection.Collation(), true
	}
	return nil, false
}

// inheritedConflict is the reason an index that inherits its collection's
// collation is undecided when the collection's collation differs between
// the sides: createIndexes takes the collation the server's collection
// has, and collMod cannot change it to the declared one.
const inheritedConflict = "the index inherits its collection's collation, which differs between the declaration and the server"

// collationConflict reports whether the index's collection is on both sides
// with collations that project differently.
func (r *comparison) collationConflict(subject model.Subject) bool {
	owner := model.Subject{Kind: model.KindCollection, Database: subject.Database, Name: subject.Collection}
	desired, declared := r.desired.objects[owner]
	current, held := r.current.objects[owner]
	return declared && held &&
		!bytes.Equal(model.ProjectCollation(desired.object.Collection.Collation()).Doc, model.ProjectCollation(current.object.Collection.Collation()).Doc)
}

func (r *comparison) timeSeriesCollection(subject model.Subject) bool {
	owner := model.Subject{Kind: model.KindCollection, Database: subject.Database, Name: subject.Collection}
	for _, objects := range []map[model.Subject]entry{r.current.objects, r.desired.objects} {
		if collection, ok := objects[owner]; ok && collection.object.Collection.Shape() == model.ShapeTimeSeries {
			return true
		}
	}
	return false
}

func (r *comparison) compareDesiredOnly(subject model.Subject, desired entry) {
	state := knowledge(r.current.coverage, subject.Kind, subject.Identity(), r.database)
	if !known(state.GetState()) {
		r.undecide(subject, "the server was not inspected for it: "+state.GetReason())
		return
	}
	switch subject.Kind {
	case model.KindCollection, model.KindView:
		if model.ProtectedCollection(subject.Name) {
			r.undecide(subject, "the name belongs to MongoDB's own collections")
			return
		}
		if other, taken := r.namespaceTaken(subject); taken {
			r.undecide(subject, "the server holds a "+other+" of that name")
			return
		}
	case model.KindIndex:
		switch verdict, reason := r.indexCreatable(subject); verdict {
		case implicit:
			return
		case undecidable:
			r.undecide(subject, reason)
			return
		}
	}
	r.plan(subject, model.Change{Action: model.ActionCreate, After: desired.payload})
}

// creation is what a declared index the server lacks needs.
type creation int

const (
	// creatable is an index createIndexes creates.
	creatable creation = iota
	// implicit is the _id index of a collection the declaration creates:
	// it comes with the collection.
	implicit
	// undecidable is an index the comparison cannot create.
	undecidable
)

// namespaceTaken reports whether the server holds an object of the other
// kind under subject's name: collections and views share one namespace.
func (r *comparison) namespaceTaken(subject model.Subject) (string, bool) {
	other := model.Subject{Kind: model.KindView, Database: subject.Database, Name: subject.Name}
	label := "view"
	if subject.Kind == model.KindView {
		other.Kind, label = model.KindCollection, "collection"
	}
	_, taken := r.current.objects[other]
	return label, taken
}

// indexCreatable decides a declared index the server lacks: created when
// its collection is an ordinary collection the server holds or the
// declaration creates; implicit when it is the _id index of a collection
// the declaration creates; undecidable otherwise, with the reason.
func (r *comparison) indexCreatable(subject model.Subject) (creation, string) {
	owner := model.Subject{Kind: model.KindCollection, Database: subject.Database, Name: subject.Collection}
	current, held := r.current.objects[owner]
	desired, declared := r.desired.objects[owner]
	_, view := r.current.objects[model.Subject{Kind: model.KindView, Database: subject.Database, Name: subject.Collection}]
	switch {
	case held && current.object.Collection.Shape() == model.ShapeTimeSeries,
		!held && declared && desired.object.Collection.Shape() == model.ShapeTimeSeries:
		return undecidable, "indexes of a time-series collection are not changed"
	case subject.Name == model.IDIndexName && !held && declared:
		return implicit, ""
	case r.desired.objects[subject].object.Index.Collation() == nil && r.collationConflict(subject):
		return undecidable, inheritedConflict
	case subject.Name == model.IDIndexName:
		return undecidable, "the _id index exists with its collection and is never created on its own"
	case held || declared:
		return creatable, ""
	case view:
		return undecidable, "the index's collection is a view"
	default:
		return undecidable, "the index's collection is neither declared nor held by the server"
	}
}

func (r *comparison) compareCurrentOnly(subject model.Subject, current entry) {
	if !known(knowledge(r.desired.coverage, subject.Kind, subject.Identity(), r.database).GetState()) {
		return
	}
	switch subject.Kind {
	case model.KindCollection, model.KindView:
		if model.ProtectedCollection(subject.Name) {
			return
		}
	case model.KindIndex:
		owner := model.Subject{Kind: model.KindCollection, Database: subject.Database, Name: subject.Collection}
		if subject.Name == model.IDIndexName || current.object.Index.Clustered() || r.dropped[owner] || r.timeSeriesCollection(subject) {
			return
		}
	}
	r.plan(subject, model.Change{Action: model.ActionDrop, Before: current.payload})
}

// differingFields returns the keys whose values differ between two
// projections, in the order of desired's keys followed by keys only current
// has.
func differingFields(desired, current bson.Raw) []string {
	var fields []string
	seen := make(map[string]bool)
	desiredElements, _ := desired.Elements()
	for _, element := range desiredElements {
		seen[element.Key()] = true
		other, err := current.LookupErr(element.Key())
		if err != nil || !rawEqual(element.Value(), other) {
			fields = append(fields, element.Key())
		}
	}
	currentElements, _ := current.Elements()
	for _, element := range currentElements {
		if !seen[element.Key()] {
			fields = append(fields, element.Key())
		}
	}
	return fields
}

// rawEqual compares two values byte for byte, type included: two numbers of
// different BSON types differ unless a projection already gave them one
// type.
func rawEqual(a, b bson.RawValue) bool {
	return a.Type == b.Type && bytes.Equal(a.Value, b.Value)
}

func withoutAll(fields, remove []string) []string {
	var rest []string
	for _, field := range fields {
		if !slices.Contains(remove, field) {
			rest = append(rest, field)
		}
	}
	return rest
}
