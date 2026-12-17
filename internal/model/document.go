package model

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ErrDeclaration reports a declared value the provider refuses.
var ErrDeclaration = errors.New("invalid MongoDB declaration")

// ErrPayload reports a payload that is not one the provider wrote.
var ErrPayload = errors.New("invalid MongoDB payload")

// field is one element of a document being built.
type field struct {
	key   string
	value bson.RawValue
}

// elements returns the elements of doc in order. doc has passed codec.Check.
func elements(doc bson.Raw) []field {
	raw, err := doc.Elements()
	if err != nil {
		panic(fmt.Sprintf("model: unchecked document: %v", err))
	}
	result := make([]field, len(raw))
	for i, element := range raw {
		result[i] = field{key: element.Key(), value: element.Value()}
	}
	return result
}

// lookup returns the value of key in doc and whether doc has it.
func lookup(doc bson.Raw, key string) (bson.RawValue, bool) {
	if doc == nil {
		return bson.RawValue{}, false
	}
	value, err := doc.LookupErr(key)
	return value, err == nil
}

// document builds a BSON document from fields in the given order.
func document(fields []field) bson.Raw {
	d := make(bson.D, len(fields))
	for i, f := range fields {
		d[i] = bson.E{Key: f.key, Value: f.value}
	}
	raw, err := bson.Marshal(d)
	if err != nil {
		panic(fmt.Sprintf("model: building a document: %v", err))
	}
	return raw
}

// sortedDocument builds a document from fields ordered by key. It is used
// where MongoDB reads the keys as named parameters, so their order carries
// no meaning.
func sortedDocument(fields []field) bson.Raw {
	ordered := slices.Clone(fields)
	slices.SortFunc(ordered, func(a, b field) int { return cmp.Compare(a.key, b.key) })
	return document(ordered)
}

// value returns v as a BSON value.
func value(v any) bson.RawValue {
	kind, data, err := bson.MarshalValue(v)
	if err != nil {
		panic(fmt.Sprintf("model: marshaling a value: %v", err))
	}
	return bson.RawValue{Type: kind, Value: data}
}

func documentValue(doc bson.Raw) bson.RawValue {
	return bson.RawValue{Type: bson.TypeEmbeddedDocument, Value: doc}
}

// numericValue returns the number v holds and whether v is a number. A
// Decimal128 is converted exactly when it is a finite integer that fits an
// int64, and approximately otherwise.
func numericValue(v bson.RawValue) (float64, bool) {
	switch v.Type {
	case bson.TypeInt32:
		return float64(v.Int32()), true
	case bson.TypeInt64:
		return float64(v.Int64()), true
	case bson.TypeDouble:
		return v.Double(), true
	case bson.TypeDecimal128:
		decimal := v.Decimal128()
		if decimal.IsNaN() {
			return math.NaN(), true
		}
		if sign := decimal.IsInf(); sign != 0 {
			return math.Inf(sign), true
		}
		whole, exponent, err := decimal.BigInt()
		if err != nil {
			return 0, false
		}
		number := new(big.Float).SetInt(whole)
		scale := new(big.Float).SetFloat64(math.Pow10(abs(exponent)))
		if exponent < 0 {
			number.Quo(number, scale)
		} else {
			number.Mul(number, scale)
		}
		result, _ := number.Float64()
		return result, true
	default:
		return 0, false
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// canonicalNumber returns the number v holds in one BSON type: int32 for an
// integer that fits it, int64 for a larger integer, double otherwise. It is
// used only where MongoDB compares numbers by value whatever their type.
func canonicalNumber(v bson.RawValue) bson.RawValue {
	number, ok := numericValue(v)
	if !ok {
		return v
	}
	if number == math.Trunc(number) && !math.IsInf(number, 0) {
		if number >= math.MinInt32 && number <= math.MaxInt32 {
			return value(int32(number))
		}
		if number >= math.MinInt64 && number < math.MaxInt64 {
			return value(int64(number))
		}
	}
	return value(number)
}

// integerValue returns the integer v holds when v is a number with no
// fractional part.
func integerValue(v bson.RawValue) (int64, bool) {
	number, ok := numericValue(v)
	if !ok || number != math.Trunc(number) || math.IsInf(number, 0) || math.IsNaN(number) ||
		number < math.MinInt64 || number >= math.MaxInt64 {
		return 0, false
	}
	return int64(number), true
}
