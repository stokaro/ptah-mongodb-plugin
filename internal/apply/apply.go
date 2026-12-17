// Package apply executes planned MongoDB operations against a session and
// says what happened. Each operation is one server command and nothing makes
// two of them atomic. Before the first command it refuses a server it must
// not change, a mongos or a product that only speaks the MongoDB protocol,
// and an operation the server's version or feature compatibility version
// cannot run. Before each command it checks the preconditions the plan
// carried; a collection UUID travels in the command itself, so the server
// checks it atomically. A command that is refused, or never sent, ends the
// batch with what was applied before it; a command whose effect is not known
// ends it with an unknown outcome. Nothing is ever sent twice.
package apply

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// Server is the session Execute runs on.
type Server interface {
	Identify(ctx context.Context) (connect.Identity, error)
	CompatibilityVersion(ctx context.Context) (string, error)
	Namespace(ctx context.Context, name string) (connect.Namespace, bool, error)
	Index(ctx context.Context, collection, name string) (bson.Raw, bool, error)
	Dispatch(ctx context.Context, command bson.D) (bson.Raw, error)
}

// Execute runs operations in order and returns the outcome.
func Execute(ctx context.Context, server Server, operations []model.Operation) *protocol.Execution {
	if reason := refuseServer(ctx, server, operations); reason != "" {
		return stopped(0, reason)
	}
	for i, operation := range operations {
		if ctx.Err() != nil {
			return stopped(i, fmt.Sprintf("the call was canceled before %s was sent", describe(operation)))
		}
		uuid, reason := precondition(ctx, server, operation)
		if reason != "" {
			return stopped(i, describe(operation)+": "+reason)
		}
		reply, err := server.Dispatch(ctx, command(operation, uuid))
		var refused *connect.RefusedError
		switch {
		case errors.As(err, &refused):
			return stopped(i, describe(operation)+": "+refusal(refused))
		case errors.Is(err, connect.ErrNotSent):
			return stopped(i, describe(operation)+": "+connect.ErrNotSent.Error())
		case err != nil:
			return &protocol.Execution{
				Outcome: protocol.Execution_UNKNOWN, AppliedCount: count(i),
				Diagnostic: diagnostic(describe(operation) + ": " + connect.ErrOutcome.Error() + "; inspect the database before going on"),
			}
		}
		if operation.Op == model.OpCreateIndex && created(reply) == 0 {
			return stopped(i, describe(operation)+": the index already existed, so the command changed nothing; the plan read an older state")
		}
	}
	return &protocol.Execution{Outcome: protocol.Execution_APPLIED, AppliedCount: count(len(operations))}
}

// stopped is the outcome of a batch that stopped before operation i with no
// effect of it: NOT_APPLIED, or PARTIAL after an applied prefix.
func stopped(i int, reason string) *protocol.Execution {
	outcome := protocol.Execution_NOT_APPLIED
	if i > 0 {
		outcome = protocol.Execution_PARTIAL
	}
	return &protocol.Execution{Outcome: outcome, AppliedCount: count(i), Diagnostic: diagnostic(reason)}
}

// maxReason is the length the SDK allows a reason.
const maxReason = 512

// diagnostic carries reason, cut at a character boundary to the length the
// SDK allows: a long collection name can make it longer.
func diagnostic(reason string) *protocol.ProviderDiagnostic {
	if len(reason) > maxReason {
		cut := maxReason - len("...")
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut] + "..."
	}
	return &protocol.ProviderDiagnostic{Reason: reason}
}

func count(n int) uint32 {
	return uint32(n) // #nosec G115 -- a batch holds fewer units than uint32 counts
}

// created returns how many indexes createIndexes reports it built.
func created(reply bson.Raw) int64 {
	before, _ := number(reply.Lookup("numIndexesBefore"))
	after, ok := number(reply.Lookup("numIndexesAfter"))
	if !ok {
		return 1
	}
	return after - before
}

func number(v bson.RawValue) (int64, bool) {
	switch v.Type {
	case bson.TypeInt32:
		return int64(v.Int32()), true
	case bson.TypeInt64:
		return v.Int64(), true
	default:
		return 0, false
	}
}

