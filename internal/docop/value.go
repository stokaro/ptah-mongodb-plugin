package docop

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"

	"google.golang.org/protobuf/proto"
	"ptah.run/provider-sdk/modeljson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

const (
	// Kind is the model kind of a document operation. Its only
	// representation is OPERATION: a document operation is something a
	// migration runs, never an object a schema declares or a server holds.
	Kind = "ptah.run/mongodb/document-operation"
	// SchemaVersion is the version of the payload's layout.
	SchemaVersion = 1
	// Format is the canonical format of the model: the canonical Extended
	// JSON of the payload.
	Format = Kind + "/v1"
)

// definition is the model's definition. Its digest binds the payload's
// grammar; it is not a fingerprint of a value.
var definition = map[string]any{
	"kind":           Kind,
	"representation": protocol.ValueInput_OPERATION.String(),
	"schemaVersion":  SchemaVersion,
	"encoding":       "one BSON document; a migration file writes it as canonical Extended JSON v2",
	"owner":          "engine mongodb, kind " + model.KindCollection + ", no database, and the collection name: the collection in the session's database",
	"payload": map[string]string{
		"op":         "insert, update, delete, assert or backfill",
		"collection": "the collection the operation works on; never a system, encryption or provider storage collection",
		"preconditions": "collectionUUID, a UUID the collection must have; minServerVersion and minFeatureCompatibilityVersion, " +
			"the oldest server release and feature compatibility version the operation runs on",
		"insert": "documents, from 1 to 10000 documents inserted in order; bypassDocumentValidation",
		"update": "filter; update, a document of update operators or a pipeline of $addFields, $set, $project, $unset, $replaceRoot and $replaceWith; " +
			"multi, with expectedAtMost, the most documents the filter may match; maxTime, the time limit of each command; bypassDocumentValidation",
		"delete":   "filter; multi, with expectedAtMost; maxTime",
		"assert":   "filter; count, the number of documents it matches, or expect, exists or absent",
		"backfill": "filter; update; batchSize, from 1 to 10000; timeBudget; converges; bypassDocumentValidation",
		"refused":  "JavaScript values, $where, $function, $accumulator, $out and $merge anywhere",
	},
}

var builtModel = sync.OnceValue(func() *protocol.ValueModel {
	raw, err := json.Marshal(definition)
	if err != nil {
		panic(fmt.Sprintf("docop: definition: %v", err)) // The definition is a constant: an error is a defect of this program.
	}
	canonical, err := modeljson.Canonical(raw)
	if err != nil {
		panic(fmt.Sprintf("docop: definition: %v", err)) // As above.
	}
	sum := sha256.Sum256(canonical)
	return &protocol.ValueModel{
		Kind: Kind, Representation: protocol.ValueInput_OPERATION, SchemaVersion: SchemaVersion, Encoding: codec.PayloadEncoding,
		DefinitionJson: canonical, DefinitionSha256: hex.EncodeToString(sum[:]), CanonicalFormat: Format,
	}
})

// ValueModel returns the model of a document operation.
func ValueModel() *protocol.ValueModel {
	return proto.CloneOf(builtModel())
}

// Owner returns the owner of an operation on collection: the collection in
// the session's database, which the reference leaves unnamed so that one
// migration file runs against any database.
func Owner(collection string) *protocol.Reference {
	return &protocol.Reference{Engine: model.Engine, Kind: model.KindCollection, Name: collection}
}

// Envelope returns the native unit of an operation, as providerID writes it.
func Envelope(providerID string, operation Operation) (*protocol.Envelope, error) {
	payload, err := operation.Encode()
	if err != nil {
		return nil, err
	}
	return &protocol.Envelope{
		ProviderId: providerID, Kind: Kind, SchemaVersion: SchemaVersion, Encoding: codec.PayloadEncoding,
		Owner: Owner(operation.Collection), Payload: payload, DefinitionSha256: builtModel().GetDefinitionSha256(),
	}, nil
}

// FromEnvelope reads the operation of a native unit of providerID. It
// refuses an envelope of another provider, kind, layout or model, an owner
// that is not the operation's collection, a database context, and a payload
// that is not an operation's canonical form.
func FromEnvelope(providerID string, envelope *protocol.Envelope) (Operation, error) {
	if envelope.GetProviderId() != providerID || envelope.GetKind() != Kind || envelope.GetSchemaVersion() != SchemaVersion ||
		envelope.GetEncoding() != codec.PayloadEncoding || envelope.GetDefinitionSha256() != builtModel().GetDefinitionSha256() {
		return Operation{}, fmt.Errorf("%w: the unit is not a document operation of this provider's model", ErrOperation)
	}
	if len(envelope.GetRequiredFeatures()) != 0 || envelope.GetContext() != nil {
		return Operation{}, fmt.Errorf("%w: a document operation requires no feature and binds no database context", ErrOperation)
	}
	operation, err := Decode(envelope.GetPayload())
	if err != nil {
		return Operation{}, err
	}
	if !proto.Equal(envelope.GetOwner(), Owner(operation.Collection)) {
		return Operation{}, fmt.Errorf("%w: the unit's owner is not the collection the operation names", ErrOperation)
	}
	return operation, nil
}

// Normalize returns the normalized form of a document operation: its
// payload as the projection, and its effect.
func Normalize(providerID string, input *protocol.ValueInput) (*protocol.NormalizedValue, error) {
	if input.GetRepresentation() != protocol.ValueInput_OPERATION {
		return nil, fmt.Errorf("%w: a document operation has the operation representation only", ErrOperation)
	}
	envelope := input.GetValue()
	operation, err := FromEnvelope(providerID, envelope)
	if err != nil {
		return nil, err
	}
	projection, err := codec.FormatCanonical(envelope.GetPayload())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOperation, err)
	}
	return &protocol.NormalizedValue{
		Id: input.GetId(), Value: proto.CloneOf(envelope), NormalizedOwner: proto.CloneOf(envelope.GetOwner()),
		CanonicalFormat: Format, CanonicalProjection: projection, OperationSemantics: operation.Semantics(),
	}, nil
}

// Semantics is the effect of the operation, which a host reads to classify
// a migration.
func (o Operation) Semantics() *protocol.OperationSemantics {
	impact, reason := protocol.ChangeSemantics_BEHAVIORAL, "the operation changes the documents its filter matches"
	switch o.Op {
	case Insert:
		impact, reason = protocol.ChangeSemantics_ADDITIVE, "the operation inserts documents"
	case Delete:
		impact, reason = protocol.ChangeSemantics_DESTRUCTIVE, "the operation deletes the documents its filter matches"
	case Assert:
		impact, reason = protocol.ChangeSemantics_ADDITIVE, "the operation counts documents and changes nothing"
	}
	return &protocol.OperationSemantics{
		Impact: impact, Reason: reason,
		Access: protocol.ChangeSemantics_UNCHANGED, AccessReason: "a document operation grants and revokes nothing",
	}
}
