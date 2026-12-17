// Package inspect reads the collections, views and indexes of one database
// into a snapshot, through a Catalog that runs listCollections and
// listIndexes. It is read-only: it runs no command that creates or changes
// anything.
//
// A snapshot is all or nothing. Every cursor is read to its end in bounded
// batches; a batch that fails, a cancellation, or more objects than the
// limits allow is an error, never a shorter snapshot. Only a refusal the
// server answers with Unauthorized is reported as a gap in the snapshot: the
// whole database when listCollections is refused, one collection's indexes
// when listIndexes is.
package inspect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// Cursor is a server cursor read one document at a time. Next reports false
// at the end and on failure; Err tells them apart.
type Cursor interface {
	Next(ctx context.Context) bool
	Current() bson.Raw
	Err() error
	Close(ctx context.Context) error
}

// Catalog runs the read commands inspection needs against one database.
// Each returns an error wrapping ErrUnauthorized when the server refuses the
// command for lack of privilege, and ErrNamespaceNotFound when listIndexes
// names a collection that does not exist.
type Catalog interface {
	ListCollections(ctx context.Context, batchSize int32) (Cursor, error)
	ListIndexes(ctx context.Context, collection string, batchSize int32) (Cursor, error)
}

// Errors a Catalog or Read returns.
var (
	// ErrUnauthorized reports a command the server refused for lack of
	// privilege.
	ErrUnauthorized = errors.New("the server refused the command for lack of privilege")
	// ErrNamespaceNotFound reports listIndexes on a collection that does
	// not exist.
	ErrNamespaceNotFound = errors.New("the collection does not exist")
	// ErrChanged reports a database that changed while it was read: a
	// collection listCollections reported was gone when its indexes were
	// read.
	ErrChanged = errors.New("the database changed during inspection; inspect again")
	// ErrTooMany reports more objects than Limits allows. Inspection never
	// truncates.
	ErrTooMany = errors.New("the database holds more objects than inspection reads")
	// ErrUnexpected reports a document the server returned in a shape
	// inspection does not read.
	ErrUnexpected = errors.New("the server returned a catalog entry inspection does not read")
)

// Limits bounds one inspection.
type Limits struct {
	// CollectionBatch and IndexBatch are the cursor batch sizes.
	CollectionBatch int32
	IndexBatch      int32
	// MaxCollections is the most collections and views one database may
	// hold; MaxIndexes the most indexes one collection may hold.
	MaxCollections int
	MaxIndexes     int
}

// DefaultLimits are the limits the provider inspects with. MongoDB allows 64
// indexes on a collection, so MaxIndexes is never reached on a consistent
// catalog.
var DefaultLimits = Limits{CollectionBatch: 500, IndexBatch: 100, MaxCollections: 10000, MaxIndexes: 1000}

// Record is one object the snapshot read in full.
type Record struct {
	Object model.Object
	// Payload is the object's provider payload.
	Payload []byte
}

// Unrepresentable is an object the snapshot found and does not describe,
// with the reason.
type Unrepresentable struct {
	Subject model.Subject
	Reason  string
}

// Snapshot is what one inspection read.
type Snapshot struct {
	Database string
	// Records are the collections, views and indexes read in full, ordered
	// by kind, then collection, then name.
	Records []Record
	// Unrepresentable are the objects found and not described: collections
	// MongoDB owns, Queryable Encryption collections, collections under a
	// storage name without the provider's layout, and catalog entries of a
	// shape the provider does not read. Their indexes are not read.
	// Ordered like Records.
	Unrepresentable []Unrepresentable
	// CollectionsUnread reports that listCollections was refused for lack
	// of privilege: nothing is known about the database's collections,
	// views or indexes.
	CollectionsUnread bool
	// IndexesUnread names the collections whose listIndexes was refused for
	// lack of privilege, in order.
	IndexesUnread []string
	// Reserved are the collections the provider keeps its own state in,
	// each found with the layout the provider creates it with, ordered by
	// name. Their indexes are not read.
	Reserved []Reserved
}

// Reserved is one collection of the provider's own storage.
type Reserved struct {
	Name    string
	Purpose model.StoragePurpose
}

