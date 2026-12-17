package model_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// A reference keeps database, collection and index names as separate parts,
// exactly as written: a dot in a name is part of the name, and case is kept.
func TestParseReference_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name string
		ref  *protocol.Reference
		want model.Subject
	}{
		{
			"a collection",
			&protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Name: "users"},
			model.Subject{Kind: model.KindCollection, Database: "app", Name: "users"},
		},
		{
			"a collection name with dots and capitals",
			&protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "App", Name: "Orders.v2.archive"},
			model.Subject{Kind: model.KindCollection, Database: "App", Name: "Orders.v2.archive"},
		},
		{
			"a view",
			&protocol.Reference{Engine: "mongodb", Kind: model.KindView, Database: "app", Name: "active.users"},
			model.Subject{Kind: model.KindView, Database: "app", Name: "active.users"},
		},
		{
			"an index",
			&protocol.Reference{Engine: "mongodb", Kind: model.KindIndex, Database: "app", Path: []string{"orders.v2"}, Name: "a.b_1"},
			model.Subject{Kind: model.KindIndex, Database: "app", Collection: "orders.v2", Name: "a.b_1"},
		},
		{
			"a declared collection, which names no database",
			&protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Name: "users"},
			model.Subject{Kind: model.KindCollection, Name: "users"},
		},
		{
			"a declared index",
			&protocol.Reference{Engine: "mongodb", Kind: model.KindIndex, Path: []string{"users"}, Name: "email_1"},
			model.Subject{Kind: model.KindIndex, Collection: "users", Name: "email_1"},
		},
		{
			"the _id index",
			&protocol.Reference{Engine: "mongodb", Kind: model.KindIndex, Database: "app", Path: []string{"users"}, Name: "_id_"},
			model.Subject{Kind: model.KindIndex, Database: "app", Collection: "users", Name: "_id_"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			subject, err := model.ParseReference(test.ref)

			c.Assert(err, qt.IsNil)
			c.Assert(subject, qt.Equals, test.want)
			c.Assert(subject.Reference(), qt.CmpEquals(protocmp.Transform()), test.ref)
		})
	}
}

func TestParseReference_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name string
		ref  *protocol.Reference
	}{
		{"another engine", &protocol.Reference{Engine: "postgres", Kind: model.KindCollection, Database: "app", Name: "users"}},
		{"a catalog", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Catalog: "c", Name: "users"}},
		{"a schema", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Schema: "public", Name: "users"}},
		{"an overload", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Name: "users", Overload: []string{"int"}}},
		{"a collection with a path", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Path: []string{"x"}, Name: "users"}},
		{"an index without its collection", &protocol.Reference{Engine: "mongodb", Kind: model.KindIndex, Database: "app", Name: "a_1"}},
		{"an index with two path parts", &protocol.Reference{Engine: "mongodb", Kind: model.KindIndex, Database: "app", Path: []string{"a", "b"}, Name: "a_1"}},
		{"another kind", &protocol.Reference{Engine: "mongodb", Kind: "table", Database: "app", Name: "users"}},
		{"a database name with a dot", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "a.b", Name: "users"}},
		{"a database name with a space", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "a b", Name: "users"}},
		{"a database name too long", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: strings.Repeat("d", 64), Name: "users"}},
		{"no collection name", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app"}},
		{"a collection name with a dollar sign", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Name: "a$b"}},
		{"a collection name with a leading dot", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Name: ".users"}},
		{"a namespace too long", &protocol.Reference{Engine: "mongodb", Kind: model.KindCollection, Database: "app", Name: strings.Repeat("c", 252)}},
		{"an index named *", &protocol.Reference{Engine: "mongodb", Kind: model.KindIndex, Database: "app", Path: []string{"users"}, Name: "*"}},
		{"an index of a bad collection name", &protocol.Reference{Engine: "mongodb", Kind: model.KindIndex, Database: "app", Path: []string{"a$"}, Name: "a_1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			subject, err := model.ParseReference(test.ref)

			c.Assert(err, qt.ErrorIs, model.ErrReference)
			c.Assert(subject, qt.Equals, model.Subject{})
		})
	}
}

