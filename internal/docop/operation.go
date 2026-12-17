// Package docop defines the document operations an author writes in a
// migration file of the provider's format: insert, update, delete, assert
// and backfill. It reads one operation from its BSON document, refuses what
// the provider does not run, and writes the canonical payload a native unit
// carries. It runs nothing; package connect runs an operation against a
// server.
//
// The vocabulary is typed and closed. No operation runs a command the author
// names, and no filter, update or pipeline may run server-side JavaScript
// ($where, $function, $accumulator, or a JavaScript value) or write its
// result elsewhere ($out, $merge). Each operation names the collection it
// works on, in the session's database; a collection MongoDB owns, or one
// the provider keeps its own state in, is refused.
package docop

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// Op names what an operation does.
type Op string

// The operations.
const (
	// Insert inserts documents, in order.
	Insert Op = "insert"
	// Update updates the documents a filter matches, or the first of them.
	Update Op = "update"
	// Delete deletes the documents a filter matches, or the first of them.
	Delete Op = "delete"
	// Assert reads how many documents a filter matches and compares the
	// count with what the author expects. It writes nothing.
	Assert Op = "assert"
	// Backfill updates the documents a filter matches in bounded batches, in
	// _id order, and saves its progress after each batch.
	Backfill Op = "backfill"
)

// named returns the op with its article, as a sentence names it.
func (o Op) named() string {
	if o == Insert || o == Update || o == Assert {
		return "an " + string(o)
	}
	return "a " + string(o)
}

// Expectations an assertion may state instead of a count.
const (
	// ExpectExists requires the filter to match at least one document.
	ExpectExists = "exists"
	// ExpectAbsent requires the filter to match no document.
	ExpectAbsent = "absent"
)

// Bounds of what an operation may ask for.
const (
	// MaxInsertDocuments is the most documents one insert holds.
	MaxInsertDocuments = 10000
	// MaxBatchSize is the largest batch a backfill selects.
	MaxBatchSize = 10000
	// MinTimeBudget and MaxTimeBudget bound a backfill's time budget.
	MinTimeBudget = time.Second
	MaxTimeBudget = 24 * time.Hour
	// MinMaxTime and MaxMaxTime bound the time limit of an update's or a
	// delete's commands.
	MinMaxTime = time.Millisecond
	MaxMaxTime = 24 * time.Hour
)

// ErrOperation reports an operation the provider does not run. Its text, and
// the text of every error wrapping it, names fields and rules and quotes
// nothing an author wrote.
var ErrOperation = errors.New("invalid document operation")

// Operation is one document operation. Which fields are set depends on Op.
type Operation struct {
	Op Op
	// Collection is the collection the operation works on, in the session's
	// database.
	Collection string
	// CollectionUUID, when set, is the UUID the collection must have when
	// the operation runs: 16 bytes of a binary value of subtype 4.
	CollectionUUID []byte
	// MinServerVersion and MinFeatureCompatibilityVersion, when set, are
	// the oldest server release and featureCompatibilityVersion the
	// operation runs on, as "major.minor" or "major.minor.patch".
	MinServerVersion               string
	MinFeatureCompatibilityVersion string
	// Documents are the documents an insert inserts.
	Documents []bson.Raw
	// Filter selects the documents of an update, a delete, an assertion
	// or a backfill.
	Filter bson.Raw
	// Update is an update operator document or an update pipeline (an
	// array of stages).
	Update bson.RawValue
	// Multi makes an update or a delete apply to every matching document
	// rather than the first.
	Multi bool
	// ExpectedAtMost is the most documents an update or a delete of many
	// documents may match. Execute counts the documents the filter matches
	// before the write, and writes nothing when they are more. The count
	// does not stop a concurrent writer from adding matching documents
	// before the write runs, so the outcome reports a write that matched
	// more. A write with Multi states it; a write of one document does not.
	ExpectedAtMost *int64
	// MaxTime, when set, is how long the server may run each command of an
	// update or a delete: the count before a write of many documents, and
	// the write. A write it stops may have changed some documents.
	MaxTime time.Duration
	// Count is the number of documents an assertion expects the filter to
	// match; Expect is ExpectExists or ExpectAbsent instead.
	Count  *int64
	Expect string
	// BatchSize is the most documents one batch of a backfill updates.
	BatchSize int32
	// TimeBudget, when set, is how long a backfill runs before it stops
	// between batches.
	TimeBudget time.Duration
	// Converges says the update makes a document stop matching the filter,
	// so a backfill may resume after an interruption and verifies at its
	// end that the filter matches nothing.
	Converges bool
	// BypassDocumentValidation runs an insert, an update or a backfill
	// without the collection's validator.
	BypassDocumentValidation bool
}

