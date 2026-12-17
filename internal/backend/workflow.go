package backend

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/address"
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
//
// In the FILE form, which Ptah asks for when it writes a migration file,
// each unit holds the operation as Portable returns it: it expects no
// collection UUID, which binds it to the planned database, and checks each
// object by name and definition instead. An operation that would then check
// nothing refuses the batch with NO_FILE_FORM, naming its change.
func (p *Provider) Render(_ context.Context, request *protocol.RenderRequest) (*protocol.RenderResult, error) {
	file := request.GetForm() == protocol.RenderRequest_FILE
	result := &protocol.RenderResult{Complete: true}
	for i, change := range request.GetChanges() {
		native := change.GetNative()
		if native == nil || native.GetRole() != protocol.NativeOperation_STATEMENT {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("change %d is not a MongoDB operation", i))
		}
		envelope := native.GetValue().GetValue()
		planned, err := operation(envelope)
		if err != nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("change %d: %s", i, reasonOf(err)))
		}
		if file {
			written := planned.Portable()
			if written.Validate() != nil {
				// The planned operation is valid, so only the UUID it lost
				// can make it invalid: it expected nothing else.
				return &protocol.RenderResult{Refusal: &protocol.RenderRefusal{ChangeId: change.GetId(), Reason: protocol.RenderRefusal_NO_FILE_FORM,
					Message: noFileForm}}, nil
			}
			payload, err := written.Payload()
			if err != nil {
				return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("change %d: %s", i, reasonOf(err)))
			}
			envelope = proto.CloneOf(envelope)
			envelope.Payload = payload
		}
		result.Units = append(result.Units, &protocol.Unit{ChangeId: change.GetId(), Body: &protocol.Unit_Native{Native: envelope}})
	}
	return result, nil
}

// noFileForm is the reason a change has no unit a migration file can hold.
const noFileForm = "the operation binds to one collection by its UUID alone and states no definition a migration file can check"

// operation reads and checks a native unit's envelope.
func operation(envelope *protocol.Envelope) (model.Operation, error) {
	if envelope.GetProviderId() != ProviderID {
		return model.Operation{}, fmt.Errorf("%w: the unit belongs to another provider", model.ErrPayload)
	}
	return values.Operation(envelope)
}
