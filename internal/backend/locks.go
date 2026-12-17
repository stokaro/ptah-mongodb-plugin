package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/buildversion"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// lockState is where one lock ID of a session stands. A lock ID is used
// once: whatever its first call did, a later TryLock of it acquires nothing.
type lockState int

const (
	// lockAcquired: the session's TryLock inserted the lock document.
	lockAcquired lockState = iota + 1
	// lockBusy: another owner held the lock.
	lockBusy
	// lockUncertain: the TryLock has no confirmed outcome; the document may
	// hold the handle's token.
	lockUncertain
	// lockReleased: the session deleted its lock document.
	lockReleased
	// lockLost: the lock document is gone or names another owner.
	lockLost
	// lockFenced: the ID was released or checked before any acquisition.
	lockFenced
)

// lockHandle is one lock ID of a session.
type lockHandle struct {
	name  string
	token string
	state lockState
}

// Reasons a lock receipt gives.
const (
	reasonLockHeld      = "another owner holds the lock, and the provider never takes it over; once that owner no longer runs, an operator deletes the lock document by its _id and owner in ptah.locks"
	reasonLockLost      = "the lock document is gone or names another owner"
	reasonLockUnknownID = "the session never acquired the lock with this ID"
	reasonLockUsed      = "the lock ID was used; a new attempt takes a new ID"
	reasonLockUncertain = "the lock store did not answer, so ownership is not confirmed"
	reasonLockStorage   = "a collection named ptah.locks exists and was not created by the provider"
	reasonLockRefused   = "the server refused the write to the lock store"
)

// TryLock inserts the lock document, which names the handle's owner token
// and the process that holds it. The insertion succeeds only when no
// document of the lock's name exists, so of two sessions that ask at once,
// one acquires and the other finds the lock BUSY. A server the provider
// changes nothing on is refused before anything is written. The document never
// expires: a lock is given back by ReleaseLock, by closing the session, or
// by an operator.
func (p *Provider) TryLock(ctx context.Context, request *protocol.LockRequest) (*protocol.LockResult, error) {
	conn, state, err := p.openLocks(request.GetScope().GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.lockMu.Unlock()
	scope := request.GetScope()
	if _, used := state.locks[scope.GetLockId()]; used {
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, reasonLockUsed), nil
	}
	if reason := apply.Refusal(ctx, conn); reason != "" {
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, reason), nil
	}
	handle := &lockHandle{name: scope.GetName(), token: rand.Text(), state: lockUncertain}
	state.locks[scope.GetLockId()] = handle
	if err := conn.PrepareStorage(ctx, model.LockStorage); err != nil {
		handle.state = lockFenced
		if errors.Is(err, connect.ErrForeignStorage) {
			return lockResult(request, protocol.LockResult_NOT_ACQUIRED, reasonLockStorage), nil
		}
		return lockResult(request, protocol.LockResult_UNKNOWN, reasonLockUncertain), nil
	}
	written := conn.InsertStored(ctx, model.LockStorage, lockDocument(scope.GetName(), handle.token))
	switch {
	case written.Effect == connect.Done:
		handle.state = lockAcquired
		return lockResult(request, protocol.LockResult_ACQUIRED, ""), nil
	case written.Effect == connect.Unchanged && errors.Is(written.Err, connect.ErrDuplicateKey):
		handle.state = lockBusy
		return lockResult(request, protocol.LockResult_BUSY, reasonLockHeld), nil
	case written.Effect == connect.Unchanged:
		handle.state = lockFenced
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, reasonLockRefused), nil
	default:
		return lockResult(request, protocol.LockResult_UNKNOWN, reasonLockUncertain), nil
	}
}

// lockDocument is the document that holds a lock: its name, the owner token
// only its session knows, when it was taken, and the process that took it,
// which an operator reads to decide whether the owner still runs.
func lockDocument(name, token string) bson.D {
	host, _ := os.Hostname()
	return bson.D{
		{Key: "_id", Value: name},
		{Key: "owner", Value: token},
		{Key: "acquiredAt", Value: bson.NewDateTimeFromTime(time.Now())},
		{Key: "holder", Value: bson.D{
			{Key: "host", Value: host},
			{Key: "pid", Value: int64(os.Getpid())},
			{Key: "provider", Value: ProviderID},
			{Key: "version", Value: buildversion.Version()},
		}},
	}
}

