package backend

import (
	"context"

	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
)

// SplitMigration reads a mongodb.json file into its units. It reads the
// text alone.
func (p *Provider) SplitMigration(_ context.Context, request *protocol.SplitMigrationRequest) (*protocol.MigrationSplit, error) {
	return migration.Split(ProviderID, request), nil
}

// EncodeMigration writes the units of one direction of a plan as the body
// of a mongodb.json file, or refuses a unit the format cannot hold
// unchanged. The body is the same for the same units, in either direction.
func (p *Provider) EncodeMigration(_ context.Context, request *protocol.EncodeMigrationRequest) (*protocol.EncodedMigration, error) {
	body, refusal := migration.Encode(ProviderID, request.GetUnits())
	if refusal != nil {
		return &protocol.EncodedMigration{Refusal: refusal}, nil
	}
	return &protocol.EncodedMigration{Body: body}, nil
}
