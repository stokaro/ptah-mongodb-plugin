package backend

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/address"
	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/hclsource"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/plan"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// ResolveDatabaseContext reads the database an address targets, without
// connecting: the URI path. Declared objects name no database and bind to
// it, and so do the references their views hold.
func (p *Provider) ResolveDatabaseContext(_ context.Context, request *protocol.DatabaseContextRequest) (*protocol.DatabaseContext, error) {
	if request.GetEngine() != model.Engine {
		return nil, runtime.ErrorWithReason(codes.InvalidArgument, "the provider serves the mongodb engine alone")
	}
	database, err := address.Database(request.GetAddress())
	if err != nil {
		return nil, addressError(err)
	}
	return databaseContext(database), nil
}

func databaseContext(database string) *protocol.DatabaseContext {
	return &protocol.DatabaseContext{Database: database, SourceDatabase: database}
}

// DecodeSource decodes the claimed HCL blocks of each document.
func (p *Provider) DecodeSource(_ context.Context, request *protocol.DecodeSourceRequest) (*protocol.DecodedSource, error) {
	result, err := hclsource.Decoder{ProviderID: ProviderID}.Decode(request)
	if err != nil {
		return nil, sourceError(err)
	}
	return result, nil
}

// EncodeSource writes desired values as HCL blocks.
func (p *Provider) EncodeSource(_ context.Context, request *protocol.EncodeSourceRequest) (*protocol.EncodedSource, error) {
	result, err := hclsource.Encode(request)
	if err != nil {
		return nil, sourceError(err)
	}
	return result, nil
}

// sourceError keeps the positioned text of a refused declaration, which the
// decoder wrote from fixed sentences and the names the document declares.
func sourceError(err error) error {
	if errors.Is(err, hclsource.ErrSource) && oneLine(err.Error()) {
		return runtime.ErrorWithReason(codes.InvalidArgument, err.Error())
	}
	return runtime.ErrorWithReason(codes.InvalidArgument, reasonOf(err))
}

// ConvertValues turns observed values into the desired values that declare
// them, for an export of a database to a schema.
func (p *Provider) ConvertValues(_ context.Context, request *protocol.ConvertValuesRequest) (*protocol.NormalizedValues, error) {
	result := &protocol.NormalizedValues{Complete: true}
	for i, value := range request.GetValues() {
		converted, err := values.Convert(ProviderID, request.GetFrom(), request.GetTo(), value)
		if err != nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("value %d: %s", i, reasonOf(err)))
		}
		result.Values = append(result.Values, converted)
	}
	return result, nil
}

// PlanFeatures plans the changes of a comparison as typed operations.
func (p *Provider) PlanFeatures(_ context.Context, request *protocol.PlanFeaturesRequest) (*protocol.PlannedFeatures, error) {
	result, err := plan.Planner{ProviderID: ProviderID}.Plan(request)
	if err != nil {
		return nil, runtime.ErrorWithReason(codes.InvalidArgument, reasonOf(err))
	}
	return result, nil
}

// Render returns each planned operation as a native unit: the operation's
// envelope, which Execute reads back. It refuses a change that is not one of
// the provider's operations.
func (p *Provider) Render(_ context.Context, request *protocol.RenderRequest) (*protocol.RenderResult, error) {
	result := &protocol.RenderResult{Complete: true}
	for i, change := range request.GetChanges() {
		native := change.GetNative()
		if native == nil || native.GetRole() != protocol.NativeOperation_STATEMENT {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("change %d is not a MongoDB operation", i))
		}
		if _, err := operation(native.GetValue().GetValue()); err != nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("change %d: %s", i, reasonOf(err)))
		}
		result.Units = append(result.Units, &protocol.Unit{ChangeId: change.GetId(), Body: &protocol.Unit_Native{Native: native.GetValue().GetValue()}})
	}
	return result, nil
}

// operation reads and checks a native unit's envelope.
func operation(envelope *protocol.Envelope) (model.Operation, error) {
	if envelope.GetProviderId() != ProviderID {
		return model.Operation{}, fmt.Errorf("%w: the unit belongs to another provider", model.ErrPayload)
	}
	return values.Operation(envelope)
}

// Execute runs a batch of native units on the session.
func (p *Provider) Execute(ctx context.Context, request *protocol.ExecuteRequest) (*protocol.Execution, error) {
	conn, err := p.session(request.GetSessionId())
	if err != nil {
		return nil, err
	}
	operations := make([]model.Operation, 0, len(request.GetUnits()))
	for i, unit := range request.GetUnits() {
		native := unit.GetNative()
		if native == nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("unit %d is not a MongoDB operation: the provider runs no SQL", i))
		}
		operation, err := operation(native)
		if err != nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("unit %d: %s", i, reasonOf(err)))
		}
		operations = append(operations, operation)
	}
	return apply.Execute(ctx, conn, operations), nil
}
