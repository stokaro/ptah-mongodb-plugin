package backend

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
)

func applied(message string) apply.Result {
	return apply.Result{Effect: apply.Applied, Message: message}
}

func unchanged(reason string) apply.Result {
	return apply.Result{Effect: apply.NotApplied, Reason: reason}
}

func uncertain(reason string) apply.Result {
	return apply.Result{Effect: apply.Unknown, Reason: reason}
}

// reasonInTransaction refuses a batch the host sends inside a transaction:
// no MongoDB command the provider runs takes part in one.
const reasonInTransaction = "the provider runs every unit outside a transaction; its migration format places each unit OUTSIDE"

// Execute runs a batch of native units on the session, in order and each
// outside any transaction: the operations a plan rendered and the document
// operations of a migration file, under the one outcome policy of package
// apply. A unit that is not one of the provider's is refused before anything
// runs, and so is a server the provider must not change. A session that
// lost a lock it holds runs nothing more.
func (p *Provider) Execute(ctx context.Context, request *protocol.ExecuteRequest) (*protocol.Execution, error) {
	conn, state, err := p.open(request.GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.mu.Unlock()
	batch := apply.Batch{Guard: func(ctx context.Context) string {
		if err := checkLocks(ctx, conn, state); err != nil {
			return err.Error()
		}
		return ""
	}}
	for i, unit := range request.GetUnits() {
		if unit.GetNative() == nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("unit %d is not a MongoDB operation: the provider runs no SQL", i))
		}
		next, err := executable(conn, state, unit)
		if err != nil {
			return nil, runtime.ErrorWithReason(codes.InvalidArgument, fmt.Sprintf("unit %d: %s", i, reasonOf(err)))
		}
		batch.Units = append(batch.Units, next)
	}
	if request.GetTransactionId() != "" {
		return &protocol.Execution{Outcome: protocol.Execution_NOT_APPLIED, Diagnostic: &protocol.ProviderDiagnostic{Reason: reasonInTransaction}}, nil
	}
	return apply.Execute(ctx, conn, batch), nil
}

// executable reads one native unit: a document operation of a migration
// file, or an operation a plan rendered.
func executable(conn *connect.Conn, state *runState, unit *protocol.Unit) (apply.Unit, error) {
	native := unit.GetNative()
	if native.GetKind() == docop.Kind {
		authored, err := docop.FromEnvelope(ProviderID, native)
		if err != nil {
			return apply.Unit{}, err
		}
		return apply.Unit{Step: documentStep{conn: conn, state: state, changeID: unit.GetChangeId(), native: native, operation: authored}}, nil
	}
	planned, err := operation(native)
	if err != nil {
		return apply.Unit{}, err
	}
	return apply.Unit{Operation: planned}, nil
}

// documentStep is one authored document operation of a migration file.
type documentStep struct {
	conn      *connect.Conn
	state     *runState
	changeID  string
	native    *protocol.Envelope
	operation docop.Operation
}

func (s documentStep) Describe() string {
	return fmt.Sprintf("%s of collection %q", s.operation.Op, s.operation.Collection)
}

func (s documentStep) Run(ctx context.Context) apply.Result {
	return runOperation(ctx, s.conn, s.state, s.changeID, s.native, s.operation)
}
