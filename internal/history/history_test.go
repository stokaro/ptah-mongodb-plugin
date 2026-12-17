package history_test

import (
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/history"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

func revision(version string, state protocol.HistoryRevision_State) *protocol.HistoryRevision {
	return &protocol.HistoryRevision{
		Version: version, Description: "plans", State: state, Direction: protocol.HistoryRevision_UP, Applied: 2, Total: 3,
		Error: "a unit failed", ErrorStatement: "unit 3", ExecutionNanoseconds: 41, Checksum: "sum", AppliedAtSeconds: 1767225600,
		AppliedAtNanos: 5, OperatorVersion: "v1",
	}
}

func marshal(c *qt.C, doc any) bson.Raw {
	raw, err := bson.Marshal(doc)
	c.Assert(err, qt.IsNil)
	return raw
}

// A history document reads back to the store it was written from.
func TestDecode_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	store := history.Store{Version: 7, Revisions: []*protocol.HistoryRevision{
		revision("20260101000000", protocol.HistoryRevision_APPLIED), revision("20260102000000", protocol.HistoryRevision_FAILED),
	}}
	got, err := history.Decode(marshal(c, store.Document("ptah_schema_migrations")))
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.CmpEquals(protocmp.Transform()), store)
	empty, err := history.Decode(marshal(c, history.Empty("t")))
	c.Assert(err, qt.IsNil)
	c.Assert(empty, qt.CmpEquals(protocmp.Transform()), history.Store{Revisions: make([]*protocol.HistoryRevision, 0)})
}

// A document outside the layout is refused rather than read in part.
func TestDecode_FailurePath(t *testing.T) {
	stored := history.Store{Revisions: []*protocol.HistoryRevision{revision("1", protocol.HistoryRevision_APPLIED)}}.Document("t")
	revisions := func(change func(bson.D) bson.D) bson.D {
		return bson.D{{Key: "_id", Value: "t"}, {Key: "version", Value: int64(0)}, {Key: "revisions", Value: bson.A{change(stored[2].Value.(bson.A)[0].(bson.D))}}}
	}
	tests := []struct {
		name string
		doc  bson.D
	}{
		{"a missing version", bson.D{{Key: "_id", Value: "t"}, {Key: "revisions", Value: bson.A{}}}},
		{"an extra field", bson.D{{Key: "_id", Value: "t"}, {Key: "version", Value: int64(0)}, {Key: "revisions", Value: bson.A{}}, {Key: "ttl", Value: true}}},
		{"a version of int32", bson.D{{Key: "_id", Value: "t"}, {Key: "version", Value: int32(0)}, {Key: "revisions", Value: bson.A{}}}},
		{"a negative version", bson.D{{Key: "_id", Value: "t"}, {Key: "version", Value: int64(-1)}, {Key: "revisions", Value: bson.A{}}}},
		{"revisions not an array", bson.D{{Key: "_id", Value: "t"}, {Key: "version", Value: int64(0)}, {Key: "revisions", Value: bson.D{}}}},
		{"a revision not a document", bson.D{{Key: "_id", Value: "t"}, {Key: "version", Value: int64(0)}, {Key: "revisions", Value: bson.A{"x"}}}},
		{"a revision without a field", revisions(func(d bson.D) bson.D { return d[1:] })},
		{"an unknown state", revisions(func(d bson.D) bson.D {
			return append(bson.D{d[0], d[1], {Key: "state", Value: "DONE"}}, d[3:]...)
		})},
		{"a total of int32", revisions(func(d bson.D) bson.D {
			return append(append(bson.D{}, d[:5]...), append(bson.D{{Key: "total", Value: int32(3)}}, d[6:]...)...)
		})},
		{"a revision the protocol refuses", revisions(func(d bson.D) bson.D {
			return append(bson.D{{Key: "version", Value: "not a version"}}, d[1:]...)
		})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			got, err := history.Decode(marshal(c, tc.doc))
			c.Assert(err, qt.ErrorIs, history.ErrLayout)
			c.Assert(got.Revisions, qt.IsNil)
		})
	}
}

// A compare-and-swap inserts a revision that is absent, replaces or removes
// one that equals the expectation, and leaves its input unchanged.
func TestApply_HappyPath(t *testing.T) {
	applied := revision("1", protocol.HistoryRevision_APPLIED)
	pending := revision("2", protocol.HistoryRevision_PENDING)
	done := revision("2", protocol.HistoryRevision_APPLIED)
	tests := []struct {
		name                  string
		expected, replacement *protocol.HistoryRevision
		want                  []*protocol.HistoryRevision
	}{
		{"insert", nil, revision("3", protocol.HistoryRevision_PENDING), []*protocol.HistoryRevision{applied, pending, revision("3", protocol.HistoryRevision_PENDING)}},
		{"replace", pending, done, []*protocol.HistoryRevision{applied, done}},
		{"delete", applied, nil, []*protocol.HistoryRevision{pending}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			stored := []*protocol.HistoryRevision{applied, pending}
			got, err := history.Apply(stored, tc.expected, tc.replacement)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.CmpEquals(protocmp.Transform()), tc.want)
			c.Assert(stored, qt.CmpEquals(protocmp.Transform()), []*protocol.HistoryRevision{applied, pending})
		})
	}
}

// A compare-and-swap whose expectation is not the stored revision changes
// nothing.
func TestApply_FailurePath(t *testing.T) {
	applied := revision("1", protocol.HistoryRevision_APPLIED)
	changed := revision("1", protocol.HistoryRevision_APPLIED)
	changed.Checksum = "other"
	tests := []struct {
		name                  string
		expected, replacement *protocol.HistoryRevision
	}{
		{"an insert of a stored version", nil, revision("1", protocol.HistoryRevision_PENDING)},
		{"a replacement of a changed revision", changed, revision("1", protocol.HistoryRevision_FAILED)},
		{"a replacement of an absent revision", revision("9", protocol.HistoryRevision_PENDING), revision("9", protocol.HistoryRevision_APPLIED)},
		{"a deletion of a changed revision", changed, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			got, err := history.Apply([]*protocol.HistoryRevision{applied}, tc.expected, tc.replacement)
			c.Assert(err, qt.ErrorIs, history.ErrConflict)
			c.Assert(got, qt.IsNil)
		})
	}
}

// A history holds at most the revisions one read returns.
func TestApply_FailurePath_Full(t *testing.T) {
	c := testcheck.New(t)
	full := make([]*protocol.HistoryRevision, 10000)
	for i := range full {
		full[i] = revision(strconv.Itoa(i+1), protocol.HistoryRevision_APPLIED)
	}
	got, err := history.Apply(full, nil, revision("99999999999999", protocol.HistoryRevision_PENDING))
	c.Assert(err, qt.ErrorIs, history.ErrFull)
	c.Assert(got, qt.IsNil)
}
