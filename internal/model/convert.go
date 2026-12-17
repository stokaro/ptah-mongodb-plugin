package model

import (
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// DesiredPayload converts an observed object into the declaration that
// produces it: what the server generated or holds as state is left out, so
// that the declaration decodes, compares equal, and an export of it reads
// back. The collection UUID and readOnly flag, an index's version fields and
// a pending prepareUnique, a prepared constraint level and a collation's
// ICU version are what it leaves out, and the time-series bucketing the
// server derives from a granularity; a stored text index key is written as
// the fields it indexes.
func DesiredPayload(subject Subject, payload []byte) ([]byte, error) {
	object, err := DecodeObject(subject, payload, Observed)
	if err != nil {
		return nil, err
	}
	switch {
	case object.Collection != nil:
		fields := withoutKeys(elements(object.Collection.Options), "prepareConstraintValidationLevel")
		for i, f := range fields {
			switch f.key {
			case "collation":
				fields[i].value = documentValue(document(withoutKeys(elements(f.value.Document()), "version")))
			case "clusteredIndex":
				fields[i].value = documentValue(document(withoutKeys(elements(f.value.Document()), "v")))
			case "timeseries":
				fields[i].value = documentValue(desiredTimeSeries(f.value.Document()))
			}
		}
		return Collection{Options: document(fields)}.Payload()
	case object.View != nil:
		fields := elements(object.View.Options)
		for i, f := range fields {
			if f.key == "collation" {
				fields[i].value = documentValue(document(withoutKeys(elements(f.value.Document()), "version")))
			}
		}
		return View{Options: document(fields)}.Payload()
	default:
		return desiredIndex(*object.Index)
	}
}

func desiredIndex(index Index) ([]byte, error) {
	// clustered marks the index of a clustered collection, which the
	// collection's clusteredIndex option declares; a declared index may not
	// carry it.
	fields := withoutKeys(elements(index.Spec), append(slices.Clone(generatedIndexFields), "prepareUnique", "clustered")...)
	weights, _ := lookup(index.Spec, "weights")
	for i, f := range fields {
		switch f.key {
		case "collation":
			fields[i].value = documentValue(document(withoutKeys(elements(f.value.Document()), "version")))
		case "key":
			key, err := declaredTextKey(f.value.Document(), weights)
			if err != nil {
				return nil, err
			}
			fields[i].value = documentValue(key)
		}
	}
	if _, text := lookup(index.Key(), "_fts"); text {
		fields = slices.DeleteFunc(fields, func(f field) bool {
			return f.key == "default_language" && stringValue(f.value) == "english" ||
				f.key == "language_override" && stringValue(f.value) == "language" ||
				f.key == "weights" && unitWeights(f.value)
		})
	}
	return Index{Spec: document(fields)}.Payload()
}

// declaredTextKey writes a stored text key, {_fts: "text", _ftsx: 1}, as the
// fields its weights name, each "text", where _fts stands.
func declaredTextKey(key bson.Raw, weights bson.RawValue) (bson.Raw, error) {
	if _, stored := lookup(key, "_fts"); !stored {
		return key, nil
	}
	weighted, ok := weights.DocumentOK()
	if !ok {
		return nil, fmt.Errorf("%w: a text index has no weights to name its fields", ErrPayload)
	}
	var out []field
	for _, f := range elements(key) {
		switch f.key {
		case "_fts":
			for _, w := range elements(weighted) {
				out = append(out, field{w.key, value("text")})
			}
		case "_ftsx":
		default:
			out = append(out, f)
		}
	}
	return document(out), nil
}

func unitWeights(v bson.RawValue) bool {
	doc, ok := v.DocumentOK()
	if !ok {
		return false
	}
	return !slices.ContainsFunc(elements(doc), func(f field) bool {
		number, isNumber := numericValue(f.value)
		return !isNumber || number != 1
	})
}

func stringValue(v bson.RawValue) string {
	if v.Type != bson.TypeString {
		return ""
	}
	return v.StringValue()
}

func withoutKeys(fields []field, keys ...string) []field {
	return slices.DeleteFunc(fields, func(f field) bool { return slices.Contains(keys, f.key) })
}

// desiredTimeSeries leaves out of a timeseries option what the server
// writes beside a declaration: the span of a declared granularity, which
// create refuses beside it, and fixedBucketing true, which 9.0 writes and
// 8.0 refuses (measured on 8.0.40 and 9.0.9). fixedBucketing false is a
// state the declaration cannot produce, so it stays and the comparison
// sees it.
func desiredTimeSeries(timeseries bson.Raw) bson.Raw {
	granularity, hasGranularity := lookup(timeseries, "granularity")
	name, _ := granularity.StringValueOK()
	var fields []field
	for _, f := range elements(timeseries) {
		switch {
		case f.key == "fixedBucketing" && f.value.Type == bson.TypeBoolean && f.value.Boolean():
		case f.key == "bucketMaxSpanSeconds" && hasGranularity:
			if span, ok := integerValue(f.value); !ok || span != bucketMaxSpanSeconds[name] {
				fields = append(fields, f)
			}
		default:
			fields = append(fields, f)
		}
	}
	return document(fields)
}
