// Package apply executes a batch of units against a session and says what
// happened, under one outcome policy for every kind of unit. A unit is a
// planned MongoDB operation, which is one server command, or a step the
// caller runs itself, such as an authored document operation; nothing makes
// two units atomic. Before the first unit it refuses a server it must not
// change, a mongos or a product that only speaks the MongoDB protocol, and an
// operation the server's version or feature compatibility version cannot
// run. Before each command it checks the preconditions the plan carried; a
// collection UUID travels in the command itself, so the server checks it
// atomically. A unit proven to have changed nothing ends the batch with what
// was applied before it; a unit whose effect is not known ends it with an
// unknown outcome. Nothing is ever sent twice.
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

// Identifier says what server a session is connected to.
type Identifier interface {
	Identify(ctx context.Context) (connect.Identity, error)
}

// Server is the session Execute runs on.
type Server interface {
	Identifier
	CompatibilityVersion(ctx context.Context) (string, error)
	Namespace(ctx context.Context, name string) (connect.Namespace, bool, error)
	Index(ctx context.Context, collection, name string) (bson.Raw, bool, error)
	Dispatch(ctx context.Context, command bson.D) (bson.Raw, error)
}

// Effect is what one unit did.
type Effect int

const (
	// Applied means the server confirmed the unit.
	Applied Effect = iota + 1
	// NotApplied means the unit is proven to have changed nothing.
	NotApplied
	// Unknown means the unit may have changed something.
	Unknown
)

// Result is what one unit did: its effect, why it did not apply when it did
// not, and a summary of what it did when it did.
type Result struct {
	Effect  Effect
	Reason  string
	Message string
}

// Step is a unit the caller runs itself, such as an authored document
// operation.
type Step interface {
	// Describe names the step for a reason: the operation and its object,
	// never a value of its body.
	Describe() string
	// Run runs the step once.
	Run(ctx context.Context) Result
}

// Unit is one unit of a batch: a planned operation, or a step when Step is
// set.
type Unit struct {
	Operation model.Operation
	Step      Step
}

// Batch is what one Execute call runs.
type Batch struct {
	// Units run in order.
	Units []Unit
	// Guard, when set, runs before each unit and returns why the batch
	// stops before it, or "".
	Guard func(ctx context.Context) string
}

// Execute runs the units of batch in order and returns the outcome: APPLIED
// when every unit applied, NOT_APPLIED or PARTIAL when a unit is proven to
// have changed nothing, UNKNOWN when it may have changed something.
func Execute(ctx context.Context, server Server, batch Batch) *protocol.Execution {
	if reason := refuseServer(ctx, server, batch.Units); reason != "" {
		return stopped(0, reason)
	}
	var messages []string
	for i, unit := range batch.Units {
		if ctx.Err() != nil {
			return stopped(i, fmt.Sprintf("the call was canceled before %s was sent", unit.describe()))
		}
		if batch.Guard != nil {
			if reason := batch.Guard(ctx); reason != "" {
				return stopped(i, reason)
			}
		}
		result := unit.run(ctx, server)
		switch result.Effect {
		case Applied:
			if result.Message != "" {
				messages = append(messages, result.Message)
			}
		case Unknown:
			return &protocol.Execution{Outcome: protocol.Execution_UNKNOWN, AppliedCount: count(i), Diagnostic: diagnostic(result.Reason)}
		default:
			return stopped(i, result.Reason)
		}
	}
	return &protocol.Execution{Outcome: protocol.Execution_APPLIED, AppliedCount: count(len(batch.Units)), Message: summary(len(batch.Units), messages)}
}

// summary says what an applied batch did: the one unit's message, or how
// many units applied when any of them said what it did.
func summary(units int, messages []string) string {
	switch {
	case units == 1 && len(messages) == 1:
		return messages[0]
	case len(messages) == 0:
		return ""
	default:
		return fmt.Sprintf("%d units applied", units)
	}
}

func (u Unit) describe() string {
	if u.Step != nil {
		return u.Step.Describe()
	}
	return describe(u.Operation)
}

func (u Unit) run(ctx context.Context, server Server) Result {
	if u.Step != nil {
		return u.Step.Run(ctx)
	}
	return runOperation(ctx, server, u.Operation)
}

// runOperation checks the preconditions of a planned operation and sends its
// one command.
func runOperation(ctx context.Context, server Server, operation model.Operation) Result {
	notApplied := func(reason string) Result {
		return Result{Effect: NotApplied, Reason: describe(operation) + ": " + reason}
	}
	uuid, reason := precondition(ctx, server, operation)
	if reason != "" {
		return notApplied(reason)
	}
	reply, err := server.Dispatch(ctx, command(operation, uuid))
	var refused *connect.RefusedError
	switch {
	case errors.As(err, &refused):
		return notApplied(refusal(refused))
	case errors.Is(err, connect.ErrNotSent):
		return notApplied(connect.ErrNotSent.Error())
	case err != nil:
		return Result{Effect: Unknown, Reason: describe(operation) + ": " + connect.ErrOutcome.Error() + "; inspect the database before going on"}
	}
	if operation.Op == model.OpCreateIndex && created(reply) == 0 {
		return notApplied("the index already existed, so the command changed nothing; the plan read an older state")
	}
	return Result{Effect: Applied}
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

// Refusal returns why the provider must change nothing through server, or
// "": a mongos, a member of a shard's or the config servers' replica set, or
// a product that only speaks the MongoDB protocol. Every change the provider
// makes asks first, with commands any client may run, and a server it cannot
// identify is refused too.
func Refusal(ctx context.Context, server Identifier) string {
	_, reason := identify(ctx, server)
	return reason
}

func identify(ctx context.Context, server Identifier) (connect.Identity, string) {
	identity, err := server.Identify(ctx)
	switch {
	case err != nil:
		return identity, "the server could not be identified before the first command: " + cause(err)
	case identity.Router:
		return identity, "the session is connected to a mongos; the provider changes no sharded cluster"
	case identity.ShardMember:
		return identity, "the session is connected to a member of a shard or of the config servers; the provider changes no sharded cluster"
	case identity.FerretDB:
		return identity, "the server is FerretDB, which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only"
	case identity.Hosted != "":
		return identity, "the address names " + identity.Hosted + ", which implements the MongoDB protocol on another engine; the provider changes MongoDB servers only"
	}
	return identity, ""
}

// refuseServer returns why the batch must not run on server, or "": the
// refusal of every change, then the version checks the planned operations
// carry.
func refuseServer(ctx context.Context, server Server, units []Unit) string {
	identity, reason := identify(ctx, server)
	if reason != "" {
		return reason
	}
	for _, unit := range units {
		operation := unit.Operation
		if unit.Step != nil || operation.Expect.Server == "" {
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
