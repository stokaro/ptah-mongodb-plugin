package model

import (
	"bytes"
	"fmt"
	"math"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// Op names one typed operation. The vocabulary is closed: every operation
// maps to one fixed MongoDB command, and a payload cannot carry a command of
// its own.
type Op string

// The operations, by the kind of object they act on.
const (
	OpCreateCollection Op = "createCollection"
	OpDropCollection   Op = "dropCollection"
	OpModifyCollection Op = "modifyCollection"
	OpRenameCollection Op = "renameCollection"
	OpCreateIndex      Op = "createIndex"
	OpDropIndex        Op = "dropIndex"
	OpModifyIndex      Op = "modifyIndex"
	OpCreateView       Op = "createView"
	OpModifyView       Op = "modifyView"
	OpDropView         Op = "dropView"
)

// opKinds is the object kind each operation acts on.
var opKinds = map[Op]string{
	OpCreateCollection: KindCollection, OpDropCollection: KindCollection, OpModifyCollection: KindCollection, OpRenameCollection: KindCollection,
	OpCreateIndex: KindIndex, OpDropIndex: KindIndex, OpModifyIndex: KindIndex,
	OpCreateView: KindView, OpModifyView: KindView, OpDropView: KindView,
}

// Kind returns the object kind the operation acts on, or "" for an unknown
// operation.
func (o Op) Kind() string { return opKinds[o] }

// collectionSettings are the fields a collMod of a collection may set.
var collectionSettings = []string{
	"validator", "validationLevel", "validationAction", "prepareConstraintValidationLevel", "changeStreamPreAndPostImages",
	"cappedSize", "cappedMax",
}

// indexSettings are the fields a collMod of an index may set.
var indexSettings = []string{"expireAfterSeconds", "hidden", "prepareUnique", "unique"}

// ServerLine is the release line an operation that needs 9.0 names: the
// constraint validation level and the errorAndLog action. MongoDB 8.0.40
// refuses both values (BadValue) and the prepareConstraintValidationLevel
// field (IDLUnknownField); 9.0.9 accepts them.
const ServerLine = "9.0"

// Operation is one typed operation on one object, with the preconditions
// Execute checks before it dispatches the operation's command.
type Operation struct {
	Op Op
	// Collection names the collection or the view the operation acts on.
	// A rename acts on the collection it renames.
	Collection string
	// To is the name a rename gives the collection, in the same database.
	// No other operation has one.
	To string
	// Index names the index of an index operation.
	Index string
	// Body is what the command takes: a createCollection options document, a
	// createIndexes specification, the fields a collMod sets, or a view's
	// {viewOn, pipeline, collation}. Drops have none.
	Body bson.Raw
	// Was holds, for a modify operation, the observed value of each field
	// Body sets that was set: the evidence its effect is classified from.
	Was bson.Raw
	// Gap marks the collMod that lowers the constraint validation level to
	// strict as one stage of a plan that restores it, so that the validator
	// can change. Enforcement is weaker until the last stage.
	Gap bool
	// Rebuild marks the dropIndex of a replacement, whose next step creates
	// the index again under its name: the collection has neither index
	// until the build ends.
	Rebuild bool
	// Expect is what the target must still be when the operation runs.
	Expect Expectation
}

// Expectation is an operation's precondition. Execute checks it before it
// dispatches the operation and refuses the operation when it no longer holds.
//
// An operation states the definition it expects by name: the options of the
// collection it drops or changes, the specification of the index it drops
// or changes, the definition of the view it changes or drops. An operation
// that acts on an existing collection, every one but a creation and the
// operations on a view, also needs the collection to be there; Execute
// reads it first, and the command carries its UUID. Absence, which a
// creation expects, is the server's own check: it refuses a namespace or an
// index of a name it holds.
//
// The UUID binds an operation to the collection the plan read, one
// incarnation in one database. A plan applied to the database it read keeps
// it; a migration file applies to any database at its version, so it holds
// none (see Operation.Portable).
type Expectation struct {
	// UUID is the collection's UUID when the plan was made. The command
	// carries it as collectionUUID, so the server checks it atomically.
	// Without it the command carries the UUID Execute read.
	UUID []byte
	// Options are the options the collection holds before the operation,
	// as listCollections reports them. Execute compares their projection
	// with the server's before a drop or a collMod of the collection.
	Options bson.Raw
	// View is the {viewOn, pipeline} a view must have before it is changed
	// or dropped. A view has no UUID, so Execute reads it first.
	View bson.Raw
	// Index is the specification the named index holds before it is
	// changed or dropped, as listIndexes reports it. Execute compares its
	// projection with the server's, under the collation the index inherits
	// from its collection when it names none.
	Index bson.Raw
	// Server is the release line the server and its feature compatibility
	// version must reach, or empty.
	Server string
}

// Portable returns the operation as a migration file holds it: without the
// collection UUID, which names one incarnation of a collection in the
// database a plan read. What the operation expects by name, the options,
// specification or definition before it runs, stays, so the file applies
// to any database at the version it was generated at, and Execute refuses
// it on a database that differs.
func (o Operation) Portable() Operation {
	o.Expect.UUID = nil
	return o
}

// Payload encodes the operation.
func (o Operation) Payload() ([]byte, error) {
	d := bson.D{{Key: "op", Value: string(o.Op)}, {Key: "collection", Value: o.Collection}}
	if o.To != "" {
		d = append(d, bson.E{Key: "to", Value: o.To})
	}
	if o.Index != "" {
		d = append(d, bson.E{Key: "index", Value: o.Index})
	}
	if o.Body != nil {
		d = append(d, bson.E{Key: "body", Value: o.Body})
	}
	if o.Was != nil {
		d = append(d, bson.E{Key: "was", Value: o.Was})
	}
	if o.Gap {
		d = append(d, bson.E{Key: "gap", Value: true})
	}
	if o.Rebuild {
		d = append(d, bson.E{Key: "rebuild", Value: true})
	}
	expect := bson.D{}
	if o.Expect.UUID != nil {
		expect = append(expect, bson.E{Key: "uuid", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: o.Expect.UUID}})
	}
	if o.Expect.Options != nil {
		expect = append(expect, bson.E{Key: "options", Value: o.Expect.Options})
	}
	if o.Expect.View != nil {
		expect = append(expect, bson.E{Key: "view", Value: o.Expect.View})
	}
	if o.Expect.Index != nil {
		expect = append(expect, bson.E{Key: "index", Value: o.Expect.Index})
	}
	if o.Expect.Server != "" {
		expect = append(expect, bson.E{Key: "server", Value: o.Expect.Server})
	}
	if len(expect) != 0 {
		d = append(d, bson.E{Key: "expect", Value: expect})
	}
	return codec.EncodePayload(d)
}

