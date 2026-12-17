package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// A collMod of a collection leaves the options listCollections reported
// after each step on 8.0.40 and 9.0.9: a field replaces its option under
// the option's name, and reaching the constraint level clears the
// preparation flag.
func TestCollectionAfter_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, options, body, want string
	}{
		{
			name:    "a validator replaced and a level added",
			options: `{"validator":{"a":{"$type":"int"}}}`,
			body:    `{"validator":{"b":{"$type":"int"}},"validationLevel":"moderate"}`,
			want:    `{"validator":{"b":{"$type":"int"}},"validationLevel":"moderate"}`,
		},
		{
			name:    "the constraint level prepared",
			options: `{"validationLevel":"strict"}`,
			body:    `{"prepareConstraintValidationLevel":true}`,
			want:    `{"validationLevel":"strict","prepareConstraintValidationLevel":true}`,
		},
		{
			name:    "the constraint level reached, which clears the preparation",
			options: `{"validationLevel":"strict","prepareConstraintValidationLevel":true}`,
			body:    `{"validationLevel":"constraint"}`,
			want:    `{"validationLevel":"constraint"}`,
		},
		{
			name:    "capped limits, stored as size and max",
			options: `{"capped":true,"size":{"$numberInt":"100000"}}`,
			body:    `{"cappedSize":{"$numberLong":"200001"},"cappedMax":{"$numberLong":"7"}}`,
			want:    `{"capped":true,"size":{"$numberLong":"200001"},"max":{"$numberLong":"7"}}`,
		},
		{
			name: "options of a collection with none", body: `{"changeStreamPreAndPostImages":{"enabled":true}}`,
			want: `{"changeStreamPreAndPostImages":{"enabled":true}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got := model.CollectionAfter(optionalEJSON(c, test.options), ejson(c, test.body))

			c.Assert(got, qt.DeepEquals, ejson(c, test.want))
		})
	}
}

// A collMod of an index leaves the specification listIndexes reported
// after each step on 8.0.40 and 9.0.9: unique clears prepareUnique.
func TestIndexAfter_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, spec, body, want string
	}{
		{
			name: "prepared for unique",
			spec: `{"v":{"$numberInt":"2"},"key":{"k":{"$numberInt":"1"}},"name":"k"}`, body: `{"prepareUnique":true}`,
			want: `{"v":{"$numberInt":"2"},"key":{"k":{"$numberInt":"1"}},"name":"k","prepareUnique":true}`,
		},
		{
			name: "made unique, which clears the preparation",
			spec: `{"key":{"k":{"$numberInt":"1"}},"name":"k","prepareUnique":true}`, body: `{"unique":true}`,
			want: `{"key":{"k":{"$numberInt":"1"}},"name":"k","unique":true}`,
		},
		{
			name: "a TTL changed and the index hidden",
			spec: `{"key":{"k":{"$numberInt":"1"}},"name":"k","expireAfterSeconds":{"$numberInt":"60"}}`,
			body: `{"expireAfterSeconds":{"$numberLong":"30"},"hidden":true}`,
			want: `{"key":{"k":{"$numberInt":"1"}},"name":"k","expireAfterSeconds":{"$numberLong":"30"},"hidden":true}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got := model.IndexAfter(ejson(c, test.spec), ejson(c, test.body))

			c.Assert(got, qt.DeepEquals, ejson(c, test.want))
		})
	}
}

// Two projections differ in the fields whose type or bytes differ, in the
// order of the first one's keys, then the keys only the second has.
func TestDifferingFields_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, desired, current string
		want                   []string
	}{
		{name: "equal", desired: `{"a":{"$numberInt":"1"},"b":"x"}`, current: `{"a":{"$numberInt":"1"},"b":"x"}`},
		{name: "a value and a type", desired: `{"a":{"$numberInt":"1"},"b":"x","c":true}`, current: `{"a":{"$numberLong":"1"},"b":"y","c":true}`,
			want: []string{"a", "b"}},
		{name: "keys on one side", desired: `{"a":"x","b":"y"}`, current: `{"b":"y","c":"z"}`, want: []string{"a", "c"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got := model.DifferingFields(ejson(c, test.desired), ejson(c, test.current))

			c.Assert(got, qt.DeepEquals, test.want)
		})
	}
}

// collMod sets a TTL and never removes one, and makes an index unique and
// never the reverse.
func TestInPlace_HappyPath(t *testing.T) {
	plain, ttl, unique := `{"key":{"a":{"$numberInt":"1"}}}`, `{"key":{"a":{"$numberInt":"1"}},"expireAfterSeconds":{"$numberInt":"60"}}`,
		`{"key":{"a":{"$numberInt":"1"}},"unique":true}`
	for _, test := range []struct {
		name, desired, current string
		want                   bool
	}{
		{name: "a TTL set", desired: ttl, current: plain, want: true},
		{name: "a TTL removed", desired: plain, current: ttl, want: false},
		{name: "made unique", desired: unique, current: plain, want: true},
		{name: "made not unique", desired: plain, current: unique, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got := model.InPlace(model.Index{Spec: ejson(c, test.desired)}, model.Index{Spec: ejson(c, test.current)})

			c.Assert(got, qt.Equals, test.want)
		})
	}
}
