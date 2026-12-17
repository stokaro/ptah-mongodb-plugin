//go:build integration

package integration_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	providerruntime "ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// host drives the provider the way Ptah does when it plans and applies a
// schema: a provider process that lists every two-way feature, and a
// session on a database of the test's own.
type host struct {
	server   server
	client   *providerruntime.Client
	session  *protocol.Session
	database string
	address  string
}

func newHost(c *qt.C) host {
	c.Helper()
	s := liveServer(c)
	database, address := s.freshDatabase(c)
	client := startHostProvider(c)
	return host{server: s, client: client, session: openSession(c, client, address), database: database, address: address}
}

// startHostProvider starts the provider under a host that requires
// inspection, rendering and execution and acts on every two-way feature.
func startHostProvider(c *qt.C) *providerruntime.Client {
	c.Helper()
	binary, digest := providerBinary(c)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := providerruntime.Start(ctx, providerruntime.Options{
		Executable: binary, SHA256: digest, ProviderID: backend.ProviderID, HostFeatures: provider.TwoWayFeatures(),
		RequiredFeatures: []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature},
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(client.Close)
	return client
}

// identifiers are the identifier facts of the engine, as a host sends them.
func identifiers() *protocol.ComparisonIdentifiers {
	return &protocol.ComparisonIdentifiers{Rules: backend.Description().GetEngines()[0].GetIdentifiers()}
}

// declared is the desired side of declarations.
func (h host) declared(c *qt.C, declarations []declaration) *protocol.ComparisonState {
	c.Helper()
	return desiredState(c, h.client, h.database, declarations)
}

// inspected is the current side: the session's database as the provider
// reads it, with the coverage it reported.
func (h host) inspected(c *qt.C) *protocol.ComparisonState {
	c.Helper()
	state, _ := currentState(c, h.client, h.session)
	return state
}

// compare compares desired with what the session's database holds.
func (h host) compare(c *qt.C, desired, current *protocol.ComparisonState) *protocol.ComparedModels {
	c.Helper()
	result, err := h.client.CompareModels(c.Context(), &protocol.CompareModelsRequest{
		Engine: model.Engine, ComparisonId: backend.ComparisonID, Kinds: model.ObjectKinds, Identifiers: identifiers(),
		DatabasePath: h.database, Desired: desired, Current: current,
	})
	c.Assert(err, qt.IsNil)
	return result
}

// plan compares desired with the database and plans the changes, with both
// sides as the captured objects.
func (h host) plan(c *qt.C, desired *protocol.ComparisonState) *protocol.PlannedFeatures {
	c.Helper()
	current := h.inspected(c)
	compared := h.compare(c, desired, current)
	c.Assert(compared.GetUndecided(), qt.HasLen, 0, qt.Commentf("%v", compared.GetUndecided()))
	request := &protocol.PlanFeaturesRequest{
		Engine: model.Engine, PlanningId: backend.PlanningID, TargetFeatures: []string{provider.PlanningObjectContextFeature}, Identifiers: identifiers(),
		DatabasePath: h.database, DesiredObjects: desired, CurrentObjects: current, ContextKinds: model.ObjectKinds,
	}
	for _, change := range compared.GetChanges() {
		request.Changes = append(request.Changes, &protocol.PlanningChange{Subject: change.GetSubject(), Value: change.GetValue()})
		request.ChangedSubjects = append(request.ChangedSubjects, change.GetSubject())
	}
	slices.SortFunc(request.ChangedSubjects, provider.CompareIdentities)
	result, err := h.client.PlanFeatures(c.Context(), request)
	c.Assert(err, qt.IsNil)
	return result
}

// ordered returns the steps of a plan in an order its dependencies allow,
// keeping the plan's order where they say nothing.
func ordered(c *qt.C, planned *protocol.PlannedFeatures) []*protocol.PlanningStep {
	c.Helper()
	var steps []*protocol.PlanningStep
	waits := make(map[string]int)
	after := make(map[string][]string)
	for _, contribution := range planned.GetContributions() {
		steps = append(steps, contribution.GetSteps()...)
		for _, dependency := range contribution.GetDependencies() {
			waits[dependency.GetAfter().GetName()]++
			after[dependency.GetBefore().GetName()] = append(after[dependency.GetBefore().GetName()], dependency.GetAfter().GetName())
		}
	}
	var out []*protocol.PlanningStep
	for len(out) < len(steps) {
		next := slices.IndexFunc(steps, func(s *protocol.PlanningStep) bool {
			return waits[s.GetId().GetName()] == 0 && !slices.Contains(out, s)
		})
		c.Assert(next, qt.Not(qt.Equals), -1, qt.Commentf("the plan's dependencies hold a cycle"))
		out = append(out, steps[next])
		for _, name := range after[steps[next].GetId().GetName()] {
			waits[name]--
		}
	}
	return out
}

// steps names the steps of a plan in the order they run.
func stepNames(c *qt.C, planned *protocol.PlannedFeatures) []string {
	c.Helper()
	var out []string
	for _, step := range ordered(c, planned) {
		out = append(out, step.GetId().GetName()+" "+step.GetMetadata().GetImpact().String())
	}
	return out
}

// render renders the steps of a plan in order, as the host does.
func (h host) render(c *qt.C, planned *protocol.PlannedFeatures) []*protocol.Unit {
	c.Helper()
	return h.renderIn(c, protocol.RenderRequest_ANY, planned)
}

// renderIn renders a plan's steps in form, in the order they run, and
// requires the render to refuse nothing. Ptah asks for the FILE form when
// it writes a migration file.
func (h host) renderIn(c *qt.C, form protocol.RenderRequest_Form, planned *protocol.PlannedFeatures) []*protocol.Unit {
	c.Helper()
	request := &protocol.RenderRequest{Engine: model.Engine, Form: form}
	for _, step := range ordered(c, planned) {
		value := step.GetOperation().GetValue()
		request.Changes = append(request.Changes, &protocol.Change{Id: value.GetId(), Object: value.GetValue().GetOwner(),
			Operation: &protocol.Change_Native{Native: &protocol.NativeOperation{Value: value, Role: step.GetOperation().GetRole()}}})
	}
	result, err := h.client.Render(c.Context(), request)
	c.Assert(err, qt.IsNil)
	c.Assert(result.GetRefusal(), qt.IsNil)
	return result.GetUnits()
}

// execute runs units on the session, once.
func (h host) execute(ctx context.Context, units []*protocol.Unit) (*protocol.Execution, error) {
	return h.client.Execute(ctx, &protocol.ExecuteRequest{SessionId: h.session.GetId(), RequestId: rand.Text(), Units: units})
}

// run plans the declarations, requires the plan to hold no refusal,
// renders it and executes it once. It returns the plan's steps in the order
// they ran and the execution's outcome.
func (h host) run(c *qt.C, declarations []declaration) (steps []string, result string) {
	c.Helper()
	return h.runState(c, h.declared(c, declarations))
}

// runState is run with a desired state of the host's database.
func (h host) runState(c *qt.C, desired *protocol.ComparisonState) (steps []string, result string) {
	c.Helper()
	planned := h.plan(c, desired)
	c.Assert(planned.GetDiagnostics(), qt.HasLen, 0, qt.Commentf("%v", planned.GetDiagnostics()))
	units := h.render(c, planned)
	c.Assert(units, qt.Not(qt.HasLen), 0)
	execution, err := h.execute(c.Context(), units)
	return stepNames(c, planned), outcome(c, execution, err)
}

// apply runs the declarations and requires every unit applied. It returns
// the plan's steps in the order they ran.
func (h host) apply(c *qt.C, declarations []declaration) []string {
	c.Helper()
	steps, result := h.run(c, declarations)
	c.Assert(result, qt.Equals, fmt.Sprintf("APPLIED %d", len(steps)))
	return steps
}

// converged requires the database to hold exactly the declarations: a plan
// against it has no step, and the database holds no object they leave out,
// which a plan leaves alone. The _id index comes with its collection.
func (h host) converged(c *qt.C, declarations []declaration) {
	c.Helper()
	current := h.inspected(c)
	compared := h.compare(c, h.declared(c, declarations), current)
	c.Assert(compared.GetChanges(), qt.HasLen, 0, qt.Commentf("%v", compared.GetChanges()))
	c.Assert(compared.GetUndecided(), qt.HasLen, 0, qt.Commentf("%v", compared.GetUndecided()))
	var want []string
	for _, d := range declarations {
		if !d.absent {
			want = append(want, label(d.subject("")))
		}
	}
	slices.Sort(want)
	c.Assert(inspectedObjects(c, current), qt.DeepEquals, want)
}

// inspectedObjects returns the label of every object an inspection recorded,
// sorted, but the indexes the server makes with a collection and a plan
// never acts on: the _id index, a clustered index and the index of a
// time-series collection.
func inspectedObjects(c *qt.C, state *protocol.ComparisonState) []string {
	c.Helper()
	subjects := make([]model.Subject, 0, len(state.GetRecords()))
	timeSeries := make(map[string]bool)
	clustered := make(map[model.Subject]bool)
	for _, record := range state.GetRecords() {
		subject, err := model.ParseIdentity(record.GetSubject())
		c.Assert(err, qt.IsNil)
		subject = subject.Local()
		subjects = append(subjects, subject)
		object, err := model.DecodeObject(subject, record.GetValue().GetValue().GetPayload(), model.Observed)
		c.Assert(err, qt.IsNil)
		timeSeries[subject.Name] = timeSeries[subject.Name] || subject.Kind == model.KindCollection && object.Collection.Shape() == model.ShapeTimeSeries
		clustered[subject] = subject.Kind == model.KindIndex && object.Index.Clustered()
	}
	var out []string
	for _, subject := range subjects {
		made := subject.Kind == model.KindIndex && (subject.Name == model.IDIndexName || clustered[subject] || timeSeries[subject.Collection])
		if !made {
			out = append(out, label(subject))
		}
	}
	slices.Sort(out)
	return out
}

// outcome renders what an execution reports: "APPLIED n" when every unit
// applied, otherwise the outcome, the units applied before it stopped and
// the provider's reason, as the SDK's client reports them.
func outcome(c *qt.C, execution *protocol.Execution, err error) string {
	c.Helper()
	if err == nil {
		return fmt.Sprintf("APPLIED %d", execution.GetAppliedCount())
	}
	var failed *provider.ExecutionError
	c.Assert(err, qt.ErrorAs, &failed)
	return fmt.Sprintf("%s %d: %s", failed.Outcome, failed.Applied, failed.Reason)
}
