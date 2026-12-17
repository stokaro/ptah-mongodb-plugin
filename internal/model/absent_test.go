package model_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// absentSubjects are an object of each kind.
var absentSubjects = []model.Subject{
	{Kind: model.KindCollection, Name: "logs"},
	{Kind: model.KindView, Name: "active"},
	{Kind: model.KindIndex, Collection: "users", Name: "email_1"},
}

// A desired value of any object kind may declare its object absent: it
// decodes with no definition, and projects as the payload it is.
func TestAbsentValue_HappyPath(t *testing.T) {
	for _, subject := range absentSubjects {
		t.Run(subject.Kind, func(t *testing.T) {
			c := testcheck.New(t)
			payload, err := model.AbsentPayload()
			c.Assert(err, qt.IsNil)

			object, err := model.DecodeObject(subject, payload, model.Desired)

			c.Assert(err, qt.IsNil)
			c.Assert(object.Absent, qt.IsTrue)
			c.Assert(object.Collection, qt.IsNil)
			c.Assert(object.View, qt.IsNil)
			c.Assert(object.Index, qt.IsNil)
			c.Assert(object.Project().String(), qt.Equals, `{"absent": true}`)
		})
	}
}

// An absent value carries nothing else, says true, is never observed,
// names an object kind, and never names the _id index, which exists with its
// collection.
func TestAbsentValue_FailurePath(t *testing.T) {
	logs := absentSubjects[0]
	for _, test := range []struct {
		name    string
		subject model.Subject
		payload bson.D
		side    model.Side
		want    error
	}{
		{name: "beside options", subject: logs, payload: bson.D{{Key: "absent", Value: true}, {Key: "options", Value: bson.D{}}}, want: model.ErrPayload},
		{name: "false", subject: logs, payload: bson.D{{Key: "absent", Value: false}}, want: model.ErrPayload},
		{name: "not a boolean", subject: logs, payload: bson.D{{Key: "absent", Value: "yes"}}, want: model.ErrPayload},
		{name: "observed", subject: logs, payload: bson.D{{Key: "absent", Value: true}}, side: model.Observed, want: model.ErrPayload},
		{
			name: "the _id index", subject: model.Subject{Kind: model.KindIndex, Collection: "users", Name: model.IDIndexName},
			payload: bson.D{{Key: "absent", Value: true}}, want: model.ErrDeclaration,
		},
		{
			name: "a kind that is no object kind", subject: model.Subject{Kind: "ptah.run/mongodb/search_index", Collection: "users", Name: "default"},
			payload: bson.D{{Key: "absent", Value: true}}, want: model.ErrReference,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			payload, err := codec.EncodePayload(test.payload)
			c.Assert(err, qt.IsNil)

			object, err := model.DecodeObject(test.subject, payload, test.side)

			c.Assert(err, qt.ErrorIs, test.want)
			c.Assert(object, qt.DeepEquals, model.Object{})
		})
	}
}
