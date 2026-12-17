package backend

import (
	"context"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
)

// runs keeps what each open session holds beyond its connection: the
// transactions it began, the locks it took, and whether a lost lock fenced
// it. The zero value is ready to use.
type runs struct {
	mu     sync.Mutex
	states map[string]*runState
}

// runState is one session's state. Its mutex serializes the session's
// transactions, history writes, locks and executions.
type runState struct {
	mu           sync.Mutex
	transactions map[string]*transaction
	locks        map[string]*lockHandle
	// fenced is why the session runs nothing, writes no history and commits
	// nothing more: it lost a lock it held, or could not confirm it still
	// holds one. Empty while the session is not fenced.
	fenced string
	// closed is set when the session closes; a call that waited for the
	// state then finds the session gone.
	closed bool
}

// releaseTimeout bounds the release of a closing session's locks.
const releaseTimeout = 10 * time.Second

// get returns the state of session id, creating it on first use.
func (r *runs) get(id string) *runState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states = make(map[string]*runState)
	}
	state, ok := r.states[id]
	if !ok {
		state = &runState{transactions: make(map[string]*transaction), locks: make(map[string]*lockHandle)}
		r.states[id] = state
	}
	return state
}

// drop forgets state when it is still the state of session id, which
// closed while a call waited for it.
func (r *runs) drop(id string, state *runState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states[id] == state {
		delete(r.states, id)
	}
}

// close ends session id: it releases each lock the session holds, owner
// checked, and drops its transactions, which rolls them back since none
// wrote anything yet. A lock whose release fails stays held until an
// operator removes it, as docs/usage.md describes under "Recover a stale
// lock owner".
func (r *runs) close(ctx context.Context, id string, conn *connect.Conn) {
	r.mu.Lock()
	state, ok := r.states[id]
	delete(r.states, id)
	r.mu.Unlock()
	if !ok || conn == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.closed = true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	for _, handle := range state.locks {
		if handle.state == lockAcquired || handle.state == lockUncertain {
			_ = releaseOwned(ctx, conn, handle)
		}
	}
}

// open returns the connection and the locked state of session id. The
// caller unlocks the state.
func (p *Provider) open(id string) (*connect.Conn, *runState, error) {
	conn, err := p.session(id)
	if err != nil {
		return nil, nil, err
	}
	state := p.runs.get(id)
	state.mu.Lock()
	if _, err := p.session(id); err != nil || state.closed {
		state.mu.Unlock()
		p.runs.drop(id, state)
		return nil, nil, runtime.ErrorWithReason(codes.NotFound, "the session is not open")
	}
	return conn, state, nil
}