// Read inspects database through catalog. It returns a complete snapshot or
// an error; it never returns a snapshot that a failed cursor shortened.
func Read(ctx context.Context, catalog Catalog, database string, limits Limits) (Snapshot, error) {
	snapshot := Snapshot{Database: database}
	entries, err := drain(ctx, func() (Cursor, error) { return catalog.ListCollections(ctx, limits.CollectionBatch) }, limits.MaxCollections)
	if errors.Is(err, ErrUnauthorized) {
		snapshot.CollectionsUnread = true
		return snapshot, nil
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("listCollections: %w", err)
	}
	var collections []string
	for _, entry := range entries {
		name, indexed, err := snapshot.addCollection(entry)
		if err != nil {
			return Snapshot{}, err
		}
		if indexed {
			collections = append(collections, name)
		}
	}
	slices.Sort(collections)
	for _, collection := range collections {
		specs, err := drain(ctx, func() (Cursor, error) { return catalog.ListIndexes(ctx, collection, limits.IndexBatch) }, limits.MaxIndexes)
		switch {
		case errors.Is(err, ErrUnauthorized):
			snapshot.IndexesUnread = append(snapshot.IndexesUnread, collection)
			continue
		case errors.Is(err, ErrNamespaceNotFound):
			return Snapshot{}, ErrChanged
		case err != nil:
			return Snapshot{}, fmt.Errorf("listIndexes: %w", err)
		}
		for _, spec := range specs {
			if err := snapshot.addIndex(collection, spec); err != nil {
				return Snapshot{}, err
			}
		}
	}
	snapshot.sort()
	return snapshot, nil
}

// drain reads a whole cursor. A failure while opening it, while reading any
// batch, or while closing it is returned, and so is reading more than limit
// documents.
func drain(ctx context.Context, open func() (Cursor, error), limit int) (documents []bson.Raw, err error) {
	cursor, err := open()
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := cursor.Close(context.WithoutCancel(ctx)); closeErr != nil && err == nil {
			documents, err = nil, closeErr
		}
	}()
	for cursor.Next(ctx) {
		if len(documents) == limit {
			return nil, fmt.Errorf("%w: more than %d", ErrTooMany, limit)
		}
		documents = append(documents, slices.Clone(cursor.Current()))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	// A cursor reports false from Next when its context ends before the
	// server answered; a driver may leave Err nil then.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return documents, nil
}

// addCollection adds one listCollections entry. It returns the collection
// name and whether its indexes are to be read: a collection or time-series
// collection the provider describes.
func (s *Snapshot) addCollection(entry bson.Raw) (string, bool, error) {
	if err := codec.Check(entry, codec.Payload); err != nil {
		return "", false, fmt.Errorf("%w: %w", ErrUnexpected, err)
	}
	name, ok := entry.Lookup("name").StringValueOK()
	if !ok {
		return "", false, fmt.Errorf("%w: a listCollections entry has no name", ErrUnexpected)
	}
	kind, _ := entry.Lookup("type").StringValueOK()
	subject := model.Subject{Kind: model.KindCollection, Database: s.Database, Name: name}
	if kind == "view" {
		subject.Kind = model.KindView
	}
	if model.ValidateCollectionName(name) != nil {
		s.unrepresentable(subject, "the name is not one MongoDB accepts for a new collection")
		return name, false, nil
	}
	if model.ProtectedCollection(name) {
		s.unrepresentable(subject, "the collection belongs to MongoDB itself and is never managed")
		return name, false, nil
	}
	options, ok := entry.Lookup("options").DocumentOK()
	if !ok {
		options = bson.Raw{5, 0, 0, 0, 0}
	}
	if purpose := model.StorageCollection(name); purpose != model.NoStorage {
		if !OwnStorage(purpose, kind, options) {
			s.unrepresentable(subject, foreignStorage)
			return name, false, nil
		}
		s.Reserved = append(s.Reserved, Reserved{Name: name, Purpose: purpose})
		return name, false, nil
	}
	if _, encrypted := options.Lookup("encryptedFields").DocumentOK(); encrypted {
		s.unrepresentable(subject, queryableEncryption)
		return name, false, nil
	}
	var payload []byte
	object := model.Object{Subject: subject}
	switch kind {
	case "view":
		view := model.View{Options: options}
		encoded, err := view.Payload()
		if err == nil {
			_, err = model.DecodeView(encoded)
		}
		if err != nil {
			s.unrepresentable(subject, "the view's options are not ones the provider reads")
			return name, false, nil
		}
		object.View, payload = &view, encoded
	case "collection", "timeseries":
		info, _ := entry.Lookup("info").DocumentOK()
		observation := &model.CollectionObservation{Type: kind}
		observation.ReadOnly, _ = info.Lookup("readOnly").BooleanOK()
		if subtype, data, ok := info.Lookup("uuid").BinaryOK(); ok && subtype == bson.TypeBinaryUUID && len(data) == 16 {
			observation.UUID = slices.Clone(data)
		}
		collection := model.Collection{Options: options, Observed: observation}
		encoded, err := collection.Payload()
		if err != nil {
			return "", false, fmt.Errorf("%w: %w", ErrUnexpected, err)
		}
		object.Collection, payload = &collection, encoded
	default:
		s.unrepresentable(subject, "listCollections reports a type the provider does not read")
		return name, false, nil
	}
	s.Records = append(s.Records, Record{Object: object, Payload: payload})
	// A view has no indexes; listIndexes on one fails with
	// CommandNotSupportedOnView.
	return name, kind != "view", nil
}

