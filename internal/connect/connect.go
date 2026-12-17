// Package connect opens a MongoDB connection for a session with the
// official Go driver, reads what the server is, and serves inspection's read
// commands. It holds the only code that talks to the server.
//
// Errors carry fixed text and wrap one of this package's errors or the
// context's error; the driver's own text, which may name hosts, never
// reaches a caller.
package connect

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/auth"

	"github.com/stokaro/ptah-mongodb-plugin/internal/address"
	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
)

// Errors Open and the catalog commands return.
var (
	// ErrUnavailable reports a server that did not answer.
	ErrUnavailable = errors.New("the MongoDB server did not answer")
	// ErrAuthentication reports credentials the server refused.
	ErrAuthentication = errors.New("the MongoDB server refused the credentials")
	// ErrCommand reports a command the server refused for a reason other
	// than privilege.
	ErrCommand = errors.New("the MongoDB server refused a read command")
)

// Server error codes inspection tells apart.
const (
	codeUnauthorized         = 13
	codeAuthenticationFailed = 18
	codeNamespaceNotFound    = 26
)

// AppName is the application name the provider reports to the server when
// the address names none.
const AppName = "ptah-plugin-mongodb"

// openTimeout bounds connecting and the first commands of a session.
const openTimeout = 20 * time.Second

// ServerInfo is what a session learns about the server when it opens.
type ServerInfo struct {
	// Version is the server version buildInfo reports, such as "9.0.9".
	Version string
}

// Conn is an open connection to one target database.
type Conn struct {
	client   *mongo.Client
	database *mongo.Database
	Database string
	Info     ServerInfo
	// hosts are the hosts of the address, which identify a hosted service.
	hosts []string
}

// Open connects to target, reads the server's version, and returns the
// connection. Reads use the primary whatever the address says: inspection
// must see the catalog writes see.
func Open(ctx context.Context, target address.Target) (*Conn, error) {
	opts := options.Client().ApplyURI(target.URI)
	if err := opts.Validate(); err != nil {
		return nil, address.ErrInvalid
	}
	if opts.AppName == nil {
		opts.SetAppName(AppName)
	}
	// The driver resends a command an overloaded server refused; Dispatch
	// promises a command is sent once.
	opts.SetMaxAdaptiveRetries(0)
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, address.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	conn := &Conn{client: client, Database: target.Database, hosts: target.Hosts,
		database: client.Database(target.Database, options.Database().SetReadPreference(readpref.Primary()))}
	if conn.Info, err = readServerInfo(ctx, client); err != nil {
		_ = client.Disconnect(context.WithoutCancel(ctx))
		return nil, err
	}
	return conn, nil
}

// readServerInfo runs buildInfo, which every user may run, so a session
// opens only on a server that answers.
func readServerInfo(ctx context.Context, client *mongo.Client) (ServerInfo, error) {
	admin := client.Database("admin", options.Database().SetReadPreference(readpref.Primary()))
	var build struct {
		Version string `bson:"version"`
	}
	if err := admin.RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Decode(&build); err != nil {
		return ServerInfo{}, classify(ctx, err)
	}
	return ServerInfo{Version: build.Version}, nil
}

// Close disconnects. Closing a closed connection does nothing.
func (c *Conn) Close(ctx context.Context) error {
	if c == nil || c.client == nil {
		return nil
	}
	client := c.client
	c.client = nil
	if err := client.Disconnect(ctx); err != nil {
		return classify(ctx, err)
	}
	return nil
}

// ListCollections runs listCollections with nameOnly false, so each entry
// carries its type, options, info and UUID.
func (c *Conn) ListCollections(ctx context.Context, batchSize int32) (inspect.Cursor, error) {
	cursor, err := c.database.ListCollections(ctx, bson.D{}, options.ListCollections().SetNameOnly(false).SetBatchSize(batchSize))
	if err != nil {
		return nil, classify(ctx, err)
	}
	return &driverCursor{cursor: cursor, ctx: ctx}, nil
}

// ListIndexes runs listIndexes on one collection.
func (c *Conn) ListIndexes(ctx context.Context, collection string, batchSize int32) (inspect.Cursor, error) {
	cursor, err := c.database.Collection(collection).Indexes().List(ctx, options.ListIndexes().SetBatchSize(batchSize))
	if err != nil {
		return nil, classify(ctx, err)
	}
	return &driverCursor{cursor: cursor, ctx: ctx}, nil
}

// driverCursor adapts a driver cursor to inspect.Cursor, classifying its
// error as the commands' errors are.
type driverCursor struct {
	cursor *mongo.Cursor
	ctx    context.Context
}

func (d *driverCursor) Next(ctx context.Context) bool { return d.cursor.Next(ctx) }
func (d *driverCursor) Current() bson.Raw             { return d.cursor.Current }

func (d *driverCursor) Err() error {
	if err := d.cursor.Err(); err != nil {
		return classify(d.ctx, err)
	}
	return nil
}

func (d *driverCursor) Close(ctx context.Context) error {
	if err := d.cursor.Close(ctx); err != nil {
		return classify(ctx, err)
	}
	return nil
}

// classify maps a driver error to one of the errors this package and
// package inspect define, or to the context's error when the context ended.
func classify(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var authErr *auth.Error
	var serverErr mongo.ServerError
	switch {
	case errors.As(err, &authErr):
		return ErrAuthentication
	case errors.As(err, &serverErr) && serverErr.HasErrorCode(codeAuthenticationFailed):
		return ErrAuthentication
	case errors.As(err, &serverErr) && serverErr.HasErrorCode(codeUnauthorized):
		return inspect.ErrUnauthorized
	case errors.As(err, &serverErr) && serverErr.HasErrorCode(codeNamespaceNotFound):
		return inspect.ErrNamespaceNotFound
	case errors.As(err, &serverErr):
		return ErrCommand
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return err
	default:
		return ErrUnavailable
	}
}