// CheckLock reads the lock document and confirms that it still names the
// handle's token. A document that is gone or names another owner is LOST,
// and a read that fails is UNKNOWN; either fences the session.
func (p *Provider) CheckLock(ctx context.Context, request *protocol.LockRequest) (*protocol.LockResult, error) {
	conn, state, err := p.openLocks(request.GetScope().GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.lockMu.Unlock()
	handle, known := state.locks[request.GetScope().GetLockId()]
	if !known {
		state.locks[request.GetScope().GetLockId()] = &lockHandle{name: request.GetScope().GetName(), state: lockFenced}
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, reasonLockUnknownID), nil
	}
	switch handle.state {
	case lockAcquired, lockUncertain:
	case lockReleased:
		return lockResult(request, protocol.LockResult_RELEASED, "the session released the lock"), nil
	case lockLost:
		return lockResult(request, protocol.LockResult_LOST, reasonLockLost), nil
	default:
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, reasonLockUnknownID), nil
	}
	owned, err := owns(ctx, conn, handle)
	switch {
	case err != nil:
		if handle.state == lockAcquired {
			state.fenced = reasonLockUncertain
		}
		return lockResult(request, protocol.LockResult_UNKNOWN, reasonLockUncertain), nil
	case owned:
		handle.state = lockAcquired
		return lockResult(request, protocol.LockResult_ACQUIRED, ""), nil
	case handle.state == lockUncertain:
		handle.state = lockFenced
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, reasonLockUnknownID), nil
	default:
		handle.state = lockLost
		state.fenced = reasonLockLost
		return lockResult(request, protocol.LockResult_LOST, reasonLockLost), nil
	}
}

// owns reports whether the lock document of handle's name holds its token.
func owns(ctx context.Context, conn *connect.Conn, handle *lockHandle) (bool, error) {
	doc, found, err := conn.ReadStored(ctx, model.LockStorage, handle.name)
	if err != nil {
		return false, err
	}
	owner, _ := doc.Lookup("owner").StringValueOK()
	return found && owner == handle.token, nil
}

// ReleaseLock deletes the lock document only while it holds the handle's
// token, so a session never removes a lock another owner took after an
// operator removed its own. Releasing an ID the session never used fences
// it against a late acquisition.
func (p *Provider) ReleaseLock(ctx context.Context, request *protocol.LockRequest) (*protocol.LockResult, error) {
	conn, state, err := p.openLocks(request.GetScope().GetSessionId())
	if err != nil {
		return nil, err
	}
	defer state.lockMu.Unlock()
	handle, known := state.locks[request.GetScope().GetLockId()]
	if !known {
		state.locks[request.GetScope().GetLockId()] = &lockHandle{name: request.GetScope().GetName(), state: lockFenced}
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, ""), nil
	}
	switch handle.state {
	case lockAcquired, lockUncertain:
	case lockReleased:
		return lockResult(request, protocol.LockResult_RELEASED, ""), nil
	case lockLost:
		return lockResult(request, protocol.LockResult_LOST, reasonLockLost), nil
	default:
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, ""), nil
	}
	released := releaseOwned(ctx, conn, handle)
	switch {
	case released.Effect != connect.Done:
		return lockResult(request, protocol.LockResult_UNKNOWN, reasonLockUncertain), nil
	case released.Deleted == 1:
		handle.state = lockReleased
		return lockResult(request, protocol.LockResult_RELEASED, ""), nil
	case handle.state == lockUncertain:
		handle.state = lockFenced
		return lockResult(request, protocol.LockResult_NOT_ACQUIRED, ""), nil
	default:
		handle.state = lockLost
		state.fenced = reasonLockLost
		return lockResult(request, protocol.LockResult_LOST, reasonLockLost), nil
	}
}

// releaseOwned deletes the lock document of handle while it holds the
// handle's token.
func releaseOwned(ctx context.Context, conn *connect.Conn, handle *lockHandle) connect.Written {
	return conn.DeleteStored(ctx, model.LockStorage, bson.D{{Key: "_id", Value: handle.name}, {Key: "owner", Value: handle.token}})
}

func lockResult(request *protocol.LockRequest, outcome protocol.LockResult_Outcome, reason string) *protocol.LockResult {
	result := &protocol.LockResult{Scope: request.GetScope(), RequestId: request.GetRequestId(), Outcome: outcome}
	if reason != "" {
		result.Diagnostic = &protocol.ProviderDiagnostic{Reason: reason}
	}
	return result
}

// errFenced is returned by checkLocks for a session that runs nothing more.
type errFenced struct{ reason string }

func (e *errFenced) Error() string { return e.reason }

// checkLocks confirms that the session still holds every lock it acquired,
// before it executes a unit, writes history or commits. A lock that is gone
// or names another owner, or a read that fails, fences the session.
func checkLocks(ctx context.Context, conn *connect.Conn, state *runState) error {
	state.lockMu.Lock()
	defer state.lockMu.Unlock()
	if state.fenced != "" {
		return &errFenced{reason: "the session runs nothing more: " + state.fenced}
	}
	for _, handle := range state.locks {
		if handle.state != lockAcquired {
			continue
		}
		owned, err := owns(ctx, conn, handle)
		switch {
		case err != nil:
			state.fenced = reasonLockUncertain
			return &errFenced{reason: "the session runs nothing more: " + reasonLockUncertain}
		case !owned:
			handle.state = lockLost
			state.fenced = reasonLockLost
			return &errFenced{reason: "the session lost its migration lock: " + reasonLockLost}
		}
	}
	return nil
}
