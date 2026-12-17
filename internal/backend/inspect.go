package backend

import (
	"context"

	"google.golang.org/grpc/codes"
	protocol "ptah.run/provider-sdk/protocol/experimental"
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
	return Schema(snapshot), nil
}

// Schema returns the inspection reply for a snapshot: every record as a
// native object with complete subject coverage, every object found and not
// described with unrepresentable coverage and its reason, and for each kind
// complete knowledge of the session's database unless the server refused to
// list it.
func Schema(snapshot inspect.Snapshot) *protocol.Schema {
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
		}
		coverage.Kinds = append(coverage.Kinds, entry)
	}
	schema := &protocol.Schema{Complete: true, Engine: model.Engine, Coverage: coverage}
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
	}
	return schema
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
