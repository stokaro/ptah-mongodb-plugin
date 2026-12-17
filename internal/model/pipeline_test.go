package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// A view reads its viewOn and every namespace a stage names, at any depth;
// a stage the provider does not know, or a namespace in another database,
// leaves the set incomplete.
func TestViewDependencies_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, options string
		names         []string
		complete      bool
	}{
		{"viewOn alone", `{"viewOn":"users","pipeline":[{"$match":{"a":true}}]}`, []string{"users"}, true},
		{"$lookup and its nested pipeline", `{"viewOn":"users","pipeline":[{"$lookup":{"from":"orders","as":"o","pipeline":[{"$unionWith":"returns"}]}}]}`,
			[]string{"users", "orders", "returns"}, true},
		{"$graphLookup", `{"viewOn":"users","pipeline":[{"$graphLookup":{"from":"people","startWith":"$boss","connectFromField":"boss","connectToField":"_id","as":"chain"}}]}`,
			[]string{"users", "people"}, true},
		{"$unionWith as a document, with a pipeline", `{"viewOn":"users","pipeline":[{"$unionWith":{"coll":"archive","pipeline":[{"$lookup":{"from":"orders","as":"o","localField":"a","foreignField":"b"}}]}}]}`,
			[]string{"users", "archive", "orders"}, true},
		{"$facet", `{"viewOn":"users","pipeline":[{"$facet":{"a":[{"$unionWith":"archive"}],"b":[{"$count":"n"}]}}]}`, []string{"users", "archive"}, true},
		{"a name read twice, listed once", `{"viewOn":"users","pipeline":[{"$unionWith":"users"}]}`, []string{"users"}, true},
		{"a namespace in another database", `{"viewOn":"users","pipeline":[{"$lookup":{"from":{"db":"other","coll":"orders"},"as":"o","localField":"a","foreignField":"b"}}]}`,
			[]string{"users"}, false},
		{"a stage the provider does not know", `{"viewOn":"users","pipeline":[{"$search":{"text":{"query":"a","path":"n"}}}]}`, []string{"users"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got, err := model.ViewDependencies(ejson(c, test.options))

			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.DeepEquals, model.Dependencies{Names: test.names, Complete: test.complete})
		})
	}
}

// A view cannot write: $out and $merge are refused wherever they stand.
func TestViewDependencies_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, options, want string
	}{
		{"$out", `{"viewOn":"users","pipeline":[{"$out":"copy"}]}`, `.*pipeline\[0\]: a view cannot hold the stage \$out, which writes.*`},
		{"$merge in a $lookup pipeline", `{"viewOn":"users","pipeline":[{"$lookup":{"from":"o","as":"o","pipeline":[{"$merge":"copy"}]}}]}`,
			`.*pipeline\[0\]\.\$lookup\.pipeline\[0\]: a view cannot hold the stage \$merge, which writes.*`},
		{"$out in a $facet", `{"viewOn":"users","pipeline":[{"$facet":{"a":[{"$out":"copy"}]}}]}`, `.*pipeline\[0\]\.\$facet\.a\[0\]: a view cannot hold the stage \$out.*`},
		{"$merge in a $unionWith pipeline", `{"viewOn":"users","pipeline":[{"$unionWith":{"coll":"a","pipeline":[{"$merge":"copy"}]}}]}`,
			`.*pipeline\[0\]\.\$unionWith\.pipeline\[0\]: a view cannot hold the stage \$merge.*`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got, err := model.ViewDependencies(ejson(c, test.options))

			c.Assert(err, qt.ErrorIs, model.ErrDeclaration)
			c.Assert(err, qt.ErrorMatches, test.want)
			c.Assert(got, qt.DeepEquals, model.Dependencies{})
		})
	}
}
