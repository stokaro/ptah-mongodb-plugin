package backend

import (
	"context"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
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
// A file applies to any database at the version it was generated at, not
// only to the one the plan read, so each planned operation is written as
// Portable returns it: without the collection UUID the plan read, with the
// definition it expects by name. Execute checks that definition, and the
// command carries the UUID Execute read. The encode step is the one place
// that knows the units are for a file: no planning or render request says
// so. For a unit that carries a UUID, the split of the body therefore
// returns the unit as the file holds it, which departs from the SDK's
// round-trip law; every other unit splits back unchanged.
func (p *Provider) EncodeMigration(_ context.Context, request *protocol.EncodeMigrationRequest) (*protocol.EncodedMigration, error) {
	units, refusal := portable(request.GetUnits())
	if refusal != nil {
		return &protocol.EncodedMigration{Refusal: refusal}, nil
	}
	body, refusal := migration.Encode(ProviderID, units)
	if refusal != nil {
		return &protocol.EncodedMigration{Refusal: refusal}, nil
	}
	return &protocol.EncodedMigration{Body: body}, nil
}

// portable returns units with each planned operation of the provider
// written as a file holds it. Any other unit is left to the encoder, which
// writes a document operation and refuses what is not the provider's.
func portable(units []*protocol.Unit) ([]*protocol.Unit, *protocol.MigrationEncodeRefusal) {
	out := make([]*protocol.Unit, 0, len(units))
	for _, unit := range units {
		native := unit.GetNative()
		if native.GetProviderId() != ProviderID || !slices.Contains(model.ObjectKinds, native.GetKind()) {
			out = append(out, unit)
			continue
		}
		planned, err := operation(native)
		if err != nil {
			return nil, &protocol.MigrationEncodeRefusal{ChangeId: unit.GetChangeId(), Reason: reasonOf(err)}
		}
		written := planned.Portable()
		// The planned operation is valid, so only the UUID it lost can make
		// it invalid: it expected nothing else.
		if written.Validate() != nil {
			return nil, &protocol.MigrationEncodeRefusal{ChangeId: unit.GetChangeId(),
				Reason: "the operation binds to one collection by its UUID alone and states no definition a migration file can check"}
		}
		payload, err := written.Payload()
		if err != nil {
			return nil, &protocol.MigrationEncodeRefusal{ChangeId: unit.GetChangeId(), Reason: "the operation cannot be written: " + reasonOf(err)}
		}
		rewritten := proto.CloneOf(unit)
		rewritten.GetNative().Payload = payload
		out = append(out, rewritten)
	}
	return out, nil
}

// ReverseChanges undoes the changes of a comparison, offline: the down file
// of a generated migration plans the reverse changes it returns.
func (p *Provider) ReverseChanges(_ context.Context, request *protocol.ReverseChangesRequest) (*protocol.ReversedChanges, error) {
	result, err := reverse.Reverser{ProviderID: ProviderID}.Reverse(request)
	if err != nil {
		return nil, runtime.ErrorWithReason(codes.InvalidArgument, reasonOf(err))
	}
	return result, nil
}
