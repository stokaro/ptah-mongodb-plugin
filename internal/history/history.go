// Package history is the layout of the provider's migration history: one
// document for each history table the host names, in the ptah.history
// collection of the target database, holding every revision of that history
// and a version that each write raises. Every write is one update of that
// document, which is atomic on a standalone server and a replica set alike:
// a compare-and-swap of one revision matches the expected revision inside
// the document, and a transaction's commit replaces the document only while
// its version is still the one the transaction read.
//
// The package reads and writes the document's bytes, applies a host's
// compare-and-swap to a list of revisions, and writes the same
// compare-and-swap as a filter and an update. It talks to no server.
package history

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
)

// Errors of the package.
var (
	// ErrLayout reports a history document that is not in the provider's
	// layout.
	ErrLayout = errors.New("the history document is not in the provider's layout")
	// ErrConflict reports a mutation whose expected revision is not the
	// stored one: changed, missing, or present where the host expected none.
	ErrConflict = errors.New("the stored revision is not the one the mutation expects")
	// ErrFull reports an insertion into a history that holds the most
	// revisions a read returns.
	ErrFull = errors.New("the history holds the most revisions a read returns")
)

// Store is one history: the document's version and its revisions in the
// order they were inserted.
type Store struct {
	Version   int64
	Revisions []*protocol.HistoryRevision
}

// revisionKeys are the fields of a stored revision, in the order the
// document writes them.
var revisionKeys = []string{
	"version", "description", "state", "direction", "applied", "total", "error", "errorStatement",
	"executionNanoseconds", "checksum", "appliedAt", "operatorVersion",
}

// documentKeys are the fields of a history document.
var documentKeys = []string{"_id", "version", "revisions"}

// Empty returns the document of a history with no revision.
func Empty(table string) bson.D {
	return Store{}.Document(table)
}

// Document returns the history document of table holding s.
func (s Store) Document(table string) bson.D {
	revisions := make(bson.A, 0, len(s.Revisions))
	for _, revision := range s.Revisions {
		revisions = append(revisions, revisionDocument(revision))
	}
	return bson.D{{Key: "_id", Value: table}, {Key: "version", Value: s.Version}, {Key: "revisions", Value: revisions}}
}

func revisionDocument(r *protocol.HistoryRevision) bson.D {
	return bson.D{
		{Key: "version", Value: r.GetVersion()},
		{Key: "description", Value: r.GetDescription()},
		{Key: "state", Value: r.GetState().String()},
		{Key: "direction", Value: r.GetDirection().String()},
		{Key: "applied", Value: int64(r.GetApplied())}, // #nosec G115 -- the SDK bounds a total to 2^31-1, and applied to the total
		{Key: "total", Value: int64(r.GetTotal())},     // #nosec G115 -- as above
		{Key: "error", Value: r.GetError()},
		{Key: "errorStatement", Value: r.GetErrorStatement()},
		{Key: "executionNanoseconds", Value: r.GetExecutionNanoseconds()},
		{Key: "checksum", Value: r.GetChecksum()},
		{Key: "appliedAt", Value: bson.D{{Key: "seconds", Value: r.GetAppliedAtSeconds()}, {Key: "nanos", Value: r.GetAppliedAtNanos()}}},
		{Key: "operatorVersion", Value: r.GetOperatorVersion()},
	}
}

// Decode reads a history document. Every field must be present with its
// type, and no other field may be.
func Decode(doc bson.Raw) (Store, error) {
	values, err := fieldsOf(doc, documentKeys)
	if err != nil {
		return Store{}, err
	}
	version, ok := values["version"].Int64OK()
	if !ok || version < 0 {
		return Store{}, fmt.Errorf("%w: version is a 64-bit integer", ErrLayout)
	}
	array, ok := values["revisions"].ArrayOK()
	if !ok {
		return Store{}, fmt.Errorf("%w: revisions is an array", ErrLayout)
	}
	items, err := array.Values()
	if err != nil {
		return Store{}, fmt.Errorf("%w: revisions is an array", ErrLayout)
	}
	store := Store{Version: version, Revisions: make([]*protocol.HistoryRevision, 0, len(items))}
	for _, item := range items {
		revisionDoc, ok := item.DocumentOK()
		if !ok {
			return Store{}, fmt.Errorf("%w: a revision is a document", ErrLayout)
		}
		revision, err := decodeRevision(revisionDoc)
		if err != nil {
			return Store{}, err
		}
		store.Revisions = append(store.Revisions, revision)
	}
	return store, nil
}

func fieldsOf(doc bson.Raw, keys []string) (map[string]bson.RawValue, error) {
	elements, err := doc.Elements()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLayout, err)
	}
	values := make(map[string]bson.RawValue, len(elements))
	for _, element := range elements {
		if !slices.Contains(keys, element.Key()) {
			return nil, fmt.Errorf("%w: it holds a field the layout does not define", ErrLayout)
		}
		values[element.Key()] = element.Value()
	}
	if len(values) != len(keys) {
		return nil, fmt.Errorf("%w: a field of the layout is missing", ErrLayout)
	}
	return values, nil
}

