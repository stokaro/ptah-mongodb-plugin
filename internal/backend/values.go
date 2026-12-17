package backend

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// NormalizeValues checks each value against its model and returns it with
// its normalized owner and its comparison projection, written as canonical
// Extended JSON v2. A desired value is checked as a declaration; a change
// value carries what it does to its object.
func (p *Provider) NormalizeValues(_ context.Context, request *protocol.NormalizeValuesRequest) (*protocol.NormalizedValues, error) {
	result := &protocol.NormalizedValues{Complete: true}
	for i, input := range request.GetValues() {
		value, err := normalize(input)
		if err != nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("value %d: %s", i, reasonOf(err)))
		}
		result.Values = append(result.Values, value)
	}
	return result, nil
}

func normalize(input *protocol.ValueInput) (*protocol.NormalizedValue, error) {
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
		object, err := model.DecodeObject(subject, envelope.GetPayload(), map[bool]model.Side{true: model.Observed}[input.GetRepresentation() == protocol.ValueInput_OBSERVED])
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
	default:
		return nil, fmt.Errorf("%w: the provider has no %s models", model.ErrPayload, input.GetRepresentation())
	}
	normalized.CanonicalProjection = projection
	return normalized, nil
}

// CompareModels compares the desired and observed collections, views and
// indexes of one request.
func (p *Provider) CompareModels(_ context.Context, request *protocol.CompareModelsRequest) (*protocol.ComparedModels, error) {
	result, err := compare.Comparer{ProviderID: ProviderID}.Compare(request)
	if err != nil {
		return nil, runtime.ErrorWithReason(codes.InvalidArgument, reasonOf(err))
	}
	return result, nil
}
