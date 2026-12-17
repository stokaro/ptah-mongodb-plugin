package model

import (
	"bytes"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// collModOptions are the collMod fields of a collection stored under
// another option name: listCollections reports cappedSize as size and
// cappedMax as max.
var collModOptions = map[string]string{"cappedSize": "size", "cappedMax": "max"}

// CollectionAfter returns the options a collection holds after a collMod
// that sets body, as listCollections reports them: each field replaces the
// option it sets, and reaching the constraint level clears
// prepareConstraintValidationLevel. Measured on 8.0.40 and 9.0.9; 8.0
// refuses the constraint fields, so the rule never meets it. A field the
// server writes beside a collMod, such as the validationAction error a
// validationLevel collMod adds, is a default the projection applies on
// either side.
func CollectionAfter(options, body bson.Raw) bson.Raw {
	fields := elements(orEmpty(options))
	for _, f := range elements(body) {
		if name, renamed := collModOptions[f.key]; renamed {
			f.key = name
		}
		fields = set(fields, f)
	}
	if level, ok := lookup(body, "validationLevel"); ok && level.Type == bson.TypeString && level.StringValue() == ValidationConstraint {
		fields = withoutKeys(fields, "prepareConstraintValidationLevel")
	}
	return document(fields)
}

// IndexAfter returns the specification an index holds after a collMod that
// sets body, as listIndexes reports it: each field replaces the option it
// sets, and unique: true clears prepareUnique. Measured on 8.0.40 and
// 9.0.9. A false hidden or prepareUnique the server drops is a value the
// projection drops too.
func IndexAfter(spec, body bson.Raw) bson.Raw {
	fields := elements(orEmpty(spec))
	for _, f := range elements(body) {
		fields = set(fields, f)
	}
	if unique, ok := lookup(body, "unique"); ok && unique.Type == bson.TypeBoolean && unique.Boolean() {
		fields = withoutKeys(fields, "prepareUnique")
	}
	return document(fields)
}

// set replaces the field of f's key, or appends f when there is none.
func set(fields []field, f field) []field {
	if i := slices.IndexFunc(fields, func(existing field) bool { return existing.key == f.key }); i >= 0 {
		fields[i] = f
		return fields
	}
	return append(fields, f)
}

func orEmpty(doc bson.Raw) bson.Raw {
	if doc == nil {
		return emptyDocument
	}
	return doc
}

// DifferingFields returns the keys whose values differ between two
// projections, in the order of desired's keys followed by keys only current
// has. Two values are equal when their types and bytes are: two numbers of
// different BSON types differ unless the projection gave them one type.
func DifferingFields(desired, current bson.Raw) []string {
	var fields []string
	seen := make(map[string]bool)
	for _, f := range elements(orEmpty(desired)) {
		seen[f.key] = true
		other, ok := lookup(current, f.key)
		if !ok || !sameValue(f.value, other) {
			fields = append(fields, f.key)
		}
	}
	for _, f := range elements(orEmpty(current)) {
		if !seen[f.key] {
			fields = append(fields, f.key)
		}
	}
	return fields
}

func sameValue(a, b bson.RawValue) bool {
	return a.Type == b.Type && bytes.Equal(a.Value, b.Value)
}

// InPlace reports whether collMod turns the current index into the desired
// one: it sets expireAfterSeconds and never removes it, and it makes an
// index unique and never the reverse. Any other difference of options
// needs the index built again.
func InPlace(desired, current Index) bool {
	_, declared := desired.IntegerOption("expireAfterSeconds")
	_, observed := current.IntegerOption("expireAfterSeconds")
	return (declared || !observed) && (desired.Flag("unique") || !current.Flag("unique"))
}
