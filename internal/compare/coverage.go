package compare

import (
	"slices"

	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// known reports whether a state is an established answer: the subject's
// presence is known, so its absence from the records means it does not
// exist.
func known(state protocol.ModelKnowledge_State) bool {
	return state == protocol.ModelKnowledge_COMPLETE || state == protocol.ModelKnowledge_ABSENT
}

// knowledge returns what coverage establishes about subject of kind. A
// record naming the subject decides. Otherwise each knowledge source
// answers with its most specific region containing the subject, or with
// what it knows outside its regions, and the sources intersect: the answer
// is known only when every source knows it. A kind without coverage is
// unknown.
func knowledge(coverage *protocol.ComparisonCoverage, kind string, subject *protocol.ComparisonIdentity, database string) *protocol.ModelKnowledge {
	subject = bound(subject, database)
	for _, record := range coverage.GetSubjects() {
		if record.GetKind() == kind && provider.CompareIdentities(bound(record.GetSubject(), database), subject) == 0 {
			return record.GetKnowledge()
		}
	}
	index := slices.IndexFunc(coverage.GetKinds(), func(entry *protocol.ComparisonKindCoverage) bool { return entry.GetModel().GetKind() == kind })
	if index < 0 || len(coverage.GetKinds()[index].GetSources()) == 0 {
		return &protocol.ModelKnowledge{State: protocol.ModelKnowledge_UNINSPECTED, Reason: "the comparison carries no coverage of this kind"}
	}
	var answer *protocol.ModelKnowledge
	for _, source := range coverage.GetKinds()[index].GetSources() {
		found := source.GetOutside()
		specificity := -1
		for _, region := range source.GetRegions() {
			score, contains := regionContains(region.GetScope(), kind, subject)
			if contains && score > specificity {
				found, specificity = region.GetKnowledge(), score
			}
		}
		if answer == nil || (known(answer.GetState()) && !known(found.GetState())) {
			answer = found
		}
	}
	return answer
}

// regionContains reports whether scope contains subject and how specific
// scope is: the number of qualifiers it sets and path components it names.
func regionContains(scope *protocol.ComparisonNamespace, kind string, subject *protocol.ComparisonIdentity) (int, bool) {
	if len(scope.GetSubjectKinds()) != 0 && !slices.Contains(scope.GetSubjectKinds(), kind) {
		return 0, false
	}
	score := 0
	for _, pair := range [][2]*protocol.ComparisonPart{
		{scope.GetDatabase(), subject.GetDatabase()},
		{scope.GetCatalog(), subject.GetCatalog()},
		{scope.GetSchema(), subject.GetSchema()},
		{scope.GetParent(), subject.GetParent()},
	} {
		if !model.Spelled(pair[0]) {
			continue
		}
		if pair[0].GetNormalized() != pair[1].GetNormalized() {
			return 0, false
		}
		score++
	}
	prefix, path := scope.GetPathPrefix(), subject.GetPath()
	if len(prefix) > len(path) || (scope.GetPathExact() && len(prefix) != len(path)) {
		return 0, false
	}
	for i, part := range prefix {
		if part.GetNormalized() != path[i].GetNormalized() {
			return 0, false
		}
	}
	return score + len(prefix), true
}

// bound returns identity in the database a comparison binds its local
// objects to: a declared object, and an observed one the host localized,
// name no database, and stand in the comparison's. An empty database part
// names none.
func bound(identity *protocol.ComparisonIdentity, database string) *protocol.ComparisonIdentity {
	if model.Spelled(identity.GetDatabase()) || database == "" {
		return identity
	}
	identity = proto.CloneOf(identity)
	identity.Database = &protocol.ComparisonPart{Source: database, Normalized: database}
	return identity
}