// Writes reports whether the operation changes documents.
func (o Operation) Writes() bool {
	return o.Op != Assert
}

// fields lists the fields each operation takes beyond the common ones, in
// the order the canonical payload writes them.
var fields = map[Op][]string{
	Insert:   {"documents", "bypassDocumentValidation"},
	Update:   {"filter", "update", "multi", "expectedAtMost", "maxTime", "bypassDocumentValidation"},
	Delete:   {"filter", "multi", "expectedAtMost", "maxTime"},
	Assert:   {"filter", "count", "expect"},
	Backfill: {"filter", "update", "batchSize", "timeBudget", "converges", "bypassDocumentValidation"},
}

// commonFields are the fields every operation takes, in canonical order.
var commonFields = []string{"op", "collection", "collectionUUID", "minServerVersion", "minFeatureCompatibilityVersion"}

// IsOp reports whether name is the name of an operation of the vocabulary.
func IsOp(name string) bool {
	_, ok := fields[Op(name)]
	return ok
}

// Parse reads one operation from its document. Keys may come in any order;
// every key must be one the operation takes, and every required key must be
// present. The documents, filter and update keep their bytes.
func Parse(doc bson.Raw) (Operation, error) {
	if err := codec.Check(doc, codec.Payload); err != nil {
		return Operation{}, fmt.Errorf("%w: %w", ErrOperation, err)
	}
	name, ok := doc.Lookup("op").StringValueOK()
	if !ok {
		return Operation{}, fmt.Errorf("%w: the op field is missing or not a string", ErrOperation)
	}
	op := Op(name)
	allowed, known := fields[op]
	if !known {
		return Operation{}, fmt.Errorf("%w: the op is not insert, update, delete, assert or backfill", ErrOperation)
	}
	elements, err := doc.Elements()
	if err != nil {
		return Operation{}, fmt.Errorf("%w: %w", ErrOperation, err)
	}
	values := make(map[string]bson.RawValue, len(elements))
	for _, element := range elements {
		key := element.Key()
		if !slices.Contains(commonFields, key) && !slices.Contains(allowed, key) {
			return Operation{}, fmt.Errorf("%w: %s holds a field it does not take", ErrOperation, op.named())
		}
		values[key] = element.Value()
	}
	operation := Operation{Op: op}
	if err := operation.readCommon(values); err != nil {
		return Operation{}, err
	}
	if err := operation.readFields(values); err != nil {
		return Operation{}, err
	}
	return operation, nil
}

func (o *Operation) readCommon(values map[string]bson.RawValue) error {
	collection, ok := values["collection"].StringValueOK()
	if !ok {
		return fmt.Errorf("%w: %s names its collection as a string", ErrOperation, o.Op.named())
	}
	if model.ValidateCollectionName(collection) != nil {
		return fmt.Errorf("%w: the collection name is not one MongoDB accepts", ErrOperation)
	}
	if model.ProtectedCollection(collection) || model.StorageCollection(collection) != model.NoStorage {
		return fmt.Errorf("%w: the collection belongs to MongoDB or holds the provider's own state, and no operation names it", ErrOperation)
	}
	o.Collection = collection
	if value, set := values["collectionUUID"]; set {
		subtype, data, ok := value.BinaryOK()
		if !ok || subtype != bson.TypeBinaryUUID || len(data) != 16 {
			return fmt.Errorf("%w: collectionUUID is a binary value of subtype 4 and 16 bytes", ErrOperation)
		}
		o.CollectionUUID = bytes.Clone(data)
	}
	var err error
	if o.MinServerVersion, err = readVersion(values, "minServerVersion"); err != nil {
		return err
	}
	o.MinFeatureCompatibilityVersion, err = readVersion(values, "minFeatureCompatibilityVersion")
	return err
}

