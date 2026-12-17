package connect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"

	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
)

// Errors Dispatch returns besides a *RefusedError.
var (
	// ErrNotSent reports a command the driver never sent: no server was
	// selected for it.
	ErrNotSent = errors.New("the command was not sent: no MongoDB server was selected")
	// ErrOutcome reports a command that was sent and whose effect is not
	// known: the connection failed, the call was canceled or timed out, the
	// server was interrupted while it ran the command, or it ran the command
	// and could not satisfy the write concern.
	ErrOutcome = errors.New("the command was sent and its outcome is unknown")
)

// RefusedError reports a command the server answered with an error that
// proves it had no effect.
type RefusedError struct {
	// Code is the server's error code.
	Code int32
	// Name is the server's name for the code, such as NamespaceExists.
	Name string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("the MongoDB server refused the command (%s, %d)", e.Name, e.Code)
}

// undecidedCodes are the server error codes that do not prove a command had
// no effect: an interruption, a step-down, a shutdown or a time limit can
// stop a command after it changed something, and an index build the client
// stops waiting for may go on.
var undecidedCodes = []int32{
	6,     // HostUnreachable
	7,     // HostNotFound
	50,    // MaxTimeMSExpired
	89,    // NetworkTimeout
	91,    // ShutdownInProgress
	189,   // PrimarySteppedDown
	262,   // ExceededTimeLimit
	279,   // ClientDisconnect
	9001,  // SocketException
	11600, // InterruptedAtShutdown
	11601, // Interrupted
	11602, // InterruptedDueToReplStateChange
}

// Dispatch sends one command to the session's database on the primary, once.
// The driver retries no command RunCommand sends, and Open turns off its
// retry of a command an overloaded server refused, so a dispatched command is
// never sent again. It returns the server's reply, or ErrNotSent, a
// *RefusedError or ErrOutcome.
func (c *Conn) Dispatch(ctx context.Context, command bson.D) (bson.Raw, error) {
	reply, err := c.database.RunCommand(ctx, command, options.RunCmd().SetReadPreference(readpref.Primary())).Raw()
	if err == nil {
		return reply, nil
	}
	return nil, dispatchError(ctx, err)
}

// DispatchAdmin sends one command to the admin database on the primary,
// once, as Dispatch does. renameCollection runs there and names each
// collection with its database.
func (c *Conn) DispatchAdmin(ctx context.Context, command bson.D) (bson.Raw, error) {
	reply, err := c.client.Database("admin").RunCommand(ctx, command, options.RunCmd().SetReadPreference(readpref.Primary())).Raw()
	if err == nil {
		return reply, nil
	}
	return nil, dispatchError(ctx, err)
}

// DatabaseName returns the session's database.
func (c *Conn) DatabaseName() string { return c.Database }

func dispatchError(ctx context.Context, err error) error {
	var selection topology.ServerSelectionError
	if errors.As(err, &selection) || errors.Is(err, mongo.ErrClientDisconnected) {
		return ErrNotSent
	}
	var command mongo.CommandError
	if ctx.Err() == nil && errors.As(err, &command) && command.Code != 0 && len(command.Raw) != 0 &&
		!command.HasErrorLabel(driver.NetworkError) && !slices.Contains(undecidedCodes, command.Code) {
		return &RefusedError{Code: command.Code, Name: command.Name}
	}
	return ErrOutcome
}

// Identity is what the server says it is.
type Identity struct {
	// Version is buildInfo's version.
	Version string
	// Router reports a mongos: hello's msg is isdbgrid.
	Router bool
	// ShardMember reports a member of a shard's replica set or of the
	// config servers' replica set, a mongod started with --shardsvr or
	// --configsvr. hello says so with an isImplicitDefaultMajorityWC field,
	// which it writes for any client, authenticated or not, there and on no
	// other mongod: measured on 8.0.40 and 9.0.9 against a plain replica set
	// member and a standalone server.
	ShardMember bool
	// FerretDB reports a server whose buildInfo carries a ferretdb field.
	FerretDB bool
	// Hosted names a hosted service that implements the MongoDB protocol on
	// another engine, recognized by the suffix of the address's hosts as the
	// MongoDB drivers recognize it, or is empty.
	Hosted string
}

// hostedSuffixes are the host name suffixes of services that speak the
// MongoDB protocol over another engine, as the drivers' specification
// lists them.
//
// The host name is the only signal the provider reads for these services.
// Neither documents a hello or buildInfo field that names the product, and
// no test of this provider reaches either, so no check on a reply stands in
// for it. An address that reaches
// the service under another name, through an SSH tunnel, a private
// endpoint or a CNAME, passes this check, and docs/limitations.md says so.
var hostedSuffixes = []struct{ suffix, service string }{
	{".docdb.amazonaws.com", "Amazon DocumentDB"},
	{".docdb-elastic.amazonaws.com", "Amazon DocumentDB"},
	{".cosmos.azure.com", "Azure Cosmos DB"},
}