func decodeRevision(doc bson.Raw) (*protocol.HistoryRevision, error) {
	values, err := fieldsOf(doc, revisionKeys)
	if err != nil {
		return nil, err
	}
	revision := &protocol.HistoryRevision{}
	texts := map[string]*string{
		"version": &revision.Version, "description": &revision.Description, "error": &revision.Error,
		"errorStatement": &revision.ErrorStatement, "checksum": &revision.Checksum, "operatorVersion": &revision.OperatorVersion,
	}
	for key, target := range texts {
		var ok bool
		if *target, ok = values[key].StringValueOK(); !ok {
			return nil, fmt.Errorf("%w: %s is a string", ErrLayout, key)
		}
	}
	state, _ := values["state"].StringValueOK()
	direction, _ := values["direction"].StringValueOK()
	stateValue, stateKnown := protocol.HistoryRevision_State_value[state]
	directionValue, directionKnown := protocol.HistoryRevision_Direction_value[direction]
	if !stateKnown || !directionKnown {
		return nil, fmt.Errorf("%w: state and direction are names the protocol defines", ErrLayout)
	}
	revision.State, revision.Direction = protocol.HistoryRevision_State(stateValue), protocol.HistoryRevision_Direction(directionValue)
	applied, okApplied := values["applied"].Int64OK()
	total, okTotal := values["total"].Int64OK()
	duration, okDuration := values["executionNanoseconds"].Int64OK()
	if !okApplied || !okTotal || !okDuration || applied < 0 || total < 0 {
		return nil, fmt.Errorf("%w: applied, total and executionNanoseconds are 64-bit integers", ErrLayout)
	}
	revision.Applied, revision.Total, revision.ExecutionNanoseconds = uint64(applied), uint64(total), duration
	appliedAt, ok := values["appliedAt"].DocumentOK()
	if !ok {
		return nil, fmt.Errorf("%w: appliedAt is a document", ErrLayout)
	}
	seconds, okSeconds := appliedAt.Lookup("seconds").Int64OK()
	nanos, okNanos := appliedAt.Lookup("nanos").Int32OK()
	if !okSeconds || !okNanos {
		return nil, fmt.Errorf("%w: appliedAt holds seconds and nanos", ErrLayout)
	}
	revision.AppliedAtSeconds, revision.AppliedAtNanos = seconds, nanos
	if err := provider.ValidateHistoryRevision(protocol.HistoryScope_NATIVE, revision); err != nil {
		return nil, fmt.Errorf("%w: a stored revision is not one the protocol carries", ErrLayout)
	}
	return revision, nil
}

// Mutation returns the filter and the update that apply one
// compare-and-swap to the history document of table in place, as Apply
// does to a list. The filter matches only when the swap holds: no revision
// of the replacement's version and room for one more, for an insertion; the
// expected revision, field for field, for a replacement or a removal. The
// update raises the document's version.
func Mutation(table string, expected, replacement *protocol.HistoryRevision) (filter, update bson.D) {
	filter = bson.D{{Key: "_id", Value: table}}
	raise := bson.E{Key: "$inc", Value: bson.D{{Key: "version", Value: int64(1)}}}
	switch {
	case expected == nil:
		filter = append(filter,
			bson.E{Key: "revisions.version", Value: bson.D{{Key: "$ne", Value: replacement.GetVersion()}}},
			bson.E{Key: "revisions." + strconv.Itoa(provider.MaxHistoryRevisions-1), Value: bson.D{{Key: "$exists", Value: false}}},
		)
		return filter, bson.D{{Key: "$push", Value: bson.D{{Key: "revisions", Value: revisionDocument(replacement)}}}, raise}
	case replacement == nil:
		filter = append(filter, bson.E{Key: "revisions", Value: revisionDocument(expected)})
		return filter, bson.D{{Key: "$pull", Value: bson.D{{Key: "revisions", Value: revisionDocument(expected)}}}, raise}
	default:
		filter = append(filter, bson.E{Key: "revisions", Value: revisionDocument(expected)})
		return filter, bson.D{{Key: "$set", Value: bson.D{{Key: "revisions.$", Value: revisionDocument(replacement)}}}, raise}
	}
}

// Apply returns revisions after one compare-and-swap. With no expected
// revision it inserts replacement only when no revision of its version is
// stored; otherwise expected must equal the stored revision of its version
// field for field, and replacement takes its place or, when nil, removes
// it. revisions is not changed.
func Apply(revisions []*protocol.HistoryRevision, expected, replacement *protocol.HistoryRevision) ([]*protocol.HistoryRevision, error) {
	version := replacement.GetVersion()
	if expected != nil {
		version = expected.GetVersion()
	}
	at := slices.IndexFunc(revisions, func(stored *protocol.HistoryRevision) bool { return stored.GetVersion() == version })
	out := slices.Clone(revisions)
	switch {
	case expected == nil && at >= 0:
		return nil, ErrConflict
	case expected == nil:
		if len(out) >= provider.MaxHistoryRevisions {
			return nil, ErrFull
		}
		return append(out, proto.CloneOf(replacement)), nil
	case at < 0 || !proto.Equal(revisions[at], expected):
		return nil, ErrConflict
	case replacement == nil:
		return slices.Delete(out, at, at+1), nil
	default:
		out[at] = proto.CloneOf(replacement)
		return out, nil
	}
}
