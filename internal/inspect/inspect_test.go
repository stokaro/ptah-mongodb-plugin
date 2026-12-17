package inspect_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// errBatch is a getMore the server failed.
var errBatch = errors.New("getMore failed")

// cursor replays documents in batches of batch. Batch number failAt,
// counted from 1, fails instead, or runs cancel when that is set; zero
// fails none.
type cursor struct {
	docs    []bson.Raw
	batch   int
	failAt  int
	cancel  context.CancelFunc
	next    int
	current bson.Raw
	err     error
	closed  *int
}

func (cur *cursor) Next(ctx context.Context) bool {
	if cur.err != nil || cur.next == len(cur.docs) {
		return false
	}
	if cur.failAt > 0 && cur.next%cur.batch == 0 && cur.next/cur.batch == cur.failAt-1 {
		if cur.cancel != nil {
			cur.cancel()
			return false
		}
		cur.err = errBatch
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	cur.current = cur.docs[cur.next]
	cur.next++
	return true
}

func (cur *cursor) Current() bson.Raw { return cur.current }
func (cur *cursor) Err() error        { return cur.err }
func (cur *cursor) Close(context.Context) error {
	*cur.closed++
	return nil
}

// catalog serves listCollections and listIndexes from fixed documents.
type catalog struct {
	collections []bson.Raw
	indexes     map[string][]bson.Raw
	// collectionsErr and indexesErr fail the command itself.
	collectionsErr error
	indexesErr     map[string]error
	// failAt fails that listCollections batch, counted from 1; zero means
	// never. indexFailAt does the same for a collection's listIndexes.
	failAt      int
	indexFailAt map[string]int
	cancel      context.CancelFunc
	closed      int
}

func (cat *catalog) ListCollections(_ context.Context, batch int32) (inspect.Cursor, error) {
	if cat.collectionsErr != nil {
		return nil, cat.collectionsErr
	}
	return &cursor{docs: cat.collections, batch: int(batch), failAt: cat.failAt, cancel: cat.cancel, closed: &cat.closed}, nil
}

func (cat *catalog) ListIndexes(_ context.Context, collection string, batch int32) (inspect.Cursor, error) {
	if err := cat.indexesErr[collection]; err != nil {
		return nil, err
	}
	return &cursor{docs: cat.indexes[collection], batch: int(batch), failAt: cat.indexFailAt[collection], cancel: cat.cancel, closed: &cat.closed}, nil
}

func doc(c *qt.C, text string) bson.Raw {
	c.Helper()
	raw, err := codec.ParseCanonical([]byte(text), codec.Authored)
	c.Assert(err, qt.IsNil, qt.Commentf("%s", text))
	return raw
}

const uuid = `{"$binary":{"base64":"ASNFZ4mrze8BI0VniavN7w==","subType":"04"}}`

func collectionEntry(c *qt.C, name, options string) bson.Raw {
	return doc(c, `{"name":"`+name+`","type":"collection","options":`+options+`,"info":{"readOnly":false,"uuid":`+uuid+`},"idIndex":{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}}`)
}

func idIndex(c *qt.C) bson.Raw {
	return doc(c, `{"v":{"$numberInt":"2"},"key":{"_id":{"$numberInt":"1"}},"name":"_id_"}`)
}

var limits = inspect.Limits{CollectionBatch: 2, IndexBatch: 2, MaxCollections: 50, MaxIndexes: 10}

func subjects(snapshot inspect.Snapshot) []string {
	var out []string
	for _, record := range snapshot.Records {
		out = append(out, record.Object.Subject.String())
	}
	return out
}

func TestRead_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	cat := &catalog{
		collections: []bson.Raw{
			collectionEntry(c, "users", `{"validator":{"a":{"$exists":true}}}`),
			doc(c, `{"name":"active","type":"view","options":{"viewOn":"users","pipeline":[{"$match":{"a":true}}]},"info":{"readOnly":true}}`),
			collectionEntry(c, "orders.v2", `{}`),
			doc(c, `{"name":"system.views","type":"collection","options":{},"info":{"readOnly":false,"uuid":`+uuid+`}}`),
			doc(c, `{"name":"weather","type":"timeseries","options":{"timeseries":{"timeField":"t","granularity":"seconds","bucketMaxSpanSeconds":{"$numberInt":"3600"}}},"info":{"readOnly":false,"uuid":`+uuid+`}}`),
			doc(c, `{"name":"system.buckets.weather","type":"collection","options":{"clusteredIndex":true},"info":{"readOnly":false,"uuid":`+uuid+`}}`),
			doc(c, `{"name":"future","type":"materialized","options":{},"info":{"readOnly":false}}`),
		},
		indexes: map[string][]bson.Raw{
			"users":     {idIndex(c), doc(c, `{"v":{"$numberInt":"2"},"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true}`), doc(c, `{"v":{"$numberInt":"2"},"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`)},
			"orders.v2": {idIndex(c)},
			"weather":   {doc(c, `{"v":{"$numberInt":"2"},"key":{"m":{"$numberInt":"1"},"t":{"$numberInt":"1"}},"name":"m_1_t_1"}`)},
		},
	}

	snapshot, err := inspect.Read(c.Context(), cat, "app", limits)

	c.Assert(err, qt.IsNil)
	c.Assert(subjects(snapshot), qt.DeepEquals, []string{
		`collection "orders.v2" in database "app"`,
		`collection "users" in database "app"`,
		`collection "weather" in database "app"`,
		`index "_id_" on collection "orders.v2" in database "app"`,
		`index "_id_" on collection "users" in database "app"`,
		`index "a_1" on collection "users" in database "app"`,
		`index "email_1" on collection "users" in database "app"`,
		`index "m_1_t_1" on collection "weather" in database "app"`,
		`view "active" in database "app"`,
	})
	c.Assert(snapshot.Unrepresentable, qt.DeepEquals, []inspect.Unrepresentable{
		{Subject: model.Subject{Kind: model.KindCollection, Database: "app", Name: "future"}, Reason: "listCollections reports a type the provider does not read"},
		{Subject: model.Subject{Kind: model.KindCollection, Database: "app", Name: "system.buckets.weather"}, Reason: "the collection belongs to MongoDB itself and is never managed"},
		{Subject: model.Subject{Kind: model.KindCollection, Database: "app", Name: "system.views"}, Reason: "the collection belongs to MongoDB itself and is never managed"},
	})
	c.Assert(snapshot.CollectionsUnread, qt.IsFalse)
	c.Assert(snapshot.IndexesUnread, qt.HasLen, 0)
	c.Assert(snapshot.Records[2].Object.Collection.Shape(), qt.Equals, model.ShapeTimeSeries)
	c.Assert(snapshot.Records[1].Object.Collection.Observed.UUID, qt.HasLen, 16)
	c.Assert(cat.closed, qt.Equals, 4)
}

