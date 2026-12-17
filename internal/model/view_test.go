package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

var activeUsers = model.Subject{Kind: model.KindView, Database: "app", Name: "active.users"}

func declaredView(c *qt.C, options string) (model.Object, error) {
	c.Helper()
	payload, err := model.View{Options: ejson(c, options)}.Payload()
	c.Assert(err, qt.IsNil)
	return model.DecodeObject(activeUsers, payload, model.Desired)
}

func TestViewDeclaration_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, options string
	}{
		{"an empty pipeline", `{"viewOn":"users","pipeline":[]}`},
		{"a pipeline", `{"viewOn":"users","pipeline":[{"$match":{"active":true}},{"$project":{"email":{"$numberInt":"1"}}}]}`},
		{"a collation", `{"viewOn":"users","pipeline":[],"collation":{"locale":"de"}}`},
		{"a source name with dots", `{"viewOn":"users.v2","pipeline":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			object, err := declaredView(c, test.options)

			c.Assert(err, qt.IsNil)
			c.Assert(object.View, qt.IsNotNil)
		})
	}
}

func TestViewDeclaration_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, options string
	}{
		{"no source", `{"pipeline":[]}`},
		{"a source that is not a name", `{"viewOn":{"$numberInt":"1"},"pipeline":[]}`},
		{"a source MongoDB refuses", `{"viewOn":"a$b","pipeline":[]}`},
		{"no pipeline", `{"viewOn":"users"}`},
		{"a pipeline that is a document", `{"viewOn":"users","pipeline":{}}`},
		{"a stage that is not a document", `{"viewOn":"users","pipeline":["$match"]}`},
		{"an unknown option", `{"viewOn":"users","pipeline":[],"validator":{}}`},
		{"a collation that is not a document", `{"viewOn":"users","pipeline":[],"collation":"de"}`},
		{"a collation version", `{"viewOn":"users","pipeline":[],"collation":{"locale":"de","version":"57.1"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			object, err := declaredView(c, test.options)

			c.Assert(err, qt.ErrorIs, model.ErrDeclaration)
			c.Assert(object, qt.DeepEquals, model.Object{})
		})
	}
}

// A view projects its source, its pipeline as written, and its collation;
// the order of the three options does not matter, the order inside a stage
// does.
func TestViewProject(t *testing.T) {
	c := testcheck.New(t)
	project := func(options string) string {
		return text(c, model.View{Options: ejson(c, options)}.Project())
	}

	c.Assert(project(`{"pipeline":[{"$match":{"a":true}}],"viewOn":"users"}`), qt.Equals, project(`{"viewOn":"users","pipeline":[{"$match":{"a":true}}]}`))
	c.Assert(project(`{"viewOn":"users","pipeline":[],"collation":{"locale":"simple"}}`), qt.Equals, project(`{"viewOn":"users","pipeline":[]}`))
	c.Assert(project(`{"viewOn":"users","pipeline":[{"$sort":{"a":{"$numberInt":"1"},"b":{"$numberInt":"1"}}}]}`), qt.Not(qt.Equals),
		project(`{"viewOn":"users","pipeline":[{"$sort":{"b":{"$numberInt":"1"},"a":{"$numberInt":"1"}}}]}`))
	c.Assert(project(`{"viewOn":"users","pipeline":[]}`), qt.Equals, `{"pipeline":[],"viewOn":"users"}`)
}