// DecodeOperation reads an operation payload of kind and validates it.
func DecodeOperation(kind string, payload []byte) (Operation, error) {
	doc, err := codec.DecodePayload(payload)
	if err != nil {
		return Operation{}, fmt.Errorf("%w: %w", ErrPayload, err)
	}
	if err := onlyKeys(doc, "op", "collection", "to", "index", "body", "was", "gap", "rebuild", "expect"); err != nil {
		return Operation{}, err
	}
	var o Operation
	op, ok := lookup(doc, "op")
	if !ok || op.Type != bson.TypeString || Op(op.StringValue()).Kind() != kind {
		return Operation{}, fmt.Errorf("%w: an operation names one of the %s operations", ErrPayload, shortKind(kind))
	}
	o.Op = Op(op.StringValue())
	for key, target := range map[string]*string{"collection": &o.Collection, "to": &o.To, "index": &o.Index} {
		if *target, err = optionalString(doc, key); err != nil {
			return Operation{}, err
		}
	}
	for key, target := range map[string]*bson.Raw{"body": &o.Body, "was": &o.Was} {
		if v, ok := lookup(doc, key); ok {
			if *target, ok = v.DocumentOK(); !ok {
				return Operation{}, fmt.Errorf("%w: %s is a document", ErrPayload, key)
			}
		}
	}
	for key, target := range map[string]*bool{"gap": &o.Gap, "rebuild": &o.Rebuild} {
		if *target, err = optionalTrue(doc, key); err != nil {
			return Operation{}, err
		}
	}
	if expect, ok := lookup(doc, "expect"); ok {
		expectDoc, isDoc := expect.DocumentOK()
		if !isDoc {
			return Operation{}, fmt.Errorf("%w: expect is a document", ErrPayload)
		}
		if o.Expect, err = decodeExpectation(expectDoc); err != nil {
			return Operation{}, err
		}
	}
	return o, o.Validate()
}