// describe names an operation for a reason: the command and the object, never
// a value of the body.
func describe(o model.Operation) string {
	switch o.Op.Kind() {
	case model.KindIndex:
		return fmt.Sprintf("%s of index %q on collection %q", o.Op, o.Index, o.Collection)
	case model.KindView:
		return fmt.Sprintf("%s of view %q", o.Op, o.Collection)
	default:
		return fmt.Sprintf("%s of collection %q", o.Op, o.Collection)
	}
}

// refusalReasons explain the server refusals a plan meets when the database
// changed since it was read, or when its documents break what the plan
// declares.
var refusalReasons = map[int32]string{
	26:  "the namespace does not exist",
	27:  "the index does not exist",
	48:  "a collection or view of that name exists",
	85:  "an index with the same key pattern exists under another name",
	86:  "an index of that name exists with another specification",
	166: "the namespace is a view",
	359: "documents share a key; the index stays prepared and refuses new duplicates until they are resolved",
	361: "the collection was dropped or replaced since the plan read it (CollectionUUIDMismatch); plan again",
}

func refusal(err *connect.RefusedError) string {
	name := err.Name
	if name == "" {
		name = "code"
	}
	text := "the server refused the command (" + name + ", " + strconv.Itoa(int(err.Code)) + ")"
	if reason, ok := refusalReasons[err.Code]; ok {
		text += ": " + reason
	}
	return text
}

// readFailures are the errors of a read whose text a reason may carry: the
// connection's own sentences and the context's. Any other text could quote
// an address or the driver's words.
var readFailures = []error{
	connect.ErrUnavailable, connect.ErrCommand, connect.ErrAuthentication, inspect.ErrUnauthorized,
	context.Canceled, context.DeadlineExceeded,
}

