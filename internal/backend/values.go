package backend

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// NormalizeValues checks each value against its model and returns it with
// its normalized owner and its comparison projection, written as canonical
// Extended JSON v2. A desired value is checked as a declaration; a change
// value carries what it does to its object.
func (p *Provider) NormalizeValues(_ context.Context, request *protocol.NormalizeValuesRequest) (*protocol.NormalizedValues, error) {
	result := &protocol.NormalizedValues{Complete: true}
	for i, input := range request.GetValues() {
		value, err := normalizeValue(input)
		if err != nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("value %d: %s", i, reasonOf(err)))
		}
		result.Values = append(result.Values, value)
	}
	return result, nil
}

// normalize checks one value. The HCL decoder normalizes the values it
// decodes the same way, so the rules live in package values.
func normalize(input *protocol.ValueInput) (*protocol.NormalizedValue, error) {
	return values.Normalize(input)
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