func readVersion(values map[string]bson.RawValue, key string) (string, error) {
	value, set := values[key]
	if !set {
		return "", nil
	}
	text, ok := value.StringValueOK()
	if !ok {
		return "", fmt.Errorf("%w: %s is a string such as \"8.0\"", ErrOperation, key)
	}
	if _, err := ParseVersion(text); err != nil {
		return "", fmt.Errorf("%w: %s is major.minor or major.minor.patch", ErrOperation, key)
	}
	return text, nil
}

// ParseVersion reads "major.minor" or "major.minor.patch" of decimal
// numbers. A server version may carry a suffix after the patch, such as
// "8.0.4-rc1", which is ignored.
func ParseVersion(text string) ([3]int, error) {
	var version [3]int
	if i := strings.IndexAny(text, "-+"); i >= 0 {
		text = text[:i]
	}
	parts := strings.Split(text, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return version, errors.New("not a version")
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return version, errors.New("not a version")
		}
		version[i] = n
	}
	return version, nil
}

// AtLeast reports whether version is at least minimum. Both are as
// ParseVersion reads them.
func AtLeast(version, minimum string) (bool, error) {
	have, err := ParseVersion(version)
	if err != nil {
		return false, err
	}
	want, err := ParseVersion(minimum)
	if err != nil {
		return false, err
	}
	for i := range have {
		if have[i] != want[i] {
			return have[i] > want[i], nil
		}
	}
	return true, nil
}

func (o *Operation) readFields(values map[string]bson.RawValue) error {
	var err error
	switch o.Op {
	case Insert:
		err = o.readDocuments(values)
	case Update, Delete:
		err = o.readWrite(values)
	case Assert:
		err = o.readAssert(values)
	case Backfill:
		err = o.readBackfill(values)
	}
	if err != nil {
		return err
	}
	if o.BypassDocumentValidation, err = readFlag(values, "bypassDocumentValidation"); err != nil {
		return err
	}
	return nil
}

func readFlag(values map[string]bson.RawValue, key string) (bool, error) {
	value, set := values[key]
	if !set {
		return false, nil
	}
	flag, ok := value.BooleanOK()
	if !ok {
		return false, fmt.Errorf("%w: %s is true or false", ErrOperation, key)
	}
	return flag, nil
}

func (o *Operation) readDocuments(values map[string]bson.RawValue) error {
	array, ok := values["documents"].ArrayOK()
	if !ok {
		return fmt.Errorf("%w: an insert holds its documents as an array", ErrOperation)
	}
	items, err := array.Values()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrOperation, err)
	}
	if len(items) == 0 || len(items) > MaxInsertDocuments {
		return fmt.Errorf("%w: an insert holds from 1 to %d documents", ErrOperation, MaxInsertDocuments)
	}
	for _, item := range items {
		doc, ok := item.DocumentOK()
		if !ok {
			return fmt.Errorf("%w: every element of documents is a document", ErrOperation)
		}
		if err := refuseJavaScript(item); err != nil {
			return err
		}
		o.Documents = append(o.Documents, doc)
	}
	return nil
}

func (o *Operation) readFilter(values map[string]bson.RawValue) error {
	filter, ok := values["filter"].DocumentOK()
	if !ok {
		return fmt.Errorf("%w: %s holds its filter as a document", ErrOperation, o.Op.named())
	}
	if err := refuseJavaScript(values["filter"]); err != nil {
		return err
	}
	o.Filter = filter
	return nil
}