// cause says why a read failed, in words the provider wrote.
func cause(err error) string {
	for _, known := range readFailures {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "the read failed"
}

// refuseServer returns why the batch must not run on server, or "".
func refuseServer(ctx context.Context, server Server, operations []model.Operation) string {
	identity, err := server.Identify(ctx)
	if err != nil {
		return "the server could not be identified before the first command: " + cause(err)
	}
	switch {
	case identity.Router:
		return "the session is connected to a mongos; the provider changes no sharded cluster"
	case identity.FerretDB:
		return "the server is FerretDB, which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only"
	case identity.Hosted != "":
		return "the address names " + identity.Hosted + ", which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only"
	}
	for _, operation := range operations {
		if operation.Expect.Server == "" {
			continue
		}
		if !atLeast(identity.Version, operation.Expect.Server) {
			return fmt.Sprintf("%s needs MongoDB %s or later, and the server is %s", describe(operation), operation.Expect.Server, line(identity.Version))
		}
		fcv, err := server.CompatibilityVersion(ctx)
		if err != nil {
			return describe(operation) + " needs feature compatibility version " + operation.Expect.Server + ", which could not be read: " + cause(err)
		}
		if !atLeast(fcv, operation.Expect.Server) {
			return fmt.Sprintf("%s needs feature compatibility version %s, and the server's is %s", describe(operation), operation.Expect.Server, line(fcv))
		}
	}
	return ""
}

// atLeast reports whether version is at least the major.minor line.
func atLeast(version, minimum string) bool {
	have, ok := majorMinor(version)
	want, wanted := majorMinor(minimum)
	return ok && wanted && (have[0] > want[0] || have[0] == want[0] && have[1] >= want[1])
}

func majorMinor(version string) ([2]int, bool) {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return [2]int{}, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	return [2]int{major, minor}, err1 == nil && err2 == nil
}

// line is a version's major.minor, or "unknown".
func line(version string) string {
	parts, ok := majorMinor(version)
	if !ok {
		return "unknown"
	}
	return fmt.Sprintf("%d.%d", parts[0], parts[1])
}

// precondition checks what the plan expects of the database before an
// operation, and returns the collection UUID the command carries, or why the
// operation must not run.
func precondition(ctx context.Context, server Server, o model.Operation) ([]byte, string) {
	uuid := o.Expect.UUID
	if o.Expect.Fresh {
		// A time-series collection on 8.0 reports no UUID, and its bucket
		// collection's UUID does not match it (CollectionUUIDMismatch,
		// measured on 8.0.40), so an index of one the plan created is built
		// without the check; 9.0.9 reports and checks one.
		namespace, found, err := server.Namespace(ctx, o.Collection)
		switch {
		case err != nil:
			return nil, "the collection could not be read: " + cause(err)
		case !found || namespace.Type != "collection" && namespace.Type != "timeseries" || namespace.Type == "collection" && namespace.UUID == nil:
			return nil, "the collection the plan creates is not there"
		}
		uuid = namespace.UUID
	}
	if o.Expect.View != nil {
		namespace, found, err := server.Namespace(ctx, o.Collection)
		switch {
		case err != nil:
			return nil, "the view could not be read: " + cause(err)
		case !found || namespace.Type != "view":
			return nil, "the view is not there; the plan read an older state"
		case !model.SameDocument(definition(namespace.Options), o.Expect.View):
			return nil, "the view's definition changed since the plan read it; plan again"
		}
	}
	if o.Expect.Key != nil {
		spec, found, err := server.Index(ctx, o.Collection, o.Index)
		switch {
		case err != nil:
			return nil, "the index could not be read: " + cause(err)
		case !found:
			return nil, "the index is not there; the plan read an older state"
		case !sameKey(spec, o.Expect.Key):
			return nil, "the index's key pattern changed since the plan read it; plan again"
		}
	}
	return uuid, ""
}

// definition returns the viewOn and pipeline of view options, as the plan
// records them.
func definition(options bson.Raw) bson.Raw {
	raw, err := bson.Marshal(bson.D{{Key: "viewOn", Value: options.Lookup("viewOn")}, {Key: "pipeline", Value: options.Lookup("pipeline")}})
	if err != nil {
		return nil
	}
	return raw
}

// sameKey compares the key pattern of an index specification with an
// expected one by their projections, in which 1 and 1.0 are one key.
func sameKey(spec, key bson.Raw) bool {
	expected, err := bson.Marshal(bson.D{{Key: "key", Value: key}})
	if err != nil {
		return false
	}
	return model.SameDocument(model.Index{Spec: spec}.Project(nil).Doc.Lookup("key").Value,
		model.Index{Spec: expected}.Project(nil).Doc.Lookup("key").Value)
}

// command builds the one server command of an operation. collectionUUID
// makes the server refuse it, with CollectionUUIDMismatch, when the
// collection is not the one the plan read.
func command(o model.Operation, uuid []byte) bson.D {
	withUUID := func(d bson.D) bson.D {
		if uuid != nil {
			d = append(d, bson.E{Key: "collectionUUID", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: uuid}})
		}
		return d
	}
	switch o.Op {
	case model.OpCreateCollection, model.OpCreateView:
		return append(bson.D{{Key: "create", Value: o.Collection}}, fields(o.Body)...)
	case model.OpDropCollection:
		return withUUID(bson.D{{Key: "drop", Value: o.Collection}})
	case model.OpDropView:
		return bson.D{{Key: "drop", Value: o.Collection}}
	case model.OpModifyCollection:
		return withUUID(append(bson.D{{Key: "collMod", Value: o.Collection}}, fields(o.Body)...))
	case model.OpModifyView:
		return append(bson.D{{Key: "collMod", Value: o.Collection}}, fields(o.Body)...)
	case model.OpCreateIndex:
		return withUUID(bson.D{{Key: "createIndexes", Value: o.Collection}, {Key: "indexes", Value: bson.A{o.Body}}})
	case model.OpDropIndex:
		return withUUID(bson.D{{Key: "dropIndexes", Value: o.Collection}, {Key: "index", Value: o.Index}})
	default:
		index := append(bson.D{{Key: "name", Value: o.Index}}, fields(o.Body)...)
		return withUUID(bson.D{{Key: "collMod", Value: o.Collection}, {Key: "index", Value: index}})
	}
}

// fields returns the elements of a document, in order.
func fields(doc bson.Raw) bson.D {
	elements, err := doc.Elements()
	if err != nil {
		return nil
	}
	out := make(bson.D, 0, len(elements))
	for _, element := range elements {
		out = append(out, bson.E{Key: element.Key(), Value: element.Value()})
	}
	return out
}