// A host sends a part it has no value for as an empty message or leaves it
// out, and the SDK compares the two alike: an identity reads the same either
// way, and an empty parent is no parent.
func TestParseIdentity_HappyPath(t *testing.T) {
	empty := func() *protocol.ComparisonPart { return &protocol.ComparisonPart{} }
	part := func(value string) *protocol.ComparisonPart {
		return &protocol.ComparisonPart{Source: value, Normalized: value}
	}
	for _, test := range []struct {
		name     string
		identity *protocol.ComparisonIdentity
		want     model.Subject
	}{
		{
			name:     "absent parts",
			identity: &protocol.ComparisonIdentity{Kind: model.KindCollection, Name: part("users")},
			want:     model.Subject{Kind: model.KindCollection, Name: "users"},
		},
		{
			name: "empty parts",
			identity: &protocol.ComparisonIdentity{Kind: model.KindCollection, Database: empty(), Catalog: empty(), Schema: empty(),
				Parent: empty(), Name: part("users")},
			want: model.Subject{Kind: model.KindCollection, Name: "users"},
		},
		{
			name: "an index with empty parts",
			identity: &protocol.ComparisonIdentity{Kind: model.KindIndex, Database: part("app"), Catalog: empty(), Schema: empty(),
				Parent: empty(), Path: []*protocol.ComparisonPart{part("users")}, Name: part("email_1")},
			want: model.Subject{Kind: model.KindIndex, Database: "app", Collection: "users", Name: "email_1"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			subject, err := model.ParseIdentity(test.identity)
			c.Assert(err, qt.IsNil)
			c.Assert(subject, qt.Equals, test.want)
		})
	}
}

// A parent or a signature that names something is refused: no MongoDB
// object has one.
func TestParseIdentity_FailurePath(t *testing.T) {
	part := func(value string) *protocol.ComparisonPart {
		return &protocol.ComparisonPart{Source: value, Normalized: value}
	}
	for _, test := range []struct {
		name     string
		identity *protocol.ComparisonIdentity
	}{
		{name: "a parent", identity: &protocol.ComparisonIdentity{Kind: model.KindCollection, Parent: part("users"), Name: part("users")}},
		{name: "a parent spelled only in source", identity: &protocol.ComparisonIdentity{Kind: model.KindCollection,
			Parent: &protocol.ComparisonPart{Source: "users"}, Name: part("users")}},
		{name: "a signature", identity: &protocol.ComparisonIdentity{Kind: model.KindCollection, Name: part("users"),
			Signature: []*protocol.ComparisonPart{part("int")}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			subject, err := model.ParseIdentity(test.identity)
			c.Assert(err, qt.ErrorIs, model.ErrReference)
			c.Assert(subject, qt.Equals, model.Subject{})
		})
	}
}

// A comparison identity names each part exactly: the normalized spelling is
// the source spelling.
func TestSubjectIdentity(t *testing.T) {
	c := testcheck.New(t)
	subject := model.Subject{Kind: model.KindIndex, Database: "App", Collection: "Orders.v2", Name: "A_1"}

	identity := subject.Identity()

	c.Assert(identity, qt.CmpEquals(protocmp.Transform()), &protocol.ComparisonIdentity{
		Kind:     model.KindIndex,
		Database: &protocol.ComparisonPart{Source: "App", Normalized: "App"},
		Path:     []*protocol.ComparisonPart{{Source: "Orders.v2", Normalized: "Orders.v2"}},
		Name:     &protocol.ComparisonPart{Source: "A_1", Normalized: "A_1"},
	})
}

func TestProtectedCollection(t *testing.T) {
	for _, test := range []struct {
		name string
		want bool
	}{
		{"system.views", true},
		{"system.profile", true},
		{"system.buckets.weather", true},
		{"enxcol_.patients.esc", true},
		{"users", false},
		{"systemx", false},
		{"System.views", false},
		{"my.system.views", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			c.Assert(model.ProtectedCollection(test.name), qt.Equals, test.want)
		})
	}
}

func TestProtectedDatabase(t *testing.T) {
	for _, test := range []struct {
		name string
		want bool
	}{
		{"admin", true},
		{"local", true},
		{"config", true},
		{"app", false},
		{"administration", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			c.Assert(model.ProtectedDatabase(test.name), qt.Equals, test.want)
		})
	}
}

func TestChangeKind(t *testing.T) {
	c := testcheck.New(t)
	c.Assert([]string{model.ChangeKind(model.KindCollection), model.ChangeKind(model.KindView), model.ChangeKind(model.KindIndex), model.ChangeKind("table")},
		qt.DeepEquals, []string{model.ChangeCollection, model.ChangeView, model.ChangeIndex, ""})
}

// ejson reads a test document written in canonical Extended JSON.
func ejson(c *qt.C, text string) bson.Raw {
	c.Helper()
	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)
	c.Assert(err, qt.IsNil, qt.Commentf("%s", text))
	return doc
}

// text writes a document as canonical Extended JSON.
func text(c *qt.C, doc bson.Raw) string {
	c.Helper()
	out, err := codec.FormatCanonical(doc)
	c.Assert(err, qt.IsNil)
	return string(out)
}
