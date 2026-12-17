// Package plan turns the changes the comparer decided into typed MongoDB
// operations: one planning step per server command, ordered by dependencies,
// each carrying the preconditions Execute checks before it dispatches the
// command. It runs offline. What it needs of the target, collection UUIDs,
// view definitions and the declared views that read a namespace, it reads
// from the captured objects the host sends with the planning request.
package plan

import (
	"errors"
	"fmt"
	"slices"

	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// ErrRequest marks a planning request the planner cannot read: a change or a
// captured object that is not a valid value of the provider's models.
var ErrRequest = errors.New("invalid MongoDB planning request")

// Planner plans the changes of a comparison.
type Planner struct {
	// ProviderID is the provider identifier the operation envelopes carry.
	ProviderID string
}

// Plan plans every change of request, or refuses the batch with diagnostics
// that name each change it cannot plan. A malformed request is an error.
func (p Planner) Plan(request *protocol.PlanFeaturesRequest) (*protocol.PlannedFeatures, error) {
	run, err := newRun(p.ProviderID, request)
	if err != nil {
		return nil, err
	}
	for i, change := range request.GetChanges() {
		if err := run.planChange(i, change); err != nil {
			return nil, err
		}
	}
	run.order()
	if len(run.refusals) != 0 {
		return &protocol.PlannedFeatures{Complete: true, Diagnostics: run.refusals}, nil
	}
	return run.reply(request)
}

// change is one decoded input change.
type change struct {
	index   int
	subject model.Subject
	kind    string
	value   model.Change
	steps   []*step
}

// step is one operation of the plan.
type step struct {
	name      string
	subject   model.Subject
	operation model.Operation
	effects   []effect
	notes     []string
}

type effect struct {
	subject model.Subject
	action  protocol.PlanningEffect_Action
}

type run struct {
	providerID string
	request    *protocol.PlanFeaturesRequest
	desired    map[model.Subject]model.Object
	current    map[model.Subject]model.Object
	changes    []*change
	refusals   []*protocol.PlanningDiagnostic
	edges      [][2]*step
}

func newRun(providerID string, request *protocol.PlanFeaturesRequest) (*run, error) {
	// The SDK refuses a request without the context the service's
	// description assigns, so this holds for every request that reaches
	// the planner; without it the planner could not tell an absent object
	// from one the host did not send.
	if len(request.GetContextKinds()) == 0 && len(request.GetChanges()) != 0 {
		return nil, fmt.Errorf("%w: the request carries no captured objects of the target", ErrRequest)
	}
	r := &run{providerID: providerID, request: request}
	var err error
	if r.desired, err = objects(request.GetDesiredObjects(), model.Desired); err != nil {
		return nil, err
	}
	if r.current, err = objects(request.GetCurrentObjects(), model.Observed); err != nil {
		return nil, err
	}
	return r, nil
}

// objects decodes the captured records of one side, keyed by their local
// subject. A desired value that declares its object absent is no object of
// the desired state and is left out.
func objects(state *protocol.ComparisonState, side model.Side) (map[model.Subject]model.Object, error) {
	out := make(map[model.Subject]model.Object, len(state.GetRecords()))
	for _, record := range state.GetRecords() {
		subject, err := model.ParseIdentity(record.GetSubject())
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRequest, err)
		}
		object, err := model.DecodeObject(subject, record.GetValue().GetValue().GetPayload(), side)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrRequest, subject.Local(), err)
		}
		if !object.Absent {
			out[subject.Local()] = object
		}
	}
	return out, nil
}

// objectKind returns the object kind of a change kind.
func objectKind(changeKind string) (string, bool) {
	for _, kind := range model.ObjectKinds {
		if model.ChangeKind(kind) == changeKind {
			return kind, true
		}
	}
	return "", false
}

