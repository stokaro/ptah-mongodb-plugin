package plan

import (
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

func (r *run) viewOperations(c *change) ([]model.Operation, *refusal, error) {
	name := c.subject.Name
	switch c.value.Action {
	case model.ActionCreate, model.ActionModify:
		after, err := model.DecodeView(c.value.After)
		if err != nil {
			return nil, nil, err
		}
		if _, err := model.ViewDependencies(after.Options); err != nil {
			return nil, refuse(protocol.PlanningDiagnostic_INVALID_SCHEMA, "%s", err.Error()), nil
		}
		if cycle := r.cycle(name); cycle != nil {
			return nil, refuse(protocol.PlanningDiagnostic_INVALID_SCHEMA, "the declared views read each other in a cycle: %s", strings.Join(cycle, " -> ")), nil
		}
		if c.value.Action == model.ActionCreate {
			return []model.Operation{{Op: model.OpCreateView, Collection: name, Body: after.Options}}, nil, nil
		}
		before, err := model.DecodeView(c.value.Before)
		if err != nil {
			return nil, nil, err
		}
		return []model.Operation{{Op: model.OpModifyView, Collection: name, Body: definition(after.Options), Expect: model.Expectation{View: definition(before.Options)}}}, nil, nil
	default:
		before, err := model.DecodeView(c.value.Before)
		if err != nil {
			return nil, nil, err
		}
		if refused := r.readByViews(c.subject); refused != nil {
			return nil, refused, nil
		}
		return []model.Operation{{Op: model.OpDropView, Collection: name, Expect: model.Expectation{View: definition(before.Options)}}}, nil, nil
	}
}

// definition returns the part of a view's options collMod changes: viewOn
// and pipeline.
func definition(options bson.Raw) bson.Raw {
	return marshal(bson.D{{Key: "viewOn", Value: options.Lookup("viewOn")}, {Key: "pipeline", Value: options.Lookup("pipeline")}})
}

// readByViews refuses dropping a namespace a declared view still reads, and
// any drop while a declared view holds a stage whose reads the plan cannot
// know: the server keeps a view whose source is dropped, and the view then
// reads nothing, measured on 8.0.40 and 9.0.9.
func (r *run) readByViews(dropped model.Subject) *refusal {
	for _, view := range r.desiredViews() {
		dependencies, err := model.ViewDependencies(r.desired[view].View.Options)
		switch {
		case err != nil:
			continue
		case slices.Contains(dependencies.Names, dropped.Name):
			return refuse(protocol.PlanningDiagnostic_INVALID_SCHEMA, "the declared view %q reads it", view.Name)
		case !dependencies.Complete:
			return refuse(protocol.PlanningDiagnostic_UNSUPPORTED_FEATURE,
				"the declared view %q holds a pipeline stage whose reads the plan cannot know, so dropping a namespace could break it", view.Name)
		}
	}
	return nil
}

// desiredViews returns the declared views, by name.
func (r *run) desiredViews() []model.Subject {
	var views []model.Subject
	for subject, object := range r.desired {
		if subject.Kind == model.KindView && object.View != nil {
			views = append(views, subject)
		}
	}
	slices.SortFunc(views, func(a, b model.Subject) int { return compareStrings(a.Name, b.Name) })
	return views
}

// cycle returns the names of a cycle of declared views that passes through
// view, or nil when there is none. The server refuses a view that reads
// itself through other views (GraphContainsCycle, 5).
func (r *run) cycle(view string) []string {
	reads := make(map[string][]string)
	for _, subject := range r.desiredViews() {
		dependencies, err := model.ViewDependencies(r.desired[subject].View.Options)
		if err == nil {
			reads[subject.Name] = dependencies.Names
		}
	}
	var path []string
	var visit func(name string) []string
	visit = func(name string) []string {
		if len(path) != 0 && name == view {
			return append(slices.Clone(path), name)
		}
		if slices.Contains(path, name) {
			return nil
		}
		path = append(path, name)
		defer func() { path = path[:len(path)-1] }()
		for _, next := range reads[name] {
			if found := visit(next); found != nil {
				return found
			}
		}
		return nil
	}
	return visit(view)
}
