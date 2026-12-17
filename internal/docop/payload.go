package docop

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// Document returns the operation as the document a migration file writes
// and a unit's payload carries: the fields in a fixed order, a flag only
// when it is true, a count or a bound as a 64-bit integer, and a time budget
// or a time limit in the form time.Duration prints. Two spellings of one operation give one document.
func (o Operation) Document() bson.D {
	doc := bson.D{{Key: "op", Value: string(o.Op)}, {Key: "collection", Value: o.Collection}}
	if o.CollectionUUID != nil {
		doc = append(doc, bson.E{Key: "collectionUUID", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: o.CollectionUUID}})
	}
	if o.MinServerVersion != "" {
		doc = append(doc, bson.E{Key: "minServerVersion", Value: o.MinServerVersion})
	}
	if o.MinFeatureCompatibilityVersion != "" {
		doc = append(doc, bson.E{Key: "minFeatureCompatibilityVersion", Value: o.MinFeatureCompatibilityVersion})
	}
	for _, key := range fields[o.Op] {
		if value, ok := o.field(key); ok {
			doc = append(doc, bson.E{Key: key, Value: value})
		}
	}
	return doc
}

// field returns the value of one operation-specific field, and whether the
// document writes it.
func (o Operation) field(key string) (any, bool) {
	switch key {
	case "documents":
		documents := make(bson.A, 0, len(o.Documents))
		for _, doc := range o.Documents {
			documents = append(documents, doc)
		}
		return documents, true
	case "filter":
		return o.Filter, true
	case "update":
		return o.Update, true
	case "multi":
		return true, o.Multi
	case "expectedAtMost":
		if o.ExpectedAtMost == nil {
			return nil, false
		}
		return *o.ExpectedAtMost, true
	case "maxTime":
		return o.MaxTime.String(), o.MaxTime != 0
	case "count":
		if o.Count == nil {
			return nil, false
		}
		return *o.Count, true
	case "expect":
		return o.Expect, o.Expect != ""
	case "batchSize":
		return o.BatchSize, true
	case "timeBudget":
		return o.TimeBudget.String(), o.TimeBudget != 0
	case "converges":
		return true, o.Converges
	case "bypassDocumentValidation":
		return true, o.BypassDocumentValidation
	default:
		return nil, false
	}
}

// Encode returns the operation's canonical payload: its Document as BSON.
func (o Operation) Encode() ([]byte, error) {
	return codec.EncodePayload(o.Document())
}

// Decode reads an operation from its payload and refuses one that is not in
// its canonical form, so one operation has one payload and one digest.
func Decode(payload []byte) (Operation, error) {
	doc, err := codec.DecodePayload(payload)
	if err != nil {
		return Operation{}, fmt.Errorf("%w: %w", ErrOperation, err)
	}
	operation, err := Parse(doc)
	if err != nil {
		return Operation{}, err
	}
	canonical, err := operation.Encode()
	if err != nil {
		return Operation{}, fmt.Errorf("%w: %w", ErrOperation, err)
	}
	if !bytes.Equal(canonical, payload) {
		return Operation{}, fmt.Errorf("%w: the payload is not the operation's canonical form", ErrOperation)
	}
	return operation, nil
}

// Digest is the SHA-256 of a payload in lower-case hexadecimal: what an
// execution record names the operation by.
func Digest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