// The reasons a collection is found and not described for what it holds
// rather than for its shape.
const (
	// foreignStorage is a collection under a name the provider keeps its
	// migration state in, without the layout the provider creates it with.
	// The provider neither reads it as its state nor manages it as a
	// collection: a plan that could drop it would drop data the provider
	// did not write, and migrations refuse to use it as state.
	foreignStorage = "the name is one the provider keeps its migration state under, and the object lacks the provider's layout; " +
		"rename it to use migrations on this database"
	// queryableEncryption is a collection with encryptedFields. Its
	// encryption schema and the state collections beside it are written by
	// a client that holds the keys, so the provider never changes or drops
	// it.
	queryableEncryption = "the collection uses Queryable Encryption (encryptedFields), which the provider does not model; it is never changed or dropped"
)

func (s *Snapshot) addIndex(collection string, spec bson.Raw) error {
	if err := codec.Check(spec, codec.Payload); err != nil {
		return fmt.Errorf("%w: %w", ErrUnexpected, err)
	}
	name, ok := spec.Lookup("name").StringValueOK()
	if !ok {
		return fmt.Errorf("%w: a listIndexes entry has no name", ErrUnexpected)
	}
	subject := model.Subject{Kind: model.KindIndex, Database: s.Database, Collection: collection, Name: name}
	index := model.Index{Spec: spec}
	payload, err := index.Payload()
	if err == nil {
		_, err = model.DecodeIndex(payload)
	}
	if err != nil || model.ValidateIndexName(name) != nil {
		s.unrepresentable(subject, "the index specification is not one the provider reads")
		return nil
	}
	s.Records = append(s.Records, Record{Object: model.Object{Subject: subject, Index: &index}, Payload: payload})
	return nil
}

func (s *Snapshot) unrepresentable(subject model.Subject, reason string) {
	s.Unrepresentable = append(s.Unrepresentable, Unrepresentable{Subject: subject, Reason: reason})
}

// OwnStorage reports whether a listCollections entry of a storage name, its
// type and options, is a collection the provider created for purpose: a
// collection whose validator carries the provider's layout. A collection of
// that name without it is found and not described: the provider neither
// reads nor writes it as its storage, and no plan changes or drops it.
func OwnStorage(purpose model.StoragePurpose, kind string, options bson.Raw) bool {
	title, _ := options.Lookup("validator", "$jsonSchema", "title").StringValueOK()
	return kind == "collection" && title == model.StorageLayout(purpose)
}

func (s *Snapshot) sort() {
	slices.SortFunc(s.Records, func(a, b Record) int { return compareSubjects(a.Object.Subject, b.Object.Subject) })
	slices.SortFunc(s.Unrepresentable, func(a, b Unrepresentable) int { return compareSubjects(a.Subject, b.Subject) })
	slices.SortFunc(s.Reserved, func(a, b Reserved) int { return cmp.Compare(a.Name, b.Name) })
}

func compareSubjects(a, b model.Subject) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Collection, b.Collection), cmp.Compare(a.Name, b.Name))
}
