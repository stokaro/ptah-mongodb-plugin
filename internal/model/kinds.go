package model

import (
	"errors"
	"fmt"
	"strings"

	protocol "ptah.run/provider-sdk/protocol/experimental"
)

// Engine is the engine identifier the provider serves.
const Engine = "mongodb"

// Object kinds. A kind is also the Reference.kind of the object it names.
const (
	KindCollection = "ptah.run/mongodb/collection"
	KindView       = "ptah.run/mongodb/view"
	KindIndex      = "ptah.run/mongodb/index"
)

// Change kinds: the CHANGE model a comparison returns for each object kind.
const (
	ChangeCollection = "ptah.run/mongodb/collection-change"
	ChangeView       = "ptah.run/mongodb/view-change"
	ChangeIndex      = "ptah.run/mongodb/index-change"
)

// SchemaVersion is the payload schema version of every kind.
const SchemaVersion = 1

// IDIndexName is the name of the index on _id that every collection other
// than a clustered or time-series one has. It is never dropped.
const IDIndexName = "_id_"

// ErrReference reports a reference that does not address a MongoDB object of
// its kind.
var ErrReference = errors.New("invalid MongoDB object reference")

// Subject is the parsed identity of one object.
type Subject struct {
	Kind     string
	Database string
	// Collection is the collection an index belongs to; empty otherwise.
	Collection string
	Name       string
}

// ChangeKind returns the change kind of an object kind, or "" for a kind the
// provider does not own.
func ChangeKind(kind string) string {
	switch kind {
	case KindCollection:
		return ChangeCollection
	case KindView:
		return ChangeView
	case KindIndex:
		return ChangeIndex
	default:
		return ""
	}
}

// Reference returns the protocol reference of s. A collection and a view are
// named by database and name; an index by database, its collection as the
// single path component, and its name.
func (s Subject) Reference() *protocol.Reference {
	ref := &protocol.Reference{Engine: Engine, Database: s.Database, Kind: s.Kind, Name: s.Name}
	if s.Kind == KindIndex {
		ref.Path = []string{s.Collection}
	}
	return ref
}

// Identity returns the comparison identity of s. MongoDB compares every name
// exactly, so each part's normalized spelling equals its source spelling.
func (s Subject) Identity() *protocol.ComparisonIdentity {
	identity := &protocol.ComparisonIdentity{Kind: s.Kind, Database: exactPart(s.Database), Name: exactPart(s.Name)}
	if s.Kind == KindIndex {
		identity.Path = []*protocol.ComparisonPart{exactPart(s.Collection)}
	}
	return identity
}

// Local returns the subject without its database: the identity a declared
// object has, and the one an observed object has once its database is
// checked against the session's.
func (s Subject) Local() Subject {
	s.Database = ""
	return s
}

// Namespace returns the collection or view name the subject lives in: its own
// name, or an index's collection.
func (s Subject) Namespace() string {
	if s.Kind == KindIndex {
		return s.Collection
	}
	return s.Name
}

// String renders s for a diagnostic. The rendering is for people only and is
// never parsed: a name may contain the separator.
func (s Subject) String() string {
	var text string
	switch s.Kind {
	case KindIndex:
		text = fmt.Sprintf("index %q on collection %q", s.Name, s.Collection)
	case KindView:
		text = fmt.Sprintf("view %q", s.Name)
	default:
		text = fmt.Sprintf("collection %q", s.Name)
	}
	if s.Database != "" {
		text += fmt.Sprintf(" in database %q", s.Database)
	}
	return text
}

func exactPart(value string) *protocol.ComparisonPart {
	if value == "" {
		return nil
	}
	return &protocol.ComparisonPart{Source: value, Normalized: value}
}

// Spelled reports whether part names something. A host may send a part it
// has no value for as an empty message rather than leave it out, and the
// SDK compares the two alike, so an empty part is no part: Ptah's host sends
// every identity with an empty database, catalog, schema and parent.
func Spelled(part *protocol.ComparisonPart) bool {
	return part.GetSource() != "" || part.GetNormalized() != ""
}

// ParseIdentity reads a comparison identity as ParseReference reads a
// reference, from the normalized spelling of each part, and refuses a parent
// and a signature, which no MongoDB object has.
func ParseIdentity(identity *protocol.ComparisonIdentity) (Subject, error) {
	if Spelled(identity.GetParent()) || len(identity.GetSignature()) != 0 {
		return Subject{}, fmt.Errorf("%w: a MongoDB object has no parent or signature", ErrReference)
	}
	ref := &protocol.Reference{Engine: Engine, Kind: identity.GetKind(), Database: identity.GetDatabase().GetNormalized(),
		Catalog: identity.GetCatalog().GetNormalized(), Schema: identity.GetSchema().GetNormalized(), Name: identity.GetName().GetNormalized()}
	for _, part := range identity.GetPath() {
		ref.Path = append(ref.Path, part.GetNormalized())
	}
	return ParseReference(ref)
}