// An inspection that reads nothing because the database is empty is a
// complete, empty snapshot.
func TestRead_EmptyDatabase(t *testing.T) {
	c := testcheck.New(t)

	snapshot, err := inspect.Read(c.Context(), &catalog{}, "app", limits)

	c.Assert(err, qt.IsNil)
	c.Assert(snapshot, qt.DeepEquals, inspect.Snapshot{Database: "app"})
}

// A refusal for lack of privilege is a gap the snapshot names, never an
// empty database.
func TestRead_Unauthorized(t *testing.T) {
	c := testcheck.New(t)
	denied := fmt.Errorf("listCollections: %w", inspect.ErrUnauthorized)

	whole, err := inspect.Read(c.Context(), &catalog{collectionsErr: denied}, "app", limits)
	c.Assert(err, qt.IsNil)
	c.Assert(whole, qt.DeepEquals, inspect.Snapshot{Database: "app", CollectionsUnread: true})

	cat := &catalog{
		collections: []bson.Raw{collectionEntry(c, "a", `{}`), collectionEntry(c, "b", `{}`)},
		indexes:     map[string][]bson.Raw{"b": {idIndex(c)}},
		indexesErr:  map[string]error{"a": denied},
	}
	partial, err := inspect.Read(c.Context(), cat, "app", limits)
	c.Assert(err, qt.IsNil)
	c.Assert(partial.IndexesUnread, qt.DeepEquals, []string{"a"})
	c.Assert(subjects(partial), qt.DeepEquals, []string{
		`collection "a" in database "app"`, `collection "b" in database "app"`, `index "_id_" on collection "b" in database "app"`,
	})
}