// optionalTrue reads a flag that is true when present.
func optionalTrue(doc bson.Raw, key string) (bool, error) {
	v, ok := lookup(doc, key)
	if !ok {
		return false, nil
	}
	if v.Type != bson.TypeBoolean || !v.Boolean() {
		return false, fmt.Errorf("%w: %s is true or absent", ErrPayload, key)
	}
	return true, nil
}

func optionalString(doc bson.Raw, key string) (string, error) {
	v, ok := lookup(doc, key)
	if !ok {
		return "", nil
	}
	if v.Type != bson.TypeString {
		return "", fmt.Errorf("%w: %s is a string", ErrPayload, key)
	}
	return v.StringValue(), nil
}

func decodeExpectation(doc bson.Raw) (Expectation, error) {
	if err := onlyKeys(doc, "uuid", "options", "view", "index", "server"); err != nil {
		return Expectation{}, err
	}
	var e Expectation
	if uuid, ok := lookup(doc, "uuid"); ok {
		subtype, data, isBinary := uuid.BinaryOK()
		if !isBinary || subtype != bson.TypeBinaryUUID || len(data) != 16 {
			return Expectation{}, fmt.Errorf("%w: expect.uuid is a UUID", ErrPayload)
		}
		e.UUID = slices.Clone(data)
	}
	for key, target := range map[string]*bson.Raw{"options": &e.Options, "view": &e.View, "index": &e.Index} {
		if v, ok := lookup(doc, key); ok {
			if *target, ok = v.DocumentOK(); !ok {
				return Expectation{}, fmt.Errorf("%w: expect.%s is a document", ErrPayload, key)
			}
		}
	}
	if server, ok := lookup(doc, "server"); ok {
		if server.Type != bson.TypeString || server.StringValue() != ServerLine {
			return Expectation{}, fmt.Errorf("%w: expect.server names release line %s", ErrPayload, ServerLine)
		}
		e.Server = ServerLine
	}
	return e, nil
}

// Validate refuses an operation that names a protected namespace or the _id
// index, misses its target or its precondition, or whose body its command
// would not take.
func (o Operation) Validate() error {
	if err := ValidateCollectionName(o.Collection); err != nil {
		return err
	}
	if ProtectedCollection(o.Collection) {
		return fmt.Errorf("%w: collection %q is managed by MongoDB, not by a schema", ErrDeclaration, o.Collection)
	}
	if StorageCollection(o.Collection) != NoStorage {
		return fmt.Errorf("%w: collection %q holds the provider's migration state, not a schema", ErrDeclaration, o.Collection)
	}
	if err := o.validateTarget(); err != nil {
		return err
	}
	if (o.Op.Kind() == KindIndex) != (o.Index != "") {
		return fmt.Errorf("%w: an index operation, and only one, names its index", ErrPayload)
	}
	if o.Index != "" {
		if err := ValidateIndexName(o.Index); err != nil {
			return err
		}
	}
	if o.Index == IDIndexName && o.Op != OpCreateIndex {
		return fmt.Errorf("%w: the %s index belongs to its collection; it is never dropped or changed", ErrDeclaration, IDIndexName)
	}
	if err := o.validateExpectation(); err != nil {
		return err
	}
	return o.validateBody()
}

