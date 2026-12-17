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
	// DispatchAdmin sends a command that runs against the admin database,
	// once, as Dispatch does.
	DispatchAdmin(ctx context.Context, command bson.D) (bson.Raw, error)
	// DatabaseName returns the session's database, which a command run
	// against the admin database names.
	DatabaseName() string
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
	dispatch := server.Dispatch
	if operation.Op == model.OpRenameCollection {
		dispatch = server.DispatchAdmin
	}
	reply, err := dispatch(ctx, command(operation, uuid, server.DatabaseName()))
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
	case model.KindCollection:
		if o.Op == model.OpRenameCollection {
			return fmt.Sprintf("%s of collection %q to %q", o.Op, o.Collection, o.To)
		}
		fallthrough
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
	// A unique index built over documents that share its key (8.0.40,
	// 9.0.9). In a replacement the drop before it applied, so the
	// collection has no index of the name until the plan runs again.
	11000: "documents share the index's key, so it is not built; resolve them and plan again",
	359:   "documents share a key; the index stays prepared and refuses new duplicates until they are resolved",
	361:   "the collection was dropped or replaced since the plan read it (CollectionUUIDMismatch); plan again",
	// The 9.0 constraint level refuses a collection with a document its
	// validator refuses (9.0.9; the server's text names the document).
	12370902: "documents do not satisfy the validator; the collection stays at the strict level, prepared, with the validator the plan set, until they are corrected",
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
			return fmt.Sprintf("%s is unavailable on this server: it needs MongoDB %s or later, and the server is %s",
				describe(operation), operation.Expect.Server, line(identity.Version))
		}
		fcv, err := server.CompatibilityVersion(ctx)
		if err != nil {
			return describe(operation) + " needs feature compatibility version " + operation.Expect.Server + ", which could not be read: " + cause(err)
		}
		if !atLeast(fcv, operation.Expect.Server) {
			return fmt.Sprintf("%s is unavailable at this server's feature compatibility version: it needs %s, and the server's is %s",
				describe(operation), operation.Expect.Server, line(fcv))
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

// precondition checks what an operation expects of the database before it
// runs, and returns the collection UUID the command carries, or why the
// operation must not run. Every operation but a creation reads its object
// first: a view's definition, or the collection an operation acts on, its
// options and the index it drops or changes. The command carries the UUID
// the plan read when it has one, so the server refuses a collection
// replaced since, and the UUID Execute read otherwise, so the server
// refuses one replaced between the read and the command.
func precondition(ctx context.Context, server Server, o model.Operation) ([]byte, string) {
	switch {
	case o.Op.Kind() == model.KindView:
		return nil, viewPrecondition(ctx, server, o)
	case o.Op == model.OpCreateCollection:
		return nil, ""
	}
	// A time-series collection on 8.0 reports no UUID, and its bucket
	// collection's UUID does not match it (CollectionUUIDMismatch, measured
	// on 8.0.40), so an operation on one is sent without the check; 9.0.9
	// reports and checks one.
	namespace, found, err := server.Namespace(ctx, o.Collection)
	switch {
	case err != nil:
		return nil, "the collection could not be read: " + cause(err)
	case !found || namespace.Type != "collection" && namespace.Type != "timeseries":
		return nil, "the collection is not there" + elsewhere
	case namespace.Type == "collection" && namespace.UUID == nil:
		return nil, "the server reports no UUID for the collection, so the command cannot name the collection the operation checked"
	}
	uuid := o.Expect.UUID
	if uuid == nil {
		uuid = namespace.UUID
	}
	if o.Expect.Options != nil {
		expected, held := model.Collection{Options: o.Expect.Options}, model.Collection{Options: namespace.Options}
		if fields := model.DifferingFields(expected.Project(), held.Project()); len(fields) != 0 {
			return nil, differs("the collection", fields)
		}
	}
	if o.Expect.Index != nil {
		if reason := indexPrecondition(ctx, server, o, model.Collection{Options: namespace.Options}.Collation()); reason != "" {
			return nil, reason
		}
	}
	if o.Op == model.OpRenameCollection {
		return uuid, renamePrecondition(ctx, server, o, namespace)
	}
	return uuid, ""
}

// renamePrecondition checks what a rename needs beyond its collection: a
// collection the provider renames, not a time-series one, and a new name
// nothing holds. The server refuses a new name that is taken between the
// check and the command (NamespaceExists, 48), since the command never
// drops a target; the check names the cause first.
func renamePrecondition(ctx context.Context, server Server, o model.Operation, namespace connect.Namespace) string {
	if namespace.Type != "collection" {
		return "the collection is a time-series collection, which the provider does not rename"
	}
	_, taken, err := server.Namespace(ctx, o.To)
	switch {
	case err != nil:
		return "the new name could not be read: " + cause(err)
	case taken:
		return "a collection or view holds the new name" + elsewhere
	}
	return ""
}

// elsewhere ends the reason an object an operation expects is missing or
// differs: the plan, or the migration file, was made for another state.
const elsewhere = "; the database is not in the state the plan or the migration was made for"

// differs says which fields of an object differ from what an operation
// expects, by name: a reason never quotes a value.
func differs(object string, fields []string) string {
	return object + " differs from what the operation expects in " + strings.Join(fields, ", ") + elsewhere
}

// viewPrecondition checks the definition a change or drop of a view
// expects.
func viewPrecondition(ctx context.Context, server Server, o model.Operation) string {
	if o.Expect.View == nil {
		return ""
	}
	namespace, found, err := server.Namespace(ctx, o.Collection)
	switch {
	case err != nil:
		return "the view could not be read: " + cause(err)
	case !found || namespace.Type != "view":
		return "the view is not there" + elsewhere
	}
	if fields := model.DifferingFields(o.Expect.View, definition(namespace.Options)); len(fields) != 0 {
		return differs("the view", fields)
	}
	return ""
}

// indexPrecondition checks the specification a change or drop of an index
// expects. The expected specification may leave out the collation the
// index inherits from its collection, which the server writes into the
// specification it reports.
func indexPrecondition(ctx context.Context, server Server, o model.Operation, inherited bson.Raw) string {
	spec, found, err := server.Index(ctx, o.Collection, o.Index)
	switch {
	case err != nil:
		return "the index could not be read: " + cause(err)
	case !found:
		return "the index is not there" + elsewhere
	}
	expected, held := model.Index{Spec: o.Expect.Index}.Project(inherited), model.Index{Spec: spec}.Project(nil)
	if fields := model.DifferingFields(expected.Doc, held.Doc); len(fields) != 0 {
		return differs("the index", fields)
	}
	return ""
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

// command builds the one server command of an operation. collectionUUID
// makes the server refuse it, with CollectionUUIDMismatch, when the
// collection is not the one the plan read. A rename names both
// collections in database, the session's, and never drops a collection the
// new name holds: the server refuses the rename instead (NamespaceExists).
func command(o model.Operation, uuid []byte, database string) bson.D {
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
	case model.OpRenameCollection:
		return withUUID(bson.D{{Key: "renameCollection", Value: database + "." + o.Collection}, {Key: "to", Value: database + "." + o.To}, {Key: "dropTarget", Value: false}})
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
