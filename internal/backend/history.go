package backend

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/history"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// casAttempts bounds how often a mutation outside a transaction tries
// again when its update matched nothing and a read then found the swap
// would hold: another writer changed the revision in between and changed
// it back.
const casAttempts = 3

// Reasons a history call gives.
const (
	reasonAtlasHistory   = "the provider keeps native history only; it has no Atlas revision table"
	reasonHistorySchema  = "MongoDB has no schemas; a history is named by its table alone"
	reasonForeignHistory = "a collection named ptah.history exists and was not created by the provider"
	reasonNotPrepared    = "the history is not prepared; PrepareHistory creates it"
	reasonOtherTable     = "a transaction holds one history; it read another table"
	reasonNoTransaction  = "the transaction is not open"
	reasonHistoryLayout  = "the stored history is not in the provider's layout"
	reasonHistoryFull    = "the history holds the most revisions a read returns"
	reasonHistoryRace    = "other sessions kept changing the revision; nothing was written"
	reasonHistoryRefused = "the server refused the history write; nothing was written"
	reasonHistoryUnknown = "the history write has no confirmed outcome"
	reasonHistoryRead    = "the history could not be read"
)

// refuseScope returns why the provider refuses a history scope, or "".
func refuseScope(scope *protocol.HistoryScope) string {
	switch {
	case scope.GetFormat() != protocol.HistoryScope_NATIVE:
		return reasonAtlasHistory
	case scope.GetSchema() != "":
		return reasonHistorySchema
	default:
		return ""
	}
}

// ReadHistory returns the revisions of one history: the stored ones, or in
// a transaction the ones the transaction read with its own changes.
func (p *Provider) ReadHistory(ctx context.Context, request *protocol.ReadHistoryRequest) (*protocol.HistorySnapshot, error) {
	scope := request.GetScope()
	if reason := refuseScope(scope); reason != "" {
		return nil, runtime.ErrorWithReason(codes.FailedPrecondition, reason)
	}
	conn, state, err := p.open(scope.GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.mu.Unlock()
	var view *historyView
	if id := scope.GetTransactionId(); id != "" {
		tx, ok := activeTransaction(state, id)
		if !ok {
			return nil, runtime.ErrorWithReason(codes.FailedPrecondition, reasonNoTransaction)
		}
		if view, err = transactionView(ctx, conn, tx, scope.GetTable()); err != nil {
			return nil, historyError(ctx, err)
		}
	} else if view, err = readView(ctx, conn, scope.GetTable()); err != nil {
		return nil, historyError(ctx, err)
	}
	if len(view.revisions) > int(request.GetMaxRevisions()) {
		return nil, runtime.ErrorWithReason(codes.ResourceExhausted, "the history holds more revisions than the read allows")
	}
	snapshot := &protocol.HistorySnapshot{Scope: scope, Exists: view.exists, Complete: true}
	for _, revision := range view.revisions {
		snapshot.Revisions = append(snapshot.Revisions, proto.CloneOf(revision))
	}
	return snapshot, nil
}

// errOtherTable refuses a transaction's read of a second history table.
var errOtherTable = errors.New(reasonOtherTable)

func historyError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, connect.ErrForeignStorage):
		return runtime.ErrorWithReason(codes.FailedPrecondition, reasonForeignHistory)
	case errors.Is(err, errOtherTable):
		return runtime.ErrorWithReason(codes.FailedPrecondition, reasonOtherTable)
	case errors.Is(err, history.ErrLayout):
		return runtime.ErrorWithReason(codes.FailedPrecondition, reasonHistoryLayout)
	case errors.Is(err, connect.ErrReadUnauthorized):
		return runtime.ErrorWithReason(codes.PermissionDenied, connect.ErrReadUnauthorized.Error())
	default:
		return runtime.ErrorWithReason(codes.Unavailable, reasonHistoryRead)
	}
}

// readView reads the stored history of table. A missing collection or
// document is a history that does not exist.
func readView(ctx context.Context, conn *connect.Conn, table string) (*historyView, error) {
	exists, err := conn.StorageLayout(ctx, model.HistoryStorage)
	if err != nil || !exists {
		return &historyView{table: table}, err
	}
	doc, found, err := conn.ReadStored(ctx, model.HistoryStorage, table)
	if err != nil || !found {
		return &historyView{table: table}, err
	}
	store, err := history.Decode(doc)
	if err != nil {
		return nil, err
	}
	return &historyView{table: table, exists: true, version: store.Version, revisions: store.Revisions}, nil
}

// transactionView returns the history a transaction holds, reading it on
// the transaction's first access.
func transactionView(ctx context.Context, conn *connect.Conn, tx *transaction, table string) (*historyView, error) {
	if tx.store == nil {
		view, err := readView(ctx, conn, table)
		if err != nil {
			return nil, err
		}
		tx.store = view
	}
	if tx.store.table != table {
		return nil, errOtherTable
	}
	return tx.store, nil
}