// validateTarget refuses a rename without a target name, or to one a
// collection may not take, and a target on any other operation. The
// target is a name in the session's database: the command names no other.
func (o Operation) validateTarget() error {
	if (o.Op == OpRenameCollection) != (o.To != "") {
		return fmt.Errorf("%w: a rename, and only one, names the collection's new name", ErrPayload)
	}
	if o.To == "" {
		return nil
	}
	if err := ValidateRenameName(o.To); err != nil {
		return err
	}
	if o.To == o.Collection {
		return fmt.Errorf("%w: a rename names another name than the collection's", ErrPayload)
	}
	return nil
}

// onCollection are the operations that act on an existing collection.
var onCollection = []Op{OpDropCollection, OpModifyCollection, OpRenameCollection, OpCreateIndex, OpDropIndex, OpModifyIndex}

func (o Operation) validateExpectation() error {
	e := o.Expect
	if e.UUID != nil && !slices.Contains(onCollection, o.Op) {
		return fmt.Errorf("%w: only an operation on an existing collection expects its UUID", ErrPayload)
	}
	changesCollection := o.Op == OpDropCollection || o.Op == OpModifyCollection || o.Op == OpRenameCollection
	if e.Options != nil && !changesCollection {
		return fmt.Errorf("%w: only a change, rename or drop of a collection expects the collection's options", ErrPayload)
	}
	if changesCollection && e.UUID == nil && e.Options == nil {
		return fmt.Errorf("%w: a change, rename or drop of a collection expects the collection's options, its UUID or both", ErrPayload)
	}
	if (o.Op == OpModifyView || o.Op == OpDropView) != (e.View != nil) {
		return fmt.Errorf("%w: a change or drop of a view, and only one, expects the view's definition", ErrPayload)
	}
	if (o.Op == OpModifyIndex || o.Op == OpDropIndex) != (e.Index != nil) {
		return fmt.Errorf("%w: a change or drop of an index, and only one, expects the index's specification", ErrPayload)
	}
	if e.Index != nil && len((Index{Spec: e.Index}).Key()) <= len(emptyDocument) {
		return fmt.Errorf("%w: the expected index specification has a nonempty key pattern", ErrPayload)
	}
	return nil
}

func (o Operation) validateBody() error {
	if o.Gap && o.Op != OpModifyCollection {
		return fmt.Errorf("%w: only a collection modification lowers the validation level", ErrPayload)
	}
	if o.Rebuild && o.Op != OpDropIndex {
		return fmt.Errorf("%w: only an index drop is the first step of a rebuild", ErrPayload)
	}
	switch o.Op {
	case OpDropCollection, OpDropIndex, OpDropView, OpRenameCollection:
		if o.Body != nil || o.Was != nil {
			return fmt.Errorf("%w: a drop or a rename carries no body", ErrPayload)
		}
	case OpCreateCollection:
		return (Collection{Options: o.Body}).ValidateDeclaration()
	case OpCreateIndex:
		return validateIndexCreation(o.Body, o.Index)
	case OpCreateView, OpModifyView:
		return validateViewBody(o.Op, o.Body)
	case OpModifyCollection:
		if err := validateSettings(o.Body, collectionSettings); err != nil {
			return err
		}
		return validateLimits(o.Body)
	case OpModifyIndex:
		return validateIndexModification(o.Body)
	}
	return nil
}

func validateIndexCreation(spec bson.Raw, name string) error {
	if named, ok := lookup(spec, "name"); !ok || named.Type != bson.TypeString {
		return fmt.Errorf("%w: an index specification names its index", ErrPayload)
	}
	if len((Index{Spec: spec}).Key()) <= len(emptyDocument) {
		return fmt.Errorf("%w: an index has a nonempty key pattern", ErrDeclaration)
	}
	return (Index{Spec: spec}).ValidateDeclaration(name)
}

func validateViewBody(op Op, body bson.Raw) error {
	view := View{Options: body}
	if err := view.validateShape(); err != nil {
		return err
	}
	if _, collated := lookup(body, "collation"); collated && op == OpModifyView {
		return fmt.Errorf("%w: a view's collation cannot change in place", ErrDeclaration)
	}
	return view.ValidateDeclaration()
}

