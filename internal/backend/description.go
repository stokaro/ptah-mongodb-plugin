// Package backend is the MongoDB provider served to Ptah: its description
// and the services behind it. It opens sessions, inspects a database's
// collections, views and indexes, normalizes values of the provider's own
// object kinds, decodes and encodes their HCL declarations, compares a
// desired state with the observed one, plans the changes as typed MongoDB
// operations, renders them as native units and executes those. For
// versioned migrations it keeps history and locks in the target database,
// splits and writes mongodb.json files, and executes their document
// operations.
//
// The provider analyzes and executes no SQL: its units are native envelopes,
// and it lists no sql.analyze.
package backend

import (
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/buildversion"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
	"github.com/stokaro/ptah-mongodb-plugin/internal/hclsource"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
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

// SRVScheme is the scheme of a seed list address resolved through DNS, the
// engine's one alias: an address of either scheme reaches the provider.
const SRVScheme = "mongodb+srv"

// PlanningID is the identifier of the one planning service, which plans the
// changes of every object kind.
const PlanningID = "operations"

// ReversalID is the identifier of the one reversal service, which undoes
// the changes of every object kind.
const ReversalID = "objects"

// minMinor is the contract minor the provider needs: 26.8 added the NUMBER
// attribute of HCL claims, which ttl_seconds, size and max use, and the
// migration format, and 26.9 the FILE form of Render, without which a
// migration file would hold units bound to the planned database.
const minMinor = 9

// engineFeatures are the two-way features the engine takes part in: the
// declarative schema workflow, then versioned migrations, whose history and
// locks live in the target database and whose files are mongodb.json.
var engineFeatures = []string{
	provider.DecodeSourceFeature,
	provider.EncodeSourceFeature,
	provider.HCLSourceFeature,
	provider.HCLNumbersFeature,
	provider.PlanningPolicyFeature,
	provider.PlanningStatementStyleFeature,
	provider.PlanningObjectContextFeature,
	provider.DatabaseContextFeature,

	provider.TransactionsFeature,
	provider.HistoryFeature,
	provider.LocksFeature,
	provider.MigrationSplitFeature,
	provider.MigrationFormatFeature,
	// A migration file holds the units Render writes in the FILE form,
	// which bind no collection UUID.
	provider.RenderFileUnitsFeature,
	// A generated migration's down file plans the reverse of its changes.
	provider.ReverseChangesFeature,
	// An inspection says that it does not describe Search and Vector
	// Search indexes, which listIndexes does not return.
	provider.NotDescribedFeature,
}

// SearchIndexKind is the kind of object an inspection never describes:
// an Atlas Search or Vector Search index. listIndexes does not return one,
// and $listSearchIndexes fails on a server without a search process
// (SearchNotEnabled, 31082, on 8.0.40 and 9.0.9), so the provider reads
// none and manages none.
const SearchIndexKind = "search_index"

// Description returns the provider description.
func Description() *protocol.Description {
	return &protocol.Description{
		Revision:         provider.Revision,
		MinContract:      &protocol.ContractVersion{Major: provider.Revision, Minor: minMinor},
		ProviderId:       ProviderID,
		Version:          buildversion.Version(),
		SemanticIdentity: semanticIdentity,
		Engines: []*protocol.Engine{{
			Id: model.Engine,
			// A host routes an address to the engine by its scheme, so the
			// SRV scheme the provider parses is the engine's alias.
			Aliases:     []string{SRVScheme},
			Identifiers: identifierRules(),
			ValueModels: append(model.ValueModels(), docop.ValueModel()),
			Comparisons: []*protocol.ModelComparison{{
				Id:          ComparisonID,
				Kinds:       model.ObjectKinds,
				ChangeKinds: []string{model.ChangeCollection, model.ChangeView, model.ChangeIndex},
				Placement:   protocol.ModelComparison_OBJECTS,
			}},
			Planning: []*protocol.ModelPlanning{{
				Id:             PlanningID,
				ChangeKinds:    []string{model.ChangeCollection, model.ChangeView, model.ChangeIndex},
				OperationKinds: model.ObjectKinds,
				ContextKinds:   model.ObjectKinds,
			}},
			Reversals: []*protocol.ModelReversal{{
				Id:          ReversalID,
				ChangeKinds: []string{model.ChangeCollection, model.ChangeView, model.ChangeIndex},
			}},
			HclSource:         &protocol.HCLSourceDeclaration{Blocks: hclsource.Claims()},
			Features:          engineFeatures,
			NotDescribedKinds: []string{SearchIndexKind},
			ReleaseLines:      releaseLines(),
			MigrationFormats:  []*protocol.MigrationFormat{{Extension: migration.Extension}},
		}},
		Features: append([]string{
			provider.InspectFeature,
			provider.NormalizeValuesFeature,
			provider.CompareModelsFeature,
			provider.ErrorReasonsFeature,

			// The declarative schema workflow and versioned migrations.
			provider.RenderFeature,
			provider.ExecuteFeature,
			provider.ConvertValuesFeature,
			provider.PlanFeaturesFeature,
		}, engineFeatures...),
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