// ParseReference reads ref as the identity of an object of the provider's
// own kinds, refusing a reference of another engine, a catalog or schema
// part, an overload, a path other than an index's collection, and a name
// MongoDB would refuse. An empty database is a local reference: a declared
// object names no database, and binds to the one a session selects.
func ParseReference(ref *protocol.Reference) (Subject, error) {
	if ref.GetEngine() != Engine {
		return Subject{}, fmt.Errorf("%w: the reference names another engine than %s", ErrReference, Engine)
	}
	if ref.GetCatalog() != "" || ref.GetSchema() != "" || len(ref.GetOverload()) != 0 {
		return Subject{}, fmt.Errorf("%w: MongoDB has no catalogs, schemas or overloads", ErrReference)
	}
	subject := Subject{Kind: ref.GetKind(), Database: ref.GetDatabase(), Name: ref.GetName()}
	if subject.Database != "" {
		if err := ValidateDatabaseName(subject.Database); err != nil {
			return Subject{}, err
		}
	}
	switch subject.Kind {
	case KindCollection, KindView:
		if len(ref.GetPath()) != 0 {
			return Subject{}, fmt.Errorf("%w: a %s reference has no path", ErrReference, shortKind(subject.Kind))
		}
		if err := ValidateCollectionName(subject.Name); err != nil {
			return Subject{}, err
		}
	case KindIndex:
		if len(ref.GetPath()) != 1 {
			return Subject{}, fmt.Errorf("%w: an index reference names its collection as its only path component", ErrReference)
		}
		subject.Collection = ref.GetPath()[0]
		if err := ValidateCollectionName(subject.Collection); err != nil {
			return Subject{}, err
		}
		if err := ValidateIndexName(subject.Name); err != nil {
			return Subject{}, err
		}
	default:
		return Subject{}, fmt.Errorf("%w: kind %q is not a MongoDB object kind", ErrReference, subject.Kind)
	}
	collection := subject.Name
	if subject.Kind == KindIndex {
		collection = subject.Collection
	}
	if len(subject.Database)+1+len(collection) > MaxNamespaceBytes {
		return Subject{}, fmt.Errorf("%w: the database and collection names together are longer than %d bytes", ErrReference, MaxNamespaceBytes)
	}
	return subject, nil
}

func shortKind(kind string) string {
	return kind[strings.LastIndexByte(kind, '/')+1:]
}

// MaxDatabaseNameBytes is the longest database name MongoDB accepts.
const MaxDatabaseNameBytes = 63

// MaxNamespaceBytes is the longest database name, dot and collection name
// MongoDB accepts together.
const MaxNamespaceBytes = 255

// ValidateDatabaseName refuses a database name MongoDB refuses on every
// platform: empty, longer than 63 bytes, or containing / \ . space " $ or
// NUL.
func ValidateDatabaseName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: the database name is empty", ErrReference)
	}
	if len(name) > MaxDatabaseNameBytes {
		return fmt.Errorf("%w: the database name is longer than %d bytes", ErrReference, MaxDatabaseNameBytes)
	}
	if strings.ContainsAny(name, "/\\. \"$\x00") {
		return fmt.Errorf("%w: database name %q contains a character MongoDB refuses", ErrReference, name)
	}
	return nil
}

// ValidateCollectionName refuses a collection or view name MongoDB refuses:
// empty, containing $ or NUL, or starting with a dot.
func ValidateCollectionName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: the collection name is empty", ErrReference)
	}
	if strings.ContainsAny(name, "$\x00") || strings.HasPrefix(name, ".") {
		return fmt.Errorf("%w: collection name %q contains a character MongoDB refuses", ErrReference, name)
	}
	return nil
}

// ValidateIndexName refuses an index name MongoDB refuses: empty, "*" (which
// dropIndexes reads as every index), or containing NUL.
func ValidateIndexName(name string) error {
	if name == "" || name == "*" || strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: index name %q is not one MongoDB accepts", ErrReference, name)
	}
	return nil
}

// ProtectedCollection reports whether a collection name belongs to MongoDB
// itself: system collections such as system.views, time-series buckets
// (system.buckets.*), and the state collections Queryable Encryption keeps
// (enxcol_.*). The provider never manages one.
func ProtectedCollection(name string) bool {
	return strings.HasPrefix(name, "system.") || strings.HasPrefix(name, "enxcol_.")
}

// ProtectedDatabase reports whether a database belongs to MongoDB itself:
// admin, local and config. A session never targets one.
func ProtectedDatabase(name string) bool {
	switch name {
	case "admin", "local", "config":
		return true
	default:
		return false
	}
}