func validateIndexModification(body bson.Raw) error {
	if err := validateSettings(body, indexSettings); err != nil {
		return err
	}
	if unique, ok := lookup(body, "unique"); ok && (unique.Type != bson.TypeBoolean || !unique.Boolean()) {
		return fmt.Errorf("%w: collMod converts an index to unique and never back", ErrDeclaration)
	}
	return nil
}

// validateLimits refuses a capped limit that is not a positive integer.
// collMod takes cappedMax 0 or less as no limit and stores 2147483647,
// measured on 8.0.40 and 9.0.9; the planner refuses removing a limit, so it
// never writes one.
func validateLimits(body bson.Raw) error {
	for _, key := range []string{"cappedSize", "cappedMax"} {
		value, ok := lookup(body, key)
		if !ok {
			continue
		}
		if limit, integer := integerValue(value); !integer || limit < 1 {
			return fmt.Errorf("%w: %s is a positive integer", ErrPayload, key)
		}
	}
	return nil
}

func validateSettings(body bson.Raw, allowed []string) error {
	if len(body) <= len(emptyDocument) {
		return fmt.Errorf("%w: a modification sets a field", ErrPayload)
	}
	for _, f := range elements(body) {
		if !slices.Contains(allowed, f.key) {
			return fmt.Errorf("%w: %q is not a field the modification sets", ErrPayload, f.key)
		}
	}
	return nil
}

// Semantics returns the operation's effect, as the host reads it to classify
// a plan. Creating or shortening a TTL, lowering a capped limit and dropping
// a collection can delete documents, and the constraint gap weakens
// enforcement while the plan runs: those are destructive.
func (o Operation) Semantics() *protocol.OperationSemantics {
	impact, reason := o.impact()
	return &protocol.OperationSemantics{Impact: impact, Reason: reason, Access: protocol.ChangeSemantics_UNCHANGED,
		AccessReason: "MongoDB collection, index and view metadata grants no privileges"}
}

func (o Operation) impact() (protocol.ChangeSemantics_Impact, string) {
	switch o.Op {
	case OpCreateCollection, OpCreateView:
		return protocol.ChangeSemantics_ADDITIVE, "creates a namespace that does not exist"
	case OpDropCollection:
		return protocol.ChangeSemantics_DESTRUCTIVE, "drops the collection and every document in it; recreating it does not restore them"
	case OpDropView:
		return protocol.ChangeSemantics_BEHAVIORAL, "readers of the view lose it; a view holds no documents"
	case OpModifyView:
		return protocol.ChangeSemantics_BEHAVIORAL, "readers of the view see other documents"
	case OpRenameCollection:
		return protocol.ChangeSemantics_BEHAVIORAL, "renames the collection in its database; a reader or writer of the old name finds no collection"
	case OpDropIndex:
		if o.Rebuild {
			return o.rebuildImpact()
		}
		switch {
		case trueField(o.Expect.Index, "unique"):
			return protocol.ChangeSemantics_DESTRUCTIVE, "drops a unique index: the server stops refusing documents that share its key, " +
				"and once one is written the index cannot be built again"
		case hasField(o.Expect.Index, "expireAfterSeconds"):
			return protocol.ChangeSemantics_DESTRUCTIVE, "drops a TTL index: documents stop expiring, so data the retention removes is kept"
		}
		return protocol.ChangeSemantics_BEHAVIORAL, "queries lose the index; no stored document is removed"
	case OpCreateIndex:
		switch {
		case hasField(o.Body, "expireAfterSeconds"):
			return protocol.ChangeSemantics_DESTRUCTIVE, "a TTL index deletes the documents it expires, existing ones included"
		case trueField(o.Body, "unique"):
			return protocol.ChangeSemantics_BEHAVIORAL, "a unique index refuses duplicate writes, and its build fails on duplicates"
		default:
			return protocol.ChangeSemantics_ADDITIVE, "builds an index; the build uses disk and competes with the workload"
		}
	case OpModifyIndex:
		if shortens(o.Body, o.Was, "expireAfterSeconds") {
			return protocol.ChangeSemantics_DESTRUCTIVE, "a new or shorter TTL deletes documents; restoring it does not bring them back"
		}
		return protocol.ChangeSemantics_BEHAVIORAL, "changes how the index serves queries or refuses writes"
	default:
		return o.collectionImpact()
	}
}

