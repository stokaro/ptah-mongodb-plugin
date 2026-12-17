package model

import (
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// collationDefaults are the values MongoDB fills in for a collation field the
// declaration leaves out, for the locales that do not change them. The
// server reports every field, so an observed collation always has all of
// them; a declared one may name only its locale.
var collationDefaults = []field{
	{"alternate", value("non-ignorable")},
	{"backwards", value(false)},
	{"caseFirst", value("off")},
	{"caseLevel", value(false)},
	{"maxVariable", value("punct")},
	{"normalization", value(false)},
	{"numericOrdering", value(false)},
	{"strength", value(int32(3))},
}

var collationEnums = map[string][]string{
	"alternate":   {"non-ignorable", "shifted"},
	"caseFirst":   {"upper", "lower", "off"},
	"maxVariable": {"punct", "space"},
}

var collationFlags = []string{"backwards", "caseLevel", "normalization", "numericOrdering"}

// Collation is a collation projected for comparison.
type Collation struct {
	// Doc is the projected collation: every field present, keys in order,
	// strength as int32, and no ICU version. It is nil for the simple
	// collation, which MongoDB stores as no collation at all.
	Doc bson.Raw
	// Defaulted names the fields the declaration left out, in order. A field
	// a locale gives another default than collationDefaults may differ from
	// the server's value without the declaration differing.
	Defaulted []string
}

// validateCollation refuses a declared collation MongoDB refuses or that
// names a value the server generates.
func validateCollation(doc bson.Raw) error {
	locale, ok := lookup(doc, "locale")
	if !ok || locale.Type != bson.TypeString || locale.StringValue() == "" {
		return fmt.Errorf("%w: a collation names its locale as a string", ErrDeclaration)
	}
	for _, f := range elements(doc) {
		switch f.key {
		case "locale":
		case "version":
			return fmt.Errorf("%w: the collation version is the ICU version the server reports; leave it out", ErrDeclaration)
		case "strength":
			strength, ok := integerValue(f.value)
			if !ok || strength < 1 || strength > 5 {
				return fmt.Errorf("%w: collation strength is an integer from 1 to 5", ErrDeclaration)
			}
		default:
			if allowed, enum := collationEnums[f.key]; enum {
				if f.value.Type != bson.TypeString || !slices.Contains(allowed, f.value.StringValue()) {
					return fmt.Errorf("%w: collation %s is one of %q", ErrDeclaration, f.key, allowed)
				}
				continue
			}
			if !slices.Contains(collationFlags, f.key) {
				return fmt.Errorf("%w: collation field %q is not one MongoDB defines", ErrDeclaration, f.key)
			}
			if f.value.Type != bson.TypeBoolean {
				return fmt.Errorf("%w: collation %s is a boolean", ErrDeclaration, f.key)
			}
		}
	}
	return nil
}

// ProjectCollation projects a collation document, declared or observed. The
// locale "simple" projects to no collation. The ICU version is dropped: the
// server generates it.
func ProjectCollation(doc bson.Raw) Collation {
	if doc == nil {
		return Collation{}
	}
	locale, _ := lookup(doc, "locale")
	if locale.Type == bson.TypeString && locale.StringValue() == "simple" {
		return Collation{}
	}
	fields := []field{{"locale", locale}}
	var defaulted []string
	for _, def := range collationDefaults {
		declared, ok := lookup(doc, def.key)
		if !ok {
			fields = append(fields, def)
			defaulted = append(defaulted, def.key)
			continue
		}
		if def.key == "strength" {
			declared = canonicalNumber(declared)
		}
		fields = append(fields, field{def.key, declared})
	}
	for _, f := range elements(doc) {
		if f.key == "locale" || f.key == "version" || slices.ContainsFunc(collationDefaults, func(d field) bool { return d.key == f.key }) {
			continue
		}
		fields = append(fields, f)
	}
	return Collation{Doc: sortedDocument(fields), Defaulted: defaulted}
}