// A cursor that fails in a later batch, a cancellation between batches, and
// a database beyond the limits are errors: the documents already read never
// pass for the whole database.
func TestRead_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name    string
		entries int
		failAt  int
		cancel  bool
		limits  inspect.Limits
		want    error
	}{
		{"a failed first batch", 5, 1, false, limits, errBatch},
		{"a failed second batch", 5, 2, false, limits, errBatch},
		{"a failed last batch", 5, 3, false, limits, errBatch},
		{"a cancellation between batches", 5, 2, true, limits, context.Canceled},
		{"more collections than the limit", 5, 0, false, inspect.Limits{CollectionBatch: 2, IndexBatch: 2, MaxCollections: 4, MaxIndexes: 10}, inspect.ErrTooMany},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			ctx, cancel := context.WithCancel(c.Context())
			defer cancel()
			cat := &catalog{failAt: test.failAt, indexes: make(map[string][]bson.Raw)}
			for i := range test.entries {
				name := fmt.Sprintf("c%d", i)
				cat.collections = append(cat.collections, collectionEntry(c, name, `{}`))
				cat.indexes[name] = []bson.Raw{idIndex(c)}
			}
			cat.cancel = map[bool]context.CancelFunc{true: cancel}[test.cancel]

			snapshot, err := inspect.Read(ctx, cat, "app", test.limits)

			c.Assert(err, qt.ErrorIs, test.want)
			c.Assert(snapshot, qt.DeepEquals, inspect.Snapshot{})
			c.Assert(cat.closed, qt.Equals, 1)
		})
	}
}

// A listIndexes cursor that fails in a later batch, or a cancellation
// between its batches, is an error too: the collections and indexes already
// read never pass for the whole database.
func TestRead_FailedIndexes(t *testing.T) {
	for _, test := range []struct {
		name   string
		failAt int
		cancel bool
		want   error
	}{
		{"a failed first batch", 1, false, errBatch},
		{"a failed second batch", 2, false, errBatch},
		{"a cancellation between batches", 2, true, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			ctx, cancel := context.WithCancel(c.Context())
			defer cancel()
			cat := &catalog{indexes: make(map[string][]bson.Raw), indexFailAt: map[string]int{"c1": test.failAt}}
			for i := range 3 {
				name := fmt.Sprintf("c%d", i)
				cat.collections = append(cat.collections, collectionEntry(c, name, `{}`))
				cat.indexes[name] = []bson.Raw{idIndex(c), doc(c, `{"v":{"$numberInt":"2"},"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`),
					doc(c, `{"v":{"$numberInt":"2"},"key":{"b":{"$numberInt":"1"}},"name":"b_1"}`)}
			}
			cat.cancel = map[bool]context.CancelFunc{true: cancel}[test.cancel]

			snapshot, err := inspect.Read(ctx, cat, "app", limits)

			c.Assert(err, qt.ErrorIs, test.want)
			c.Assert(snapshot, qt.DeepEquals, inspect.Snapshot{})
			c.Assert(cat.closed, qt.Equals, 3)
		})
	}
}

// A collection that disappears between listCollections and listIndexes
// means the database changed under the read.
func TestRead_Changed(t *testing.T) {
	c := testcheck.New(t)
	cat := &catalog{
		collections: []bson.Raw{collectionEntry(c, "gone", `{}`)},
		indexesErr:  map[string]error{"gone": inspect.ErrNamespaceNotFound},
	}

	snapshot, err := inspect.Read(c.Context(), cat, "app", limits)

	c.Assert(err, qt.ErrorIs, inspect.ErrChanged)
	c.Assert(snapshot, qt.DeepEquals, inspect.Snapshot{})
}

// A catalog entry inspection cannot read is an error, not a skipped entry.
func TestRead_Unexpected(t *testing.T) {
	c := testcheck.New(t)
	cat := &catalog{collections: []bson.Raw{doc(c, `{"type":"collection"}`)}}

	snapshot, err := inspect.Read(c.Context(), cat, "app", limits)

	c.Assert(err, qt.ErrorIs, inspect.ErrUnexpected)
	c.Assert(snapshot, qt.DeepEquals, inspect.Snapshot{})
}

