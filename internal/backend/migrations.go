package backend

import (
	"context"
	"slices"

	"google.golang.org/grpc/codes"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/reverse"
)

// SplitMigration reads a mongodb.json file into its units. It reads the
// text alone.
func (p *Provider) SplitMigration(_ context.Context, request *protocol.SplitMigrationRequest) (*protocol.MigrationSplit, error) {
	return migration.Split(ProviderID, request), nil
}

// EncodeMigration writes the units of one direction of a plan as the body
// of a mongodb.json file, or refuses a unit the format cannot hold
// unchanged. The body is the same for the same units, in either direction.
//
// It writes each unit as the request holds it. A planned operation that
// expects a collection's UUID is bound to the database the plan read, and a
// file applies to any database at its version, so the encoder refuses it
// and names it: Render writes a file's units without the UUID when Ptah asks
// for the FILE form.
func (p *Provider) EncodeMigration(_ context.Context, request *protocol.EncodeMigrationRequest) (*protocol.EncodedMigration, error) {
	if refusal := bound(request.GetUnits()); refusal != nil {
		return &protocol.EncodedMigration{Refusal: refusal}, nil
	}
	body, refusal := migration.Encode(ProviderID, request.GetUnits())
	if refusal != nil {
		return &protocol.EncodedMigration{Refusal: refusal}, nil
	}
	return &protocol.EncodedMigration{Body: body}, nil
}

// bound refuses the first planned operation of the provider that expects a
// collection's UUID. Any other unit is left to the encoder, which writes a
// document operation and refuses what is not the provider's.
func bound(units []*protocol.Unit) *protocol.MigrationEncodeRefusal {
	for _, unit := range units {
		native := unit.GetNative()
		if native.GetProviderId() != ProviderID || !slices.Contains(model.ObjectKinds, native.GetKind()) {
			continue
		}
		planned, err := operation(native)
		if err != nil {
			return &protocol.MigrationEncodeRefusal{ChangeId: unit.GetChangeId(), Reason: reasonOf(err)}
		}
		if planned.Expect.UUID != nil {
			return &protocol.MigrationEncodeRefusal{ChangeId: unit.GetChangeId(), Reason: boundUnit}
		}
	}
	return nil
}

// boundUnit is the reason a unit bound to the planned database has no
// place in a migration file.
const boundUnit = "the operation expects the UUID of a collection of the database the plan read, and a migration file binds no " +
	"collection; Ptah writes a file from the units Render returns in the FILE form"

// ReverseChanges undoes the changes of a comparison, offline: the down file
// of a generated migration plans the reverse changes it returns.
func (p *Provider) ReverseChanges(_ context.Context, request *protocol.ReverseChangesRequest) (*protocol.ReversedChanges, error) {
	result, err := reverse.Reverser{ProviderID: ProviderID}.Reverse(request)
	if err != nil {
		return nil, runtime.ErrorWithReason(codes.InvalidArgument, reasonOf(err))
	}
	return result, nil
}
