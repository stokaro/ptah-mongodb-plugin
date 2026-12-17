package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"

	"google.golang.org/grpc/codes"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/address"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// Provider implements the provider's services. Its zero value is not
// usable; New returns one.
type Provider struct {
	mu       sync.Mutex
	sessions map[string]*connect.Conn
	runs     runs
}

// New returns a provider with no open session.
func New() *Provider {
	return &Provider{sessions: make(map[string]*connect.Conn)}
}

// Open parses the address with the driver's parser, connects, and opens a
// session on the database the URI path names. No reason it returns quotes
// the address.
func (p *Provider) Open(ctx context.Context, request *protocol.OpenRequest) (*protocol.Session, error) {
	if request.GetEngine() != model.Engine {
		return nil, runtime.ErrorWithReason(codes.InvalidArgument, "the provider serves the mongodb engine alone")
	}
	target, err := address.Parse(request.GetAddress())
	if err != nil {
		return nil, addressError(err)
	}
	conn, err := connect.Open(ctx, target)
	if err != nil {
		return nil, serverError(ctx, err)
	}
	session := &protocol.Session{
		Id:            rand.Text(),
		Engine:        model.Engine,
		Database:      target.Database,
		ServerVersion: conn.Info.Version,
		Identifiers:   identifierRules(),
		Features:      targetFeatures(ctx),
	}
	// A host that did not list the database context feature refuses a
	// session that carries one.
	if slices.Contains(provider.HostFeatures(ctx), provider.DatabaseContextFeature) {
		session.Context = databaseContext(target.Database)
	}
	p.mu.Lock()
	p.sessions[session.GetId()] = conn
	p.mu.Unlock()
	return session, nil
}

// Close closes a session. Closing a session that is not open does nothing.
func (p *Provider) Close(ctx context.Context, request *protocol.CloseRequest) error {
	p.mu.Lock()
	conn := p.sessions[request.GetSessionId()]
	delete(p.sessions, request.GetSessionId())
	p.mu.Unlock()
	p.runs.close(ctx, request.GetSessionId(), conn)
	if err := conn.Close(ctx); err != nil {
		return serverError(ctx, err)
	}
	return nil
}

func (p *Provider) session(id string) (*connect.Conn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	conn, ok := p.sessions[id]
	if !ok {
		return nil, runtime.ErrorWithReason(codes.NotFound, "the session is not open")
	}
	return conn, nil
}

func addressError(err error) error {
	if errors.Is(err, address.ErrResolve) {
		return runtime.ErrorWithReason(codes.Unavailable, address.ErrResolve.Error())
	}
	return runtime.ErrorWithReason(codes.InvalidArgument, err.Error())
}

// serverError maps an error of package connect or inspect to a status with
// a reason this package writes.
func serverError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// The provider's own bound ended, not the caller's: the server is
		// unavailable. codes.DeadlineExceeded would read as the caller's
		// deadline and lose the reason.
		return runtime.ErrorWithReason(codes.Unavailable, "the MongoDB server did not answer in time")
	case errors.Is(err, connect.ErrAuthentication):
		return runtime.ErrorWithReason(codes.Unauthenticated, connect.ErrAuthentication.Error())
	case errors.Is(err, connect.ErrUnavailable):
		return runtime.ErrorWithReason(codes.Unavailable, connect.ErrUnavailable.Error())
	case errors.Is(err, address.ErrInvalid):
		return runtime.ErrorWithReason(codes.InvalidArgument, address.ErrInvalid.Error())
	case errors.Is(err, inspect.ErrUnauthorized):
		return runtime.ErrorWithReason(codes.PermissionDenied, inspect.ErrUnauthorized.Error())
	case errors.Is(err, inspect.ErrChanged):
		return runtime.ErrorWithReason(codes.Aborted, inspect.ErrChanged.Error())
	case errors.Is(err, inspect.ErrTooMany):
		return runtime.ErrorWithReason(codes.ResourceExhausted, inspect.ErrTooMany.Error())
	case errors.Is(err, inspect.ErrUnexpected):
		return runtime.ErrorWithReason(codes.Internal, inspect.ErrUnexpected.Error())
	default:
		return runtime.ErrorWithReason(codes.FailedPrecondition, connect.ErrCommand.Error())
	}
}