// Identify reads hello and buildInfo.
func (c *Conn) Identify(ctx context.Context) (Identity, error) {
	admin := c.client.Database("admin", options.Database().SetReadPreference(readpref.Primary()))
	hello, err := admin.RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Raw()
	if err != nil {
		return Identity{}, classify(ctx, err)
	}
	build, err := admin.RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Raw()
	if err != nil {
		return Identity{}, classify(ctx, err)
	}
	identity, err := ReadIdentity(hello, build, c.hosts)
	if err != nil {
		return Identity{}, ErrCommand
	}
	return identity, nil
}

// ReadIdentity reads what a server is from its hello and buildInfo replies
// and the hosts of the address it was reached at. A mongos answers hello with
// msg isdbgrid; a shard or config server member adds
// isImplicitDefaultMajorityWC to hello; FerretDB adds a field whose name
// starts with ferretdb to
// buildInfo; Amazon DocumentDB and Azure Cosmos DB are recognized by the
// suffix of a host name, compared without regard to case.
func ReadIdentity(hello, buildInfo bson.Raw, hosts []string) (Identity, error) {
	msg, _ := hello.Lookup("msg").StringValueOK()
	_, member := hello.Lookup("isImplicitDefaultMajorityWC").BooleanOK()
	identity := Identity{Router: msg == "isdbgrid", ShardMember: member}
	identity.Version, _ = buildInfo.Lookup("version").StringValueOK()
	elements, err := buildInfo.Elements()
	if err != nil {
		return Identity{}, err
	}
	for _, element := range elements {
		identity.FerretDB = identity.FerretDB || strings.HasPrefix(strings.ToLower(element.Key()), "ferretdb")
	}
	for _, host := range hosts {
		name, _, _ := strings.Cut(strings.ToLower(host), ":")
		for _, hosted := range hostedSuffixes {
			if strings.HasSuffix(name, hosted.suffix) {
				identity.Hosted = hosted.service
			}
		}
	}
	return identity, nil
}

// CompatibilityVersion reads the feature compatibility version.
func (c *Conn) CompatibilityVersion(ctx context.Context) (string, error) {
	admin := c.client.Database("admin", options.Database().SetReadPreference(readpref.Primary()))
	var reply struct {
		FCV struct {
			Version string `bson:"version"`
		} `bson:"featureCompatibilityVersion"`
	}
	command := bson.D{{Key: "getParameter", Value: 1}, {Key: "featureCompatibilityVersion", Value: 1}}
	if err := admin.RunCommand(ctx, command).Decode(&reply); err != nil {
		return "", classify(ctx, err)
	}
	return reply.FCV.Version, nil
}

// Namespace is what listCollections reports of one name.
type Namespace struct {
	// Type is collection, view or timeseries.
	Type string
	// UUID is a collection's UUID.
	UUID []byte
	// Options are the options listCollections reports.
	Options bson.Raw
}

// Namespace reads one name of the session's database, and reports whether
// it exists.
func (c *Conn) Namespace(ctx context.Context, name string) (Namespace, bool, error) {
	cursor, err := c.database.ListCollections(ctx, bson.D{{Key: "name", Value: name}})
	if err != nil {
		return Namespace{}, false, classify(ctx, err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()
	if !cursor.Next(ctx) {
		if err := cursor.Err(); err != nil {
			return Namespace{}, false, classify(ctx, err)
		}
		return Namespace{}, false, nil
	}
	info := cursor.Current
	namespace := Namespace{}
	namespace.Type, _ = info.Lookup("type").StringValueOK()
	namespace.Options, _ = info.Lookup("options").DocumentOK()
	if subtype, data, ok := info.Lookup("info", "uuid").BinaryOK(); ok && subtype == bson.TypeBinaryUUID {
		namespace.UUID = data
	}
	return namespace, true, nil
}

// Index reads one index of a collection by name, and reports whether it
// exists.
func (c *Conn) Index(ctx context.Context, collection, name string) (bson.Raw, bool, error) {
	cursor, err := c.database.Collection(collection).Indexes().List(ctx)
	if err != nil {
		if err = classify(ctx, err); errors.Is(err, inspect.ErrNamespaceNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()
	for cursor.Next(ctx) {
		if indexName, _ := cursor.Current.Lookup("name").StringValueOK(); indexName == name {
			return slices.Clone(cursor.Current), true, nil
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, false, classify(ctx, err)
	}
	return nil, false, nil
}
