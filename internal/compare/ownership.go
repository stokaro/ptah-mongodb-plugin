package compare

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// What the desired side owns. A declaration speaks for the objects it
// declares and for the ones it declares absent, never for a whole kind:
// knowledge of a kind says the declaration was read whole, not that every
// object it leaves out must go. So an object the server holds and the
// declaration does not name is left alone, and nothing reports it; the
// protocol has no place for an object outside a declaration, and an
// undecided entry would make every drift check unproven.
//
// A drop needs a statement of its own: the subject declared absent, an
// index of a collection declared absent, or an index of a collection that
// owns all its indexes.

// declaredAbsent reports whether the desired side declares subject absent:
// an absent value, which absent = true decodes to, or a subject record of
// ABSENT knowledge.
func (r *comparison) declaredAbsent(subject model.Subject) bool {
	if r.desired.absent[subject.Local()] {
		return true
	}
	identity := bound(subject.Identity(), r.database)
	for _, record := range r.desired.coverage.GetSubjects() {
		if record.GetKind() == subject.Kind && provider.CompareIdentities(bound(record.GetSubject(), r.database), identity) == 0 {
			return record.GetKnowledge().GetState() == protocol.ModelKnowledge_ABSENT
		}
	}
	return false
}

// absentSubjects returns the subjects the desired side declares absent,
// each once, in subject order.
func (r *comparison) absentSubjects() []model.Subject {
	absent := maps.Clone(r.desired.absent)
	for _, record := range r.desired.coverage.GetSubjects() {
		if record.GetKnowledge().GetState() != protocol.ModelKnowledge_ABSENT {
			continue
		}
		subject, err := model.ParseIdentity(record.GetSubject())
		if err != nil || subject.Kind != record.GetKind() {
			continue
		}
		absent[subject.Local()] = true
	}
	return slices.SortedFunc(maps.Keys(absent), func(a, b model.Subject) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Collection, b.Collection), cmp.Compare(a.Name, b.Name))
	})
}

// owner returns the collection an index belongs to.
func owner(index model.Subject) model.Subject {
	return model.Subject{Kind: model.KindCollection, Database: index.Database, Name: index.Collection}
}

// owned reports whether the declaration owns an object the server holds
// and it does not declare, so that the comparison drops it.
func (r *comparison) owned(subject model.Subject) bool {
	if r.declaredAbsent(subject) {
		return true
	}
	if subject.Kind != model.KindIndex {
		return false
	}
	if r.declaredAbsent(owner(subject)) {
		return true
	}
	collection, declared := r.desired.objects[owner(subject)]
	return declared && collection.object.Collection.AllIndexes
}

// checkAbsent is undecided about an object declared absent that the server
// may hold without the inspection describing it: the comparison cannot
// tell that it is gone, and must not drop what it does not describe.
func (r *comparison) checkAbsent() {
	for _, subject := range r.absentSubjects() {
		if !slices.Contains(r.kinds, subject.Kind) || r.excluded(subject) {
			continue
		}
		if _, held := r.current.objects[subject]; held {
			continue
		}
		state := knowledge(r.current.coverage, subject.Kind, subject.Identity(), r.database)
		if !known(state.GetState()) {
			r.undecide(subject, "it is declared absent, and the inspection does not describe it: "+state.GetReason())
		}
	}
}

// renames are the collections the comparison renames, by their declared
// name, with the name the server holds them under.
type renames map[string]string

// resolveRenames decides each declared collection that names a collection
// it is renamed from. The server holding the declared name means the
// rename happened, and the declaration compares as any other; holding
// neither name, the collection is created. Holding the source alone, the
// source stands in for the declared collection, its indexes with it, and
// the comparison plans a rename. It is undecided when the server holds
// both names, holds a view under the source, or was not inspected for the
// source or its indexes.
func (r *comparison) resolveRenames() {
	r.renamed = make(renames)
	for _, subject := range r.subjects(model.KindCollection) {
		desired, declared := r.desired.objects[subject]
		if !declared || desired.object.Collection.RenamedFrom == "" || r.excluded(subject) {
			continue
		}
		source := model.Subject{Kind: model.KindCollection, Database: subject.Database, Name: desired.object.Collection.RenamedFrom}
		_, targetHeld := r.current.objects[subject]
		_, sourceHeld := r.current.objects[source]
		_, sourceDeclared := r.desired.objects[source]
		view := model.Subject{Kind: model.KindView, Database: subject.Database, Name: source.Name}
		_, sourceView := r.current.objects[view]
		indexes := knowledge(r.current.coverage, model.KindIndex, model.Subject{Kind: model.KindIndex, Database: subject.Database,
			Collection: source.Name, Name: model.IDIndexName}.Identity(), r.database)
		switch {
		case sourceDeclared || r.declaredAbsent(source):
			r.undecide(subject, fmt.Sprintf("it is renamed from %q, which the declaration declares too", source.Name))
			r.blocked = append(r.blocked, subject)
		case targetHeld && sourceHeld:
			r.undecide(subject, fmt.Sprintf("the server holds both %q and %q, which it is renamed from; drop or rename one of them first", subject.Name, source.Name))
			r.blocked = append(r.blocked, subject)
		case targetHeld:
		case sourceView:
			r.undecide(subject, fmt.Sprintf("it is renamed from %q, which the server holds as a view; a view is not renamed", source.Name))
			r.blocked = append(r.blocked, subject)
		case sourceHeld && !known(indexes.GetState()):
			r.undecide(subject, fmt.Sprintf("it is renamed from %q, whose indexes the inspection does not describe: %s", source.Name, indexes.GetReason()))
			r.blocked = append(r.blocked, subject)
		case sourceHeld:
			r.renamed[subject.Name] = source.Name
			r.moveCurrent(source.Name, subject.Name)
		case !known(knowledge(r.current.coverage, model.KindCollection, source.Identity(), r.database).GetState()):
			// Creating the declared collection beside a source the
			// inspection does not describe would leave the data under the
			// old name.
			r.undecide(subject, fmt.Sprintf("it is renamed from %q, which the inspection does not describe", source.Name))
			r.blocked = append(r.blocked, subject)
		}
	}
}

// moveCurrent files the server's collection from and its indexes under the
// name to, as they will be once renamed.
func (r *comparison) moveCurrent(from, to string) {
	moved := make(map[model.Subject]entry, len(r.current.objects))
	for subject, e := range r.current.objects {
		switch {
		case subject.Kind == model.KindCollection && subject.Name == from:
			subject.Name = to
		case subject.Kind == model.KindIndex && subject.Collection == from:
			subject.Collection = to
		}
		moved[subject] = e
	}
	r.current.objects = moved
}

// isBlocked reports whether the comparison is undecided about a collection
// it would otherwise rename, or about the collection an index belongs to,
// so that nothing is planned for it.
func (r *comparison) isBlocked(subject model.Subject) bool {
	if subject.Kind == model.KindIndex {
		subject = owner(subject)
	}
	return slices.Contains(r.blocked, subject)
}