// A collection of a storage name that carries the provider's layout is
// reserved, and its indexes are not read. One without the layout, or a
// view of such a name, is not described: the provider reads it neither as
// its state nor as a schema object, so no plan changes or drops it.
func TestRead_Reserved(t *testing.T) {
	c := testcheck.New(t)
	history := `{"validator":{"$jsonSchema":{"title":"ptah.run/mongodb history layout 1","bsonType":"object"}},"validationLevel":"strict","validationAction":"error"}`
	cat := &catalog{
		collections: []bson.Raw{
			collectionEntry(c, "ptah.history", history),
			collectionEntry(c, "ptah.checkpoints", `{}`),
			doc(c, `{"name":"ptah.locks","type":"view","options":{"viewOn":"users","pipeline":[]},"info":{"readOnly":true}}`),
		},
		indexes:    map[string][]bson.Raw{"ptah.checkpoints": {idIndex(c)}},
		indexesErr: map[string]error{"ptah.history": errBatch},
	}

	snapshot, err := inspect.Read(c.Context(), cat, "app", limits)

	c.Assert(err, qt.IsNil)
	c.Assert(snapshot.Reserved, qt.DeepEquals, []inspect.Reserved{{Name: "ptah.history", Purpose: model.HistoryStorage}})
	c.Assert(subjects(snapshot), qt.HasLen, 0)
	c.Assert(snapshot.Unrepresentable, qt.DeepEquals, []inspect.Unrepresentable{
		{Subject: model.Subject{Kind: model.KindCollection, Database: "app", Name: "ptah.checkpoints"}, Reason: foreignStorage},
		{Subject: model.Subject{Kind: model.KindView, Database: "app", Name: "ptah.locks"}, Reason: foreignStorage},
	})
	c.Assert(snapshot.IndexesUnread, qt.HasLen, 0)
}

const foreignStorage = "the name is one the provider keeps its migration state under, and the object lacks the provider's layout; " +
	"rename it to use migrations on this database"

// A collection that uses Queryable Encryption is not described, and its
// indexes are not read: the client that holds the keys owns its encryption
// schema, so no plan changes or drops it.
func TestRead_QueryableEncryption(t *testing.T) {
	c := testcheck.New(t)
	cat := &catalog{
		collections: []bson.Raw{
			collectionEntry(c, "patients", `{"encryptedFields":{"escCollection":"enxcol_.patients.esc","ecocCollection":"enxcol_.patients.ecoc",`+
				`"fields":[{"keyId":{"$binary":{"base64":"ASNFZ4mrze8BI0VniavN7w==","subType":"04"}},"path":"ssn","bsonType":"string","queries":[{"queryType":"equality"}]}]}}`),
			collectionEntry(c, "users", `{}`),
		},
		indexes: map[string][]bson.Raw{"patients": {idIndex(c)}, "users": {idIndex(c)}},
	}

	snapshot, err := inspect.Read(c.Context(), cat, "app", limits)

	c.Assert(err, qt.IsNil)
	c.Assert(subjects(snapshot), qt.DeepEquals, []string{`collection "users" in database "app"`, `index "_id_" on collection "users" in database "app"`})
	c.Assert(snapshot.Unrepresentable, qt.DeepEquals, []inspect.Unrepresentable{{
		Subject: model.Subject{Kind: model.KindCollection, Database: "app", Name: "patients"},
		Reason:  "the collection uses Queryable Encryption (encryptedFields), which the provider does not model; it is never changed or dropped",
	}})
}

// The layout is the validator's title and the collection's type together.
func TestOwnStorage(t *testing.T) {
	tests := []struct {
		name    string
		purpose model.StoragePurpose
		kind    string
		options string
		want    bool
	}{
		{"the history layout", model.HistoryStorage, "collection", `{"validator":{"$jsonSchema":{"title":"ptah.run/mongodb history layout 1"}}}`, true},
		{"the lock layout", model.LockStorage, "collection", `{"validator":{"$jsonSchema":{"title":"ptah.run/mongodb lock layout 1"}}}`, true},
		{"the checkpoint layout", model.CheckpointStorage, "collection", `{"validator":{"$jsonSchema":{"title":"ptah.run/mongodb checkpoint layout 1"}}}`, true},
		{"another purpose's layout", model.LockStorage, "collection", `{"validator":{"$jsonSchema":{"title":"ptah.run/mongodb history layout 1"}}}`, false},
		{"another layout version", model.HistoryStorage, "collection", `{"validator":{"$jsonSchema":{"title":"ptah.run/mongodb history layout 2"}}}`, false},
		{"no validator", model.HistoryStorage, "collection", `{}`, false},
		{"a view", model.HistoryStorage, "view", `{"validator":{"$jsonSchema":{"title":"ptah.run/mongodb history layout 1"}}}`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			c.Assert(inspect.OwnStorage(test.purpose, test.kind, doc(c, test.options)), qt.Equals, test.want)
		})
	}
}