// rebuildImpact rates the drop that starts a replacement. The next step
// builds the index again, so what the drop removes lapses only until the
// build ends: a unique index's guarantee, which a duplicate written meanwhile
// makes the build fail on, and a TTL index's expiry.
func (o Operation) rebuildImpact() (protocol.ChangeSemantics_Impact, string) {
	switch {
	case trueField(o.Expect.Index, "unique"):
		return protocol.ChangeSemantics_DESTRUCTIVE, "drops a unique index to build it again: until the build ends the server accepts " +
			"documents that share its key, and a build over them fails"
	case hasField(o.Expect.Index, "expireAfterSeconds"):
		return protocol.ChangeSemantics_DESTRUCTIVE, "drops a TTL index to build it again: documents do not expire until the build ends"
	}
	return protocol.ChangeSemantics_BEHAVIORAL, "drops the index to build it again: queries have neither index until the build ends"
}

func (o Operation) collectionImpact() (protocol.ChangeSemantics_Impact, string) {
	switch {
	case o.Gap:
		return protocol.ChangeSemantics_DESTRUCTIVE, "lowers the constraint validation level to strict until a later step restores it; " +
			"meanwhile bypassDocumentValidation writes are accepted, and restoring fails if one leaves a document invalid"
	case shortens(o.Body, o.Was, "cappedSize", "size") || shortens(o.Body, o.Was, "cappedMax", "max"):
		return protocol.ChangeSemantics_DESTRUCTIVE, "a lower capped limit removes the oldest documents"
	case hasField(o.Body, "validationLevel") && stringField(o.Body, "validationLevel") == ValidationConstraint:
		return protocol.ChangeSemantics_BEHAVIORAL, "scans every document and fails when one violates the validator; then every write is validated"
	case hasField(o.Body, "prepareConstraintValidationLevel"):
		return protocol.ChangeSemantics_BEHAVIORAL, "preparing for the constraint level refuses bypassDocumentValidation and validator changes"
	case hasField(o.Body, "validator") || hasField(o.Body, "validationLevel") || hasField(o.Body, "validationAction"):
		return protocol.ChangeSemantics_BEHAVIORAL, "a validation change can refuse writes the collection accepts today"
	case hasField(o.Body, "changeStreamPreAndPostImages"):
		return protocol.ChangeSemantics_BEHAVIORAL, "changes what change streams report; recorded images use storage"
	default:
		return protocol.ChangeSemantics_ADDITIVE, "raises a capped limit; every document stays"
	}
}

// shortens reports whether body sets key lower than was holds it under
// wasKey, or sets it where was holds nothing: a new limit is a limit lowered
// from none.
func shortens(body, was bson.Raw, key string, wasKey ...string) bool {
	set, ok := lookup(body, key)
	if !ok {
		return false
	}
	before := key
	if len(wasKey) != 0 {
		before = wasKey[0]
	}
	previous, had := lookup(was, before)
	if !had {
		return true
	}
	newValue, ok1 := numericValue(set)
	oldValue, ok2 := numericValue(previous)
	return !ok1 || !ok2 || newValue < oldValue || math.IsNaN(newValue)
}

func hasField(doc bson.Raw, key string) bool {
	_, ok := lookup(doc, key)
	return ok
}

func trueField(doc bson.Raw, key string) bool {
	v, ok := lookup(doc, key)
	return ok && v.Type == bson.TypeBoolean && v.Boolean()
}

func stringField(doc bson.Raw, key string) string {
	v, ok := lookup(doc, key)
	if !ok || v.Type != bson.TypeString {
		return ""
	}
	return v.StringValue()
}

// SameDocument reports whether two documents hold the same bytes.
func SameDocument(a, b bson.Raw) bool { return bytes.Equal(a, b) }