func (r *run) planChange(i int, input *protocol.PlanningChange) error {
	envelope := input.GetValue().GetValue()
	kind, ok := objectKind(envelope.GetKind())
	if !ok {
		return fmt.Errorf("%w: change %d is not a MongoDB change", ErrRequest, i)
	}
	subject, err := model.ParseIdentity(input.GetSubject())
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRequest, err)
	}
	if subject.Kind != kind {
		return fmt.Errorf("%w: change %d names a subject of another kind", ErrRequest, i)
	}
	value, err := model.DecodeChange(kind, envelope.GetPayload())
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRequest, err)
	}
	c := &change{index: i, subject: subject.Local(), kind: envelope.GetKind(), value: value}
	r.changes = append(r.changes, c)
	operations, refusal, err := r.operations(c)
	if err != nil {
		return err
	}
	if refusal != nil {
		r.refuse(c, refusal.code, refusal.message)
		return nil
	}
	for n, operation := range operations {
		if err := operation.Validate(); err != nil {
			return fmt.Errorf("%w: change %d plans an invalid operation: %w", ErrRequest, i, err)
		}
		s := &step{name: fmt.Sprintf("%d.%d %s", i, n, operation.Op), subject: c.subject, operation: operation, effects: r.effects(c.subject, operation)}
		if previous := len(c.steps); previous != 0 {
			r.edges = append(r.edges, [2]*step{c.steps[previous-1], s})
		}
		c.steps = append(c.steps, s)
	}
	return nil
}

// refusal is why the planner cannot plan one change.
type refusal struct {
	code    protocol.PlanningDiagnostic_Code
	message string
}

func refuse(code protocol.PlanningDiagnostic_Code, format string, args ...any) *refusal {
	return &refusal{code: code, message: fmt.Sprintf(format, args...)}
}

func (r *run) refuse(c *change, code protocol.PlanningDiagnostic_Code, message string) {
	r.refusals = append(r.refusals, &protocol.PlanningDiagnostic{
		Code: code, Kind: c.kind, Object: c.subject.String(), Message: c.subject.String() + ": " + message,
		Input: &protocol.PlanningDiagnostic_Change{Change: uint32(c.index)}, // #nosec G115 -- a request holds fewer changes than uint32 counts
	})
}

func (r *run) operations(c *change) ([]model.Operation, *refusal, error) {
	switch c.subject.Kind {
	case model.KindCollection:
		return r.collectionOperations(c)
	case model.KindView:
		return r.viewOperations(c)
	default:
		return r.indexOperations(c)
	}
}

// effects returns what an operation does to the objects of the plan. A
// collection drop drops the collection's indexes with it.
func (r *run) effects(subject model.Subject, operation model.Operation) []effect {
	switch operation.Op {
	case model.OpCreateCollection, model.OpCreateView, model.OpCreateIndex:
		return []effect{{subject, protocol.PlanningEffect_CREATE}}
	case model.OpDropView, model.OpDropIndex:
		return []effect{{subject, protocol.PlanningEffect_DROP}}
	case model.OpDropCollection:
		effects := []effect{{subject, protocol.PlanningEffect_DROP}}
		for _, index := range r.currentIndexes(subject.Name) {
			effects = append(effects, effect{index, protocol.PlanningEffect_DROP})
		}
		return effects
	case model.OpRenameCollection:
		// The collection and its indexes leave the old name and appear
		// under the new one.
		effects := []effect{
			{model.Subject{Kind: model.KindCollection, Name: operation.Collection}, protocol.PlanningEffect_DROP},
			{model.Subject{Kind: model.KindCollection, Name: operation.To}, protocol.PlanningEffect_CREATE},
		}
		for _, index := range r.currentIndexes(operation.Collection) {
			moved := index
			moved.Collection = operation.To
			effects = append(effects, effect{index, protocol.PlanningEffect_DROP}, effect{moved, protocol.PlanningEffect_CREATE})
		}
		return effects
	default:
		return []effect{{subject, protocol.PlanningEffect_ALTER}}
	}
}

