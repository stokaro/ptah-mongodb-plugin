package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"sync"

	"google.golang.org/protobuf/proto"
	"ptah.run/provider-sdk/modeljson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// ProjectionFormat returns the canonical format of a kind's comparison
// projection. The version names the projection rules: a change to what the
// projection normalizes is a new version.
func ProjectionFormat(kind string) string {
	return kind + "/projection-v1"
}

// ObjectKinds are the object kinds, in the order the description lists them.
var ObjectKinds = []string{KindCollection, KindView, KindIndex}

// ValueModels returns the value models of the engine: a desired and an
// observed model of each object kind, the change model of each, and the
// operation model of each. A desired model reads HCL.
func ValueModels() []*protocol.ValueModel {
	models := make([]*protocol.ValueModel, 0, len(builtModels()))
	for _, model := range builtModels() {
		models = append(models, proto.CloneOf(model))
	}
	return models
}

var builtModels = sync.OnceValue(func() []*protocol.ValueModel {
	var models []*protocol.ValueModel
	for _, kind := range ObjectKinds {
		models = append(models,
			valueModel(kind, protocol.ValueInput_DESIRED),
			valueModel(kind, protocol.ValueInput_OBSERVED))
	}
	for _, kind := range ObjectKinds {
		models = append(models, valueModel(ChangeKind(kind), protocol.ValueInput_CHANGE))
	}
	for _, kind := range ObjectKinds {
		models = append(models, valueModel(kind, protocol.ValueInput_OPERATION))
	}
	return models
})

// OperationFormat returns the canonical format of a kind's operations: the
// canonical Extended JSON of the payload.
func OperationFormat(kind string) string {
	return kind + "/operation-v1"
}

var operationDefinitions = map[string]map[string]string{
	KindCollection: {
		"op": "createCollection, dropCollection, modifyCollection or renameCollection",
		"to": "renameCollection: the collection's new name, in the same database",
		"body": "createCollection: the options document; modifyCollection: the collMod fields it sets, among validator, validationLevel, " +
			"validationAction, prepareConstraintValidationLevel, changeStreamPreAndPostImages, cappedSize, cappedMax and expireAfterSeconds",
	},
	KindIndex: {
		"op":      "createIndex, dropIndex or modifyIndex",
		"body":    "createIndex: the specification with its name; modifyIndex: the collMod index fields it sets, among expireAfterSeconds, hidden, prepareUnique and unique",
		"rebuild": "true on the dropIndex that starts a replacement, whose next step creates the index again under its name",
	},
	KindView: {
		"op":   "createView, modifyView or dropView",
		"body": "viewOn, the pipeline and, on creation, the collation",
	},
}

// Model returns the value model of kind and representation, or nil.
func Model(kind string, representation protocol.ValueInput_Representation) *protocol.ValueModel {
	for _, model := range builtModels() {
		if model.GetKind() == kind && model.GetRepresentation() == representation {
			return proto.CloneOf(model)
		}
	}
	return nil
}

// absentDefinition describes the payload of a desired value that declares
// its object absent.
const absentDefinition = "desired values only: true, alone in the payload, when the declaration states that the object must not exist"

var displayNames = map[string]string{KindCollection: "MongoDB collection", KindView: "MongoDB view", KindIndex: "MongoDB index"}

var definitions = map[string]map[string]any{
	KindCollection: {
		"reference": "engine mongodb, database, and the collection name; no path",
		"payload": map[string]string{
			"options": "the options document as createCollection takes it and listCollections reports it: validator, validationLevel, " +
				"validationAction, collation, changeStreamPreAndPostImages, capped, size, max, clusteredIndex, timeseries, expireAfterSeconds, " +
				"storageEngine and indexOptionDefaults",
			"indexes":     "desired values only: \"all\" when the declaration owns every index of the collection, absent when it owns the indexes it declares",
			"renamedFrom": "desired values only: the collection of the same database the declaration renames to this one",
			"observed":    "observed values only: the listCollections type, the collection UUID as observed identity, and the readOnly flag",
			"absent":      absentDefinition,
		},
	},
	KindView: {
		"reference": "engine mongodb, database, and the view name; no path",
		"payload":   map[string]string{"options": "viewOn, the pipeline, and an optional collation, as createView takes them", "absent": absentDefinition},
	},
	KindIndex: {
		"reference": "engine mongodb, database, the collection as the only path component, and the index name",
		"payload": map[string]string{
			"spec": "the index specification as createIndexes takes it and listIndexes reports it; a declaration leaves out v, " +
				"and its name, when present, equals the reference's",
			"absent": absentDefinition,
		},
	},
}

func valueModel(kind string, representation protocol.ValueInput_Representation) *protocol.ValueModel {
	definition := map[string]any{
		"kind":           kind,
		"representation": representation.String(),
		"schemaVersion":  SchemaVersion,
		"encoding":       "one BSON document; documents a person reads or writes are canonical Extended JSON v2",
	}
	format := ProjectionFormat(kind)
	switch representation {
	case protocol.ValueInput_OPERATION:
		payload := map[string]string{
			"collection": "the collection or view the operation acts on, in the session's database",
			"index":      "the index name, for an index operation",
			"was":        "the observed value of each field a modification sets, when it was set",
			"gap":        "true on the collMod that lowers the constraint level to strict as a stage before it is restored",
			"expect": "the precondition Execute checks first: uuid, the collection's UUID, sent as collectionUUID; fresh, a collection " +
				"the plan creates; view, the definition a view must have; key, the key pattern an index must have; server, the release " +
				"line the server and its feature compatibility version must reach",
		}
		maps.Copy(payload, operationDefinitions[kind])
		definition["payload"] = payload
		format = OperationFormat(kind)
	case protocol.ValueInput_CHANGE:
		definition["payload"] = map[string]string{
			"action": "create, drop or modify; replace for an index; rename for a collection",
			"before": "the observed value's payload document; absent on create",
			"after":  "the desired value's payload document; absent on drop",
			"fields": "the projection fields that differ; absent on create and drop",
			"from":   "rename only: the name of the collection before describes",
			"to":     "rename only: the name after declares",
		}
	default:
		maps.Copy(definition, definitions[kind])
		definition["projection"] = format
	}
	raw, err := json.Marshal(definition)
	if err != nil {
		panic(fmt.Sprintf("model: definition of %s: %v", kind, err))
	}
	canonical, err := modeljson.Canonical(raw)
	if err != nil {
		panic(fmt.Sprintf("model: definition of %s: %v", kind, err))
	}
	sum := sha256.Sum256(canonical)
	model := &protocol.ValueModel{
		Kind: kind, Representation: representation, SchemaVersion: SchemaVersion, Encoding: codec.PayloadEncoding,
		DefinitionJson: canonical, DefinitionSha256: hex.EncodeToString(sum[:]), CanonicalFormat: format,
	}
	if representation == protocol.ValueInput_DESIRED || representation == protocol.ValueInput_OBSERVED {
		model.DisplayName = displayNames[kind]
	}
	if representation == protocol.ValueInput_DESIRED {
		model.SourceFormats = []protocol.SourceDocument_Format{protocol.SourceDocument_HCL}
	}
	return model
}
