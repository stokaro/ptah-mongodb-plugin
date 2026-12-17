// Package backend is the MongoDB provider served to Ptah: its description
// and the services behind it. It opens sessions, inspects a database's
// collections, views and indexes, normalizes values of the provider's own
// object kinds, and compares a desired state with the observed one.
//
// The provider describes no SQL service: it renders, analyzes and executes
// no SQL, so it lists neither schema.render, units.execute nor sql.analyze.
package backend

import (
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/buildversion"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// ProviderID is the provider identifier.
const ProviderID = "github.com/stokaro/ptah-mongodb-plugin"

// ComparisonID is the identifier of the one comparison service, which owns
// collections, views and indexes together.
const ComparisonID = "objects"

// semanticIdentity names the behavior the provider's comparisons and
// projections follow. A change to what a projection normalizes changes it.
const semanticIdentity = "mongodb-1"

// Description returns the provider description. The provider uses no
// addition a minor of contract 26 made, so it speaks to a host of 26.0 or
// any later minor of 26.
func Description() *protocol.Description {
	return &protocol.Description{
		Revision:         provider.Revision,
		MinContract:      &protocol.ContractVersion{Major: provider.Revision},
		ProviderId:       ProviderID,
		Version:          buildversion.Version(),
		SemanticIdentity: semanticIdentity,
		Engines: []*protocol.Engine{{
			Id:          model.Engine,
			Identifiers: identifierRules(),
			ValueModels: model.ValueModels(),
			Comparisons: []*protocol.ModelComparison{{
				Id:          ComparisonID,
				Kinds:       model.ObjectKinds,
				ChangeKinds: []string{model.ChangeCollection, model.ChangeView, model.ChangeIndex},
				Placement:   protocol.ModelComparison_OBJECTS,
			}},
			ReleaseLines: releaseLines(),
		}},
		Features: []string{
			provider.InspectFeature,
			provider.NormalizeValuesFeature,
			provider.CompareModelsFeature,
			provider.ErrorReasonsFeature,
		},
	}
}

// identifierRules: MongoDB compares database, collection and index names
// byte for byte, and an index name is unique within its collection.
func identifierRules() *protocol.IdentifierRules {
	return &protocol.IdentifierRules{
		TableNames:     protocol.IdentifierRules_EXACT,
		ColumnNames:    protocol.IdentifierRules_EXACT,
		IndexNames:     protocol.IdentifierRules_EXACT,
		IndexNamespace: protocol.IdentifierRules_TABLE,
	}
}

// releaseLines are the MongoDB release lines the provider's live tests run
// against, each on the official image of the line, standalone and as a
// single-node replica set.
func releaseLines() []*protocol.ReleaseLine {
	return []*protocol.ReleaseLine{
		{Line: "8.0", Label: "MongoDB 8.0", Support: protocol.ReleaseLine_CERTIFIED, Image: "mongo:8.0"},
		{Line: "9.0", Label: "MongoDB 9.0", Support: protocol.ReleaseLine_CERTIFIED, Image: "mongo:9.0"},
	}
}