// currentIndexes returns the indexes the server holds on a collection, in a
// stable order.
func (r *run) currentIndexes(collection string) []model.Subject {
	var out []model.Subject
	for subject := range r.current {
		if subject.Kind == model.KindIndex && subject.Collection == collection {
			out = append(out, subject)
		}
	}
	slices.SortFunc(out, func(a, b model.Subject) int { return compareStrings(a.Name, b.Name) })
	return out
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// reply builds the successful reply: one contribution holding every step,
// one receipt per change and one per captured object.
func (r *run) reply(request *protocol.PlanFeaturesRequest) (*protocol.PlannedFeatures, error) {
	contribution := &protocol.PlanningContribution{Owner: r.providerID}
	result := &protocol.PlannedFeatures{Complete: true}
	var all []*step
	for _, c := range r.changes {
		receipt := &protocol.PlanningReceipt{Subject: request.GetChanges()[c.index].GetSubject(), Kind: c.kind, Strategy: strategy(c)}
		for _, s := range c.steps {
			planned, err := r.planningStep(s)
			if err != nil {
				return nil, err
			}
			contribution.Steps = append(contribution.Steps, planned)
			receipt.Steps = append(receipt.Steps, r.identity(s))
			all = append(all, s)
		}
		result.Changes = append(result.Changes, receipt)
	}
	for _, edge := range r.edges {
		contribution.Dependencies = append(contribution.Dependencies, &protocol.PlanningDependency{Before: r.identity(edge[0]), After: r.identity(edge[1])})
	}
	if len(contribution.GetSteps()) != 0 {
		result.Contributions = []*protocol.PlanningContribution{contribution}
	}
	for _, identity := range provider.PlanningObjectSubjects(request) {
		subject, err := model.ParseIdentity(identity)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRequest, err)
		}
		receipt := &protocol.PlanningReceipt{Subject: identity, Kind: identity.GetKind(), Strategy: "unchanged"}
		for _, s := range all {
			if slices.ContainsFunc(s.effects, func(e effect) bool { return e.subject == subject.Local() }) {
				receipt.Steps = append(receipt.Steps, r.identity(s))
				receipt.Strategy = "changed"
			}
		}
		result.Objects = append(result.Objects, receipt)
	}
	return result, nil
}

func (r *run) identity(s *step) *protocol.StepIdentity {
	return &protocol.StepIdentity{Owner: r.providerID, Name: s.name}
}

func (r *run) planningStep(s *step) (*protocol.PlanningStep, error) {
	payload, err := s.operation.Payload()
	if err != nil {
		return nil, err
	}
	envelope := values.Envelope(r.providerID, protocol.ValueInput_OPERATION, s.subject.Kind, s.subject, payload)
	value, err := values.Normalize(&protocol.ValueInput{Id: s.name, Representation: protocol.ValueInput_OPERATION, Value: envelope})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRequest, err)
	}
	semantics := value.GetOperationSemantics()
	metadata := &protocol.PlanningMetadata{
		// Each operation is one MongoDB command, outside any transaction:
		// collMod, drop and dropIndexes cannot run in one.
		Transaction: protocol.PlanningMetadata_FORBIDDEN,
		Impact:      semantics.GetImpact(), Reason: semantics.GetReason(),
	}
	for _, e := range s.effects {
		metadata.Effects = append(metadata.Effects, &protocol.PlanningEffect{Subject: e.subject.Identity(), Action: e.action})
	}
	return &protocol.PlanningStep{
		Id: r.identity(s), Metadata: metadata,
		// Every step asks for the dependent phase: the plan's own
		// dependencies order a replacement's drop before its creation.
		Operation: &protocol.PlanningOperation{Role: protocol.NativeOperation_STATEMENT, Value: value, Notes: s.notes, Phase: protocol.PlanningOperation_DEPENDENT},
	}, nil
}

// strategy names how a change is planned, for the change's receipt.
func strategy(c *change) string {
	switch {
	case len(c.steps) == 0:
		return "dropped with its collection"
	case c.value.Action == model.ActionReplace:
		return "drop the index, then create it again"
	case len(c.steps) > 1:
		return fmt.Sprintf("%s in %d steps", c.value.Action, len(c.steps))
	default:
		return c.value.Action
	}
}
