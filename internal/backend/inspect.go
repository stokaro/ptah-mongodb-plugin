package backend

import (
	"context"
	"slices"

	"google.golang.org/grpc/codes"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// outsideDatabase is the knowledge of every kind outside the session's
// database: a session reads one database.
const outsideDatabase = "a session inspects its own database alone"

// Inspect reads the session's database. MongoDB has no schemas, so a
// request that selects some is refused rather than read as a filter.
func (p *Provider) Inspect(ctx context.Context, request *protocol.InspectRequest) (*protocol.Schema, error) {
	conn, err := p.session(request.GetSessionId())
	if err != nil {
		return nil, err
	}
	if len(request.GetSchemas()) != 0 {
		return nil, runtime.ErrorWithReason(codes.InvalidArgument, "MongoDB has no schemas; inspection reads the session's database whole")
	}
	snapshot, err := inspect.Read(ctx, conn, conn.Database, inspect.DefaultLimits)
	if err != nil {
		return nil, serverError(ctx, err)
	}
	return Schema(snapshot, targetFeatures(ctx)), nil
}

// targetFeatures are the engine's features the host negotiated: the features
// of every session and of every inspection. They bind the values an
// inspection reports to the session's target as the host binds a decoded
// declaration to it, and a host compares values of one target profile only:
// without them an observed value and a declared one cannot meet in one
// comparison. A host checks that an inspection names its session's features.
func targetFeatures(ctx context.Context) []string {
	return provider.NegotiatedDescription(Description(), provider.HostFeatures(ctx)).GetEngines()[0].GetFeatures()
}

// Schema returns the inspection reply for a snapshot: every record as a
// native object with complete subject coverage, every object found and not
// described with unrepresentable coverage and its reason, and for each kind
// complete knowledge of the session's database unless the server refused to
// list it. A collection that holds the provider's migration state is a
// reserved object, never a native one: its indexes are uninspected, and a
// plan neither creates nor drops it.
//
// features are the engine features the host negotiated, which the reply
// names. When they include schema.not-described, the reply records that it
// does not describe the database's Search indexes, so a host neither takes
// their absence for a removal nor a plan for a complete account of the
// database's indexes.
func Schema(snapshot inspect.Snapshot, features []string) *protocol.Schema {
	coverage := &protocol.ModelCoverage{Representation: protocol.ValueInput_OBSERVED}
	database := &protocol.NamespaceComponent{Source: snapshot.Database, Normalized: snapshot.Database}
	for _, kind := range model.ObjectKinds {
		region := &protocol.ModelNamespaceKnowledge{Scope: &protocol.ModelNamespace{Database: database}, Knowledge: complete()}
		if snapshot.CollectionsUnread {
			region.Knowledge = unknown(protocol.ModelKnowledge_UNINSPECTED, "the server refused listCollections for lack of privilege")
		}
		entry := &protocol.ModelKindCoverage{
			Model:     model.Model(kind, protocol.ValueInput_OBSERVED),
			Knowledge: unknown(protocol.ModelKnowledge_UNINSPECTED, outsideDatabase),
			Regions:   []*protocol.ModelNamespaceKnowledge{region},
		}
		if kind == model.KindIndex {
			for _, collection := range snapshot.IndexesUnread {
				entry.Regions = append(entry.Regions, &protocol.ModelNamespaceKnowledge{
					Scope:     &protocol.ModelNamespace{Database: database, PathPrefix: []*protocol.NamespaceComponent{{Source: collection, Normalized: collection}}},
					Knowledge: unknown(protocol.ModelKnowledge_UNINSPECTED, "the server refused listIndexes on the collection for lack of privilege"),
				})
			}
			for _, reserved := range snapshot.Reserved {
				entry.Regions = append(entry.Regions, &protocol.ModelNamespaceKnowledge{
					Scope:     &protocol.ModelNamespace{Database: database, PathPrefix: []*protocol.NamespaceComponent{{Source: reserved.Name, Normalized: reserved.Name}}},
					Knowledge: unknown(protocol.ModelKnowledge_UNINSPECTED, reservedReason),
				})
			}
		}
		coverage.Kinds = append(coverage.Kinds, entry)
	}
	schema := &protocol.Schema{Complete: true, Engine: model.Engine, Coverage: coverage, TargetFeatures: features}
	if slices.Contains(features, provider.NotDescribedFeature) {
		schema.NotDescribed = []*protocol.SchemaCoverageLimit{{Kind: SearchIndexKind, Reason: "unsupported", Provenance: "derived-from-target"}}
	}
	for _, record := range snapshot.Records {
		subject := record.Object.Subject
		schema.NativeObjects = append(schema.NativeObjects, &protocol.Envelope{
			ProviderId: ProviderID, Kind: subject.Kind, SchemaVersion: model.SchemaVersion, Encoding: codec.PayloadEncoding,
			Owner: subject.Reference(), Payload: record.Payload,
			DefinitionSha256: model.Model(subject.Kind, protocol.ValueInput_OBSERVED).GetDefinitionSha256(),
		})
		coverage.Subjects = append(coverage.Subjects, subjectCoverage(subject, complete()))
	}
	for _, found := range snapshot.Unrepresentable {
		coverage.Subjects = append(coverage.Subjects, subjectCoverage(found.Subject, unknown(protocol.ModelKnowledge_UNREPRESENTABLE, found.Reason)))
		if found.Subject.Kind == model.KindCollection {
			// Inspection does not read the indexes of a collection it does
			// not describe, so a plan neither creates nor drops one there.
			indexes := coverage.Kinds[slices.Index(model.ObjectKinds, model.KindIndex)]
			indexes.Regions = append(indexes.Regions, &protocol.ModelNamespaceKnowledge{
				Scope:     &protocol.ModelNamespace{Database: database, PathPrefix: []*protocol.NamespaceComponent{{Source: found.Subject.Name, Normalized: found.Subject.Name}}},
				Knowledge: unknown(protocol.ModelKnowledge_UNINSPECTED, "the collection is not described: "+found.Reason),
			})
		}
	}
	for _, reserved := range snapshot.Reserved {
		reserve(schema, snapshot.Database, reserved)
	}
	return schema
}

// reservedReason is the coverage reason of the provider's own storage.
const reservedReason = "the collection holds the provider's migration state; no schema manages it"

// reservedKinds are the kinds a name of the provider's storage conflicts
// with: a collection or a view of that name would take its place.
var reservedKinds = []string{model.KindCollection, model.KindView}

// reserve reports one collection of the provider's storage as reserved,
// and each kind its name conflicts with as unrepresentable, so a desired
// state can neither create nor drop it.
func reserve(schema *protocol.Schema, database string, reserved inspect.Reserved) {
	purpose := protocol.ReservedObject_HISTORY
	if reserved.Purpose == model.LockStorage {
		purpose = protocol.ReservedObject_LOCK
	}
	object := model.Subject{Kind: model.KindCollection, Database: database, Name: reserved.Name}
	schema.ReservedObjects = append(schema.ReservedObjects, &protocol.ReservedObject{
		Object: object.Reference(), NormalizedObject: object.Reference(), Purpose: purpose, ConflictKinds: reservedKinds,
	})
	for _, kind := range reservedKinds {
		subject := model.Subject{Kind: kind, Database: database, Name: reserved.Name}
		schema.Coverage.Subjects = append(schema.Coverage.Subjects, subjectCoverage(subject, unknown(protocol.ModelKnowledge_UNREPRESENTABLE, reservedReason)))
	}
}

func subjectCoverage(subject model.Subject, knowledge *protocol.ModelKnowledge) *protocol.ModelSubjectCoverage {
	return &protocol.ModelSubjectCoverage{Kind: subject.Kind, Subject: subject.Reference(), NormalizedSubject: subject.Reference(), Knowledge: knowledge}
}

func complete() *protocol.ModelKnowledge {
	return &protocol.ModelKnowledge{State: protocol.ModelKnowledge_COMPLETE}
}

func unknown(state protocol.ModelKnowledge_State, reason string) *protocol.ModelKnowledge {
	return &protocol.ModelKnowledge{State: state, Reason: reason}
}
