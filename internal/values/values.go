// Package values normalizes the provider's model values and builds their
// envelopes. Decoding, comparison, planning and the gRPC services share it,
// so a value is read under one set of rules whichever service meets it.
package values

import (
	"fmt"

	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// Envelope wraps payload as a value of the model of kind and representation,
// owned by subject.
func Envelope(providerID string, representation protocol.ValueInput_Representation, kind string, subject model.Subject, payload []byte) *protocol.Envelope {
	return &protocol.Envelope{
		ProviderId: providerID, Kind: kind, SchemaVersion: model.SchemaVersion, Encoding: codec.PayloadEncoding,
		Owner: subject.Reference(), Payload: payload, DefinitionSha256: model.Model(kind, representation).GetDefinitionSha256(),
	}
}

// Normalize returns the normalized form of one value: its comparison
// projection for an object, its payload for a change or an operation, and the
// effect a change or an operation has.
func Normalize(input *protocol.ValueInput) (*protocol.NormalizedValue, error) {
	envelope := input.GetValue()
	subject, err := model.ParseReference(envelope.GetOwner())
	if err != nil {
		return nil, err
	}
	normalized := &protocol.NormalizedValue{Id: input.GetId(), Value: proto.CloneOf(envelope), NormalizedOwner: subject.Reference()}
	var projection []byte
	switch input.GetRepresentation() {
	case protocol.ValueInput_DESIRED, protocol.ValueInput_OBSERVED:
		if envelope.GetKind() != subject.Kind {
			return nil, fmt.Errorf("%w: the value's kind differs from its owner's", model.ErrPayload)
		}
		side := model.Desired
		if input.GetRepresentation() == protocol.ValueInput_OBSERVED {
			side = model.Observed
		}
		object, err := model.DecodeObject(subject, envelope.GetPayload(), side)
		if err != nil {
			return nil, err
		}
		if projection, err = codec.FormatCanonical(object.Project()); err != nil {
			return nil, err
		}
		normalized.CanonicalFormat = model.ProjectionFormat(subject.Kind)
	case protocol.ValueInput_CHANGE:
		if envelope.GetKind() != model.ChangeKind(subject.Kind) {
			return nil, fmt.Errorf("%w: the change's kind is not its owner's change kind", model.ErrPayload)
		}
		change, err := compare.ReadChange(subject, envelope.GetPayload())
		if err != nil {
			return nil, err
		}
		if projection, err = codec.FormatCanonical(envelope.GetPayload()); err != nil {
			return nil, err
		}
		normalized.CanonicalFormat = model.ProjectionFormat(envelope.GetKind())
		normalized.ChangeSemantics = change.Semantics(subject.Kind)
	case protocol.ValueInput_OPERATION:
		op, err := Operation(envelope)
		if err != nil {
			return nil, err
		}
		if projection, err = codec.FormatCanonical(envelope.GetPayload()); err != nil {
			return nil, err
		}
		normalized.CanonicalFormat = model.OperationFormat(subject.Kind)
		normalized.OperationSemantics = op.Semantics()
	default:
		return nil, fmt.Errorf("%w: the provider has no %s models", model.ErrPayload, input.GetRepresentation())
	}
	normalized.CanonicalProjection = projection
	return normalized, nil
}

// Operation reads an operation envelope: an operation of its owner's kind,
// in the provider's layout and encoding, on its owner, or a rename to it.
// Execute reads a unit with it, and so does the split of a migration file,
// so a file the split accepts holds no unit Execute would refuse.
func Operation(envelope *protocol.Envelope) (model.Operation, error) {
	subject, err := model.ParseReference(envelope.GetOwner())
	if err != nil {
		return model.Operation{}, err
	}
	if envelope.GetKind() != subject.Kind || envelope.GetDefinitionSha256() != model.Model(subject.Kind, protocol.ValueInput_OPERATION).GetDefinitionSha256() {
		return model.Operation{}, fmt.Errorf("%w: the value is not an operation of its owner's kind", model.ErrPayload)
	}
	if envelope.GetSchemaVersion() != model.SchemaVersion || envelope.GetEncoding() != codec.PayloadEncoding {
		return model.Operation{}, fmt.Errorf("%w: the operation is not in the layout and encoding of the provider's model", model.ErrPayload)
	}
	op, err := model.DecodeOperation(subject.Kind, envelope.GetPayload())
	if err != nil {
		return model.Operation{}, err
	}
	// A rename's owner is the collection the change declares, which is the
	// rename's new name or, undoing one, its old one.
	onOwner := op.Collection == subject.Namespace() || op.Op == model.OpRenameCollection && op.To == subject.Namespace()
	if !onOwner || (subject.Kind == model.KindIndex && op.Index != subject.Name) {
		return model.Operation{}, fmt.Errorf("%w: the operation acts on another object than its owner", model.ErrPayload)
	}
	return op, nil
}

// Convert turns one observed value into the desired value that declares it,
// keeping its ID and owner. The provider converts in that direction only: a
// declaration cannot predict the UUID the server assigns a collection.
func Convert(providerID string, from, to protocol.ValueInput_Representation, value *protocol.NormalizedValue) (*protocol.NormalizedValue, error) {
	if from != protocol.ValueInput_OBSERVED || to != protocol.ValueInput_DESIRED {
		return nil, fmt.Errorf("%w: the provider converts observed values to desired ones only; a declaration does not predict "+
			"what the server assigns", model.ErrPayload)
	}
	envelope := value.GetValue()
	subject, err := model.ParseReference(envelope.GetOwner())
	if err != nil {
		return nil, err
	}
	if envelope.GetKind() != subject.Kind {
		return nil, fmt.Errorf("%w: the value's kind differs from its owner's", model.ErrPayload)
	}
	payload, err := model.DesiredPayload(subject, envelope.GetPayload())
	if err != nil {
		return nil, err
	}
	converted := Envelope(providerID, protocol.ValueInput_DESIRED, subject.Kind, subject, payload)
	converted.Owner = proto.CloneOf(envelope.GetOwner())
	return Normalize(&protocol.ValueInput{Id: value.GetId(), Representation: protocol.ValueInput_DESIRED, Value: converted})
}
