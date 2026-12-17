package backend

import (
	"context"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/history"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// transaction is one transaction ID of a session. A transaction holds the
// history document it read, at the version it read, and the changes it
// made; a commit replaces the document only while its version is still
// that one. It holds no unit: every unit of the provider runs outside a
// transaction.
type transaction struct {
	isolation protocol.TransactionIsolation
	// result is the stored outcome of a finished or fenced ID.
	result *protocol.TransactionResult
	store  *historyView
}

// historyView is the history document a transaction read.
type historyView struct {
	table   string
	exists  bool
	version int64
	// revisions are the stored revisions with the transaction's changes.
	revisions []*protocol.HistoryRevision
	dirty     bool
}

// Reasons a transaction result gives.
const (
	reasonCommitConflict = "another session changed the history while the transaction was open; nothing was written"
	reasonCommitRefused  = "the server refused the history write; nothing was written"
	reasonCommitUnknown  = "the history write has no confirmed outcome"
)

// BeginTransaction reserves the transaction ID. It opens no server
// transaction: what a transaction holds is history, read and written
// optimistically. Both isolation levels are kept: a commit that finds the
// history changed since the transaction read it writes nothing, which is
// serializable for everything the transaction can hold.
func (p *Provider) BeginTransaction(_ context.Context, request *protocol.BeginTransactionRequest) (*protocol.Transaction, error) {
	_, state, err := p.open(request.GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.mu.Unlock()
	if _, used := state.transactions[request.GetTransactionId()]; used {
		return nil, runtime.ErrorWithReason(codes.FailedPrecondition, "the transaction ID was used; a new transaction takes a new ID")
	}
	state.transactions[request.GetTransactionId()] = &transaction{isolation: request.GetIsolation()}
	return &protocol.Transaction{SessionId: request.GetSessionId(), Id: request.GetTransactionId(), Isolation: request.GetIsolation()}, nil
}

// FinishTransaction commits or rolls back. A repeated finish returns the
// stored result, and finishing an ID the session never began fences it.
func (p *Provider) FinishTransaction(ctx context.Context, request *protocol.FinishTransactionRequest) (*protocol.TransactionResult, error) {
	conn, state, err := p.open(request.GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.mu.Unlock()
	tx, known := state.transactions[request.GetTransactionId()]
	if !known {
		tx = &transaction{result: &protocol.TransactionResult{Outcome: protocol.TransactionResult_NOT_STARTED}}
		state.transactions[request.GetTransactionId()] = tx
	}
	if tx.result == nil {
		tx.result = finish(ctx, conn, state, tx, request.GetAction())
		tx.store = nil
	}
	return proto.CloneOf(tx.result), nil
}

func finish(ctx context.Context, conn *connect.Conn, state *runState, tx *transaction, action protocol.FinishTransactionRequest_Action) *protocol.TransactionResult {
	if action != protocol.FinishTransactionRequest_COMMIT {
		return &protocol.TransactionResult{Outcome: protocol.TransactionResult_ROLLED_BACK}
	}
	if tx.store == nil || !tx.store.dirty {
		return &protocol.TransactionResult{Outcome: protocol.TransactionResult_COMMITTED}
	}
	if err := checkLocks(ctx, conn, state); err != nil {
		return rolledBack(err.Error())
	}
	view := tx.store
	next := history.Store{Version: view.version + 1, Revisions: view.revisions}
	written := conn.ReplaceStored(ctx, model.HistoryStorage, bson.D{{Key: "_id", Value: view.table}, {Key: "version", Value: view.version}}, next.Document(view.table))
	switch {
	case written.Effect == connect.Done && written.Matched == 1:
		return &protocol.TransactionResult{Outcome: protocol.TransactionResult_COMMITTED}
	case written.Effect == connect.Done:
		result := rolledBack(reasonCommitConflict)
		result.Aborted = slices.Contains(provider.HostFeatures(ctx), provider.MigrationSplitFeature)
		return result
	case written.Effect == connect.Unchanged:
		return rolledBack(reasonCommitRefused)
	default:
		return &protocol.TransactionResult{Outcome: protocol.TransactionResult_UNKNOWN, Diagnostic: &protocol.ProviderDiagnostic{Reason: reasonCommitUnknown}}
	}
}

func rolledBack(reason string) *protocol.TransactionResult {
	return &protocol.TransactionResult{Outcome: protocol.TransactionResult_ROLLED_BACK, Diagnostic: &protocol.ProviderDiagnostic{Reason: reason}}
}

// activeTransaction returns the open transaction id of the session.
func activeTransaction(state *runState, id string) (*transaction, bool) {
	tx, ok := state.transactions[id]
	return tx, ok && tx.result == nil
}