func (o *Operation) readWrite(values map[string]bson.RawValue) error {
	if err := o.readFilter(values); err != nil {
		return err
	}
	if o.Op == Update {
		if err := o.readUpdate(values); err != nil {
			return err
		}
	}
	var err error
	if o.Multi, err = readFlag(values, "multi"); err != nil {
		return err
	}
	if err := o.readBound(values); err != nil {
		return err
	}
	if value, set := values["maxTime"]; set {
		text, ok := value.StringValueOK()
		limit, err := time.ParseDuration(text)
		if !ok || err != nil || limit%time.Millisecond != 0 || limit < MinMaxTime || limit > MaxMaxTime {
			return fmt.Errorf("%w: maxTime is a duration such as \"30s\", in whole milliseconds, from %s to %s", ErrOperation, MinMaxTime, MaxMaxTime)
		}
		o.MaxTime = limit
	}
	return nil
}

// readBound reads expectedAtMost, which a write of many documents states
// and a write of one document does not.
func (o *Operation) readBound(values map[string]bson.RawValue) error {
	value, set := values["expectedAtMost"]
	switch {
	case o.Multi && !set:
		return fmt.Errorf("%w: %s of many documents (multi) states expectedAtMost, the most documents its filter may match", ErrOperation, o.Op.named())
	case !o.Multi && set:
		return fmt.Errorf("%w: expectedAtMost bounds a write of many documents (multi); a write of one document needs none", ErrOperation)
	case !set:
		return nil
	}
	n, ok := wholeNumber(value)
	if !ok || n < 1 {
		return fmt.Errorf("%w: expectedAtMost is a whole number of documents from 1, written as $numberInt or $numberLong", ErrOperation)
	}
	o.ExpectedAtMost = &n
	return nil
}

func (o *Operation) readAssert(values map[string]bson.RawValue) error {
	if err := o.readFilter(values); err != nil {
		return err
	}
	count, counted := values["count"]
	expect, expected := values["expect"]
	if counted == expected {
		return fmt.Errorf("%w: an assert states exactly one of count and expect", ErrOperation)
	}
	if counted {
		n, ok := wholeNumber(count)
		if !ok || n < 0 {
			return fmt.Errorf("%w: count is a whole number of documents, written as $numberInt or $numberLong", ErrOperation)
		}
		o.Count = &n
		return nil
	}
	text, ok := expect.StringValueOK()
	if !ok || text != ExpectExists && text != ExpectAbsent {
		return fmt.Errorf("%w: expect is %q or %q", ErrOperation, ExpectExists, ExpectAbsent)
	}
	o.Expect = text
	return nil
}

func wholeNumber(value bson.RawValue) (int64, bool) {
	if n, ok := value.Int32OK(); ok {
		return int64(n), true
	}
	return value.Int64OK()
}

func (o *Operation) readBackfill(values map[string]bson.RawValue) error {
	if err := o.readFilter(values); err != nil {
		return err
	}
	if err := o.readUpdate(values); err != nil {
		return err
	}
	size, ok := wholeNumber(values["batchSize"])
	if !ok || size < 1 || size > MaxBatchSize {
		return fmt.Errorf("%w: batchSize is a whole number from 1 to %d", ErrOperation, MaxBatchSize)
	}
	o.BatchSize = int32(size)
	if value, set := values["timeBudget"]; set {
		text, ok := value.StringValueOK()
		budget, err := time.ParseDuration(text)
		if !ok || err != nil || budget%time.Millisecond != 0 || budget < MinTimeBudget || budget > MaxTimeBudget {
			return fmt.Errorf("%w: timeBudget is a duration such as \"10m\", in whole milliseconds, from %s to %s", ErrOperation, MinTimeBudget, MaxTimeBudget)
		}
		o.TimeBudget = budget
	}
	var err error
	if o.Converges, err = readFlag(values, "converges"); err != nil {
		return err
	}
	if o.Converges && len(o.Filter) <= 5 {
		return fmt.Errorf("%w: a converging backfill needs a filter that documents stop matching; an empty filter matches every document", ErrOperation)
	}
	return nil
}
