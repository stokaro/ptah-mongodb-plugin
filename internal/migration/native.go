package migration

import (
	"bytes"
	"errors"
	"math"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// nativeKeys are the fields of a native unit, in the order Encode writes
// them. The provider and the encoding are the format's own and are not
// written.
var nativeKeys = []string{"op", "kind", "schemaVersion", "owner", "requiredFeatures", "definitionSha256", "payload"}

// ownerKeys are the fields of a native unit's owner, in the order Encode
// writes them, each written only when it is set.
var ownerKeys = []string{"engine", "database", "catalog", "schema", "path", "kind", "name", "overload", "displayName"}

// nativeDocument returns the document a native unit is written as. Its
// payload must be one BSON document; the caller checks that the whole unit
// reads back unchanged. A unit that binds a database context is refused:
// the engine negotiates no value context, so no plan carries one.
func nativeDocument(native *protocol.Envelope) (bson.D, error) {
	if native.GetContext() != nil {
		return nil, errors.New("the unit binds a database context, which the format does not write")
	}
	payload, err := codec.DecodePayload(native.GetPayload())
	if err != nil {
		return nil, errors.New("the unit's payload is not one BSON document the format holds")
	}
	doc := bson.D{{Key: "op", Value: NativeOp}, {Key: "kind", Value: native.GetKind()}, {Key: "schemaVersion", Value: int64(native.GetSchemaVersion())}}
	if owner := native.GetOwner(); owner != nil {
		doc = append(doc, bson.E{Key: "owner", Value: referenceDocument(owner)})
	}
	if features := native.GetRequiredFeatures(); len(features) != 0 {
		doc = append(doc, bson.E{Key: "requiredFeatures", Value: features})
	}
	if digest := native.GetDefinitionSha256(); digest != "" {
		doc = append(doc, bson.E{Key: "definitionSha256", Value: digest})
	}
	return append(doc, bson.E{Key: "payload", Value: payload}), nil
}

func referenceDocument(owner *protocol.Reference) bson.D {
	doc := bson.D{}
	add := func(key string, value any, set bool) {
		if set {
			doc = append(doc, bson.E{Key: key, Value: value})
		}
	}
	add("engine", owner.GetEngine(), owner.GetEngine() != "")
	add("database", owner.GetDatabase(), owner.GetDatabase() != "")
	add("catalog", owner.GetCatalog(), owner.GetCatalog() != "")
	add("schema", owner.GetSchema(), owner.GetSchema() != "")
	add("path", owner.GetPath(), len(owner.GetPath()) != 0)
	add("kind", owner.GetKind(), owner.GetKind() != "")
	add("name", owner.GetName(), owner.GetName() != "")
	add("overload", owner.GetOverload(), len(owner.GetOverload()) != 0)
	add("displayName", owner.GetDisplayName(), owner.GetDisplayName() != "")
	return doc
}

// readNative reads a native unit written whole.
func readNative(providerID string, doc bson.Raw) (*protocol.Envelope, error) {
	fields, err := fieldsOf(doc, nativeKeys, "a native unit")
	if err != nil {
		return nil, err
	}
	kind, ok := fields["kind"].StringValueOK()
	if !ok || kind == "" {
		return nil, errors.New("a native unit names its kind")
	}
	if kind == docop.Kind {
		return nil, errors.New("a document operation is written as its own op, not as a native unit")
	}
	version, ok := wholeNumber(fields["schemaVersion"])
	if !ok || version < 1 || version > math.MaxUint32 {
		return nil, errors.New("a native unit names its schemaVersion, a whole number from 1")
	}
	payload, ok := fields["payload"].DocumentOK()
	if !ok {
		return nil, errors.New("a native unit holds its payload as a document")
	}
	envelope := &protocol.Envelope{
		ProviderId: providerID, Kind: kind, SchemaVersion: uint32(version), Encoding: codec.PayloadEncoding, Payload: bytes.Clone(payload),
	}
	if value, set := fields["owner"]; set {
		if envelope.Owner, err = readReference(value); err != nil {
			return nil, err
		}
	}
	if value, set := fields["requiredFeatures"]; set {
		if envelope.RequiredFeatures, err = stringList(value, "requiredFeatures"); err != nil {
			return nil, err
		}
	}
	if value, set := fields["definitionSha256"]; set {
		if envelope.DefinitionSha256, ok = value.StringValueOK(); !ok {
			return nil, errors.New("a native unit's definitionSha256 is a string")
		}
	}
	// The unit is read as Execute reads it, so a file whose unit Execute
	// would refuse is refused whole rather than run up to that unit.
	if _, err := values.Operation(envelope); err != nil {
		return nil, err
	}
	return envelope, nil
}

func wholeNumber(value bson.RawValue) (int64, bool) {
	if n, ok := value.Int32OK(); ok {
		return int64(n), true
	}
	return value.Int64OK()
}

// fieldsOf returns the fields of doc by key, refusing a key outside keys.
func fieldsOf(doc bson.Raw, keys []string, what string) (map[string]bson.RawValue, error) {
	elements, err := doc.Elements()
	if err != nil {
		return nil, errors.New(what + " is not a document the format reads")
	}
	values := make(map[string]bson.RawValue, len(elements))
	for _, element := range elements {
		if !slices.Contains(keys, element.Key()) {
			return nil, errors.New(what + " holds a field the format does not define")
		}
		values[element.Key()] = element.Value()
	}
	return values, nil
}

func readReference(value bson.RawValue) (*protocol.Reference, error) {
	doc, ok := value.DocumentOK()
	if !ok {
		return nil, errors.New("a native unit's owner is a document")
	}
	values, err := fieldsOf(doc, ownerKeys, "a native unit's owner")
	if err != nil {
		return nil, err
	}
	owner := &protocol.Reference{}
	for key, target := range map[string]*string{
		"engine": &owner.Engine, "database": &owner.Database, "catalog": &owner.Catalog, "schema": &owner.Schema,
		"kind": &owner.Kind, "name": &owner.Name, "displayName": &owner.DisplayName,
	} {
		if value, set := values[key]; set {
			if *target, ok = value.StringValueOK(); !ok {
				return nil, errors.New("a native unit's owner holds strings")
			}
		}
	}
	for key, target := range map[string]*[]string{"path": &owner.Path, "overload": &owner.Overload} {
		if value, set := values[key]; set {
			if *target, err = stringList(value, "an owner's "+key); err != nil {
				return nil, err
			}
		}
	}
	return owner, nil
}

// stringList reads an array of strings.
func stringList(value bson.RawValue, what string) ([]string, error) {
	array, ok := value.ArrayOK()
	if !ok {
		return nil, errors.New(what + " is an array of strings")
	}
	items, err := array.Values()
	if err != nil {
		return nil, errors.New(what + " is an array of strings")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.StringValueOK()
		if !ok {
			return nil, errors.New(what + " is an array of strings")
		}
		out = append(out, text)
	}
	return out, nil
}