// PrepareHistory creates the history collection when it is missing and
// the table's document when it is missing, and verifies what exists. It
// never changes a revision, and it refuses a server the provider changes
// nothing on before it sends a write.
func (p *Provider) PrepareHistory(ctx context.Context, request *protocol.PrepareHistoryRequest) (*protocol.HistoryResult, error) {
	scope := request.GetScope()
	result := func(outcome protocol.HistoryResult_Outcome, reason string) (*protocol.HistoryResult, error) {
		return &protocol.HistoryResult{Scope: scope, RequestId: request.GetRequestId(), Outcome: outcome, Message: reason}, nil
	}
	if reason := refuseScope(scope); reason != "" {
		return result(protocol.HistoryResult_REFUSED, reason)
	}
	conn, state, err := p.open(scope.GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.mu.Unlock()
	if reason := apply.Refusal(ctx, conn); reason != "" {
		return result(protocol.HistoryResult_REFUSED, reason)
	}
	if err := conn.PrepareStorage(ctx, model.HistoryStorage); err != nil {
		switch {
		case errors.Is(err, connect.ErrForeignStorage):
			return result(protocol.HistoryResult_REFUSED, reasonForeignHistory)
		case errors.Is(err, connect.ErrStorageUncertain):
			return result(protocol.HistoryResult_UNKNOWN, reasonHistoryUnknown)
		default:
			return result(protocol.HistoryResult_REFUSED, reasonHistoryRefused)
		}
	}
	if _, err := readView(ctx, conn, scope.GetTable()); err != nil {
		return result(protocol.HistoryResult_REFUSED, reasonHistoryLayout)
	}
	written := conn.InsertStored(ctx, model.HistoryStorage, history.Empty(scope.GetTable()))
	switch {
	case written.Effect == connect.Done, errors.Is(written.Err, connect.ErrDuplicateKey):
		return result(protocol.HistoryResult_APPLIED, "")
	case written.Effect == connect.Unchanged:
		return result(protocol.HistoryResult_REFUSED, reasonHistoryRefused)
	default:
		return result(protocol.HistoryResult_UNKNOWN, reasonHistoryUnknown)
	}
}

// MutateHistory applies one compare-and-swap to a revision. In a
// transaction it changes the transaction's copy, which its commit writes.
// Outside one it is one update of the history document that matches only
// while the swap holds, so writers of other revisions never make it fail.
// An update that matched nothing reads the history to say why.
func (p *Provider) MutateHistory(ctx context.Context, request *protocol.MutateHistoryRequest) (*protocol.HistoryResult, error) {
	scope := request.GetScope()
	result := func(outcome protocol.HistoryResult_Outcome, reason string) (*protocol.HistoryResult, error) {
		return &protocol.HistoryResult{Scope: scope, RequestId: request.GetRequestId(), Outcome: outcome, Message: reason}, nil
	}
	if reason := refuseScope(scope); reason != "" {
		return result(protocol.HistoryResult_REFUSED, reason)
	}
	conn, state, err := p.open(scope.GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.mu.Unlock()
	if id := scope.GetTransactionId(); id != "" {
		tx, ok := activeTransaction(state, id)
		if !ok {
			return result(protocol.HistoryResult_REFUSED, reasonNoTransaction)
		}
		if fenced := state.fence(); fenced != "" {
			return result(protocol.HistoryResult_REFUSED, "the session runs nothing more: "+fenced)
		}
		view, err := transactionView(ctx, conn, tx, scope.GetTable())
		if err != nil {
			return result(viewFailure(ctx, err))
		}
		if !view.exists {
			return result(protocol.HistoryResult_REFUSED, reasonNotPrepared)
		}
		revisions, err := history.Apply(view.revisions, request.GetExpected(), request.GetReplacement())
		if err != nil {
			return result(mutationFailure(err))
		}
		view.revisions, view.dirty = revisions, true
		return result(protocol.HistoryResult_APPLIED, "")
	}
	if err := checkLocks(ctx, conn, state); err != nil {
		return result(protocol.HistoryResult_REFUSED, err.Error())
	}
	filter, update := history.Mutation(scope.GetTable(), request.GetExpected(), request.GetReplacement())
	for range casAttempts {
		view, err := readView(ctx, conn, scope.GetTable())
		if err != nil {
			return result(viewFailure(ctx, err))
		}
		if !view.exists {
			return result(protocol.HistoryResult_REFUSED, reasonNotPrepared)
		}
		if _, err := history.Apply(view.revisions, request.GetExpected(), request.GetReplacement()); err != nil {
			return result(mutationFailure(err))
		}
		written := conn.UpdateStored(ctx, model.HistoryStorage, filter, update)
		switch {
		case written.Effect == connect.Done && written.Matched == 1:
			return result(protocol.HistoryResult_APPLIED, "")
		case written.Effect == connect.Unchanged:
			return result(protocol.HistoryResult_REFUSED, reasonHistoryRefused)
		case written.Effect == connect.Uncertain:
			return result(protocol.HistoryResult_UNKNOWN, reasonHistoryUnknown)
		}
	}
	return result(protocol.HistoryResult_CONFLICT, reasonHistoryRace)
}

// viewFailure is the outcome of a mutation whose read of the history
// failed: nothing was written.
func viewFailure(ctx context.Context, err error) (protocol.HistoryResult_Outcome, string) {
	switch {
	case errors.Is(err, connect.ErrForeignStorage):
		return protocol.HistoryResult_REFUSED, reasonForeignHistory
	case errors.Is(err, errOtherTable):
		return protocol.HistoryResult_REFUSED, reasonOtherTable
	case errors.Is(err, history.ErrLayout):
		return protocol.HistoryResult_REFUSED, reasonHistoryLayout
	case ctx.Err() != nil:
		return protocol.HistoryResult_REFUSED, "the call ended before the history was read; nothing was written"
	default:
		return protocol.HistoryResult_REFUSED, reasonHistoryRead + "; nothing was written"
	}
}

func mutationFailure(err error) (protocol.HistoryResult_Outcome, string) {
	if errors.Is(err, history.ErrFull) {
		return protocol.HistoryResult_REFUSED, reasonHistoryFull
	}
	return protocol.HistoryResult_CONFLICT, history.ErrConflict.Error()
}
