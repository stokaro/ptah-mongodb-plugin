package model

import (
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// Shape is what kind of collection MongoDB holds. Only a standard, capped or
// clustered collection is an ordinary collection; a time-series collection
// stores its documents in buckets the server owns.
type Shape string

// Collection shapes.
const (
	ShapeStandard   Shape = "standard"
	ShapeCapped     Shape = "capped"
	ShapeClustered  Shape = "clustered"
	ShapeTimeSeries Shape = "timeseries"
)

// Validation levels and actions MongoDB defines. ValidationConstraint is
// MongoDB 9.0; ActionErrorAndLog is MongoDB 8.1.
const (
	ValidationOff        = "off"
	ValidationStrict     = "strict"
	ValidationModerate   = "moderate"
	ValidationConstraint = "constraint"

	ActionError       = "error"
	ActionWarn        = "warn"
	ActionErrorAndLog = "errorAndLog"
)

var (
	validationLevels  = []string{ValidationOff, ValidationStrict, ValidationModerate, ValidationConstraint}
	validationActions = []string{ActionError, ActionWarn, ActionErrorAndLog}
)

// Collection is the state of one collection: its options document as
// createCollection takes it and listCollections reports it, keys in the
// order written, and on an observed collection what the server reported
// about it besides.
type Collection struct {
	Options  bson.Raw
	Observed *CollectionObservation
	// AllIndexes is set on a desired collection that owns every index the
	// server holds on it: the comparison drops an index the declaration
	// leaves out. Without it the declaration owns the indexes it declares
	// and nothing else. It is never observed.
	AllIndexes bool
	// RenamedFrom names the collection of the same database this desired
	// collection is renamed from, or is empty. It is never observed.
	RenamedFrom string
}

// IndexOwnership values, the HCL indexes attribute and the payload's
// indexes field: a collection owns the indexes it declares, or all of
// them.
const (
	IndexesDeclared = "declared"
	IndexesAll      = "all"
)

// CollectionObservation is what listCollections reports about a collection
// beyond its options. It is never desired state.
type CollectionObservation struct {
	// Type is "collection" or "timeseries".
	Type string
	// UUID is the collection's UUID, 16 bytes, or nil when the server
	// reported none. It identifies this incarnation of the collection: a
	// collection dropped and created again has another.
	UUID []byte
	// ReadOnly is the readOnly flag of the collection's info.
	ReadOnly bool
}

// Shape returns the collection's shape: time-series when it was observed as
// one or declares timeseries options, clustered when it declares a clustered
// index, capped when it is capped, standard otherwise.
func (c Collection) Shape() Shape {
	if c.Observed != nil && c.Observed.Type == "timeseries" {
		return ShapeTimeSeries
	}
	if _, ok := lookup(c.Options, "timeseries"); ok {
		return ShapeTimeSeries
	}
	if _, ok := lookup(c.Options, "clusteredIndex"); ok {
		return ShapeClustered
	}
	if capped, ok := lookup(c.Options, "capped"); ok && capped.Type == bson.TypeBoolean && capped.Boolean() {
		return ShapeCapped
	}
	return ShapeStandard
}

// Collation returns the collection's default collation, or nil.
func (c Collection) Collation() bson.Raw {
	collation, ok := lookup(c.Options, "collation")
	if !ok || collation.Type != bson.TypeEmbeddedDocument {
		return nil
	}
	return collation.Document()
}

// Payload returns the provider payload of c.
func (c Collection) Payload() ([]byte, error) {
	options := c.Options
	if options == nil {
		options = emptyDocument
	}
	d := bson.D{{Key: "options", Value: options}}
	if c.AllIndexes {
		d = append(d, bson.E{Key: "indexes", Value: IndexesAll})
	}
	if c.RenamedFrom != "" {
		d = append(d, bson.E{Key: "renamedFrom", Value: c.RenamedFrom})
	}
	if c.Observed != nil {
		observed := bson.D{{Key: "type", Value: c.Observed.Type}}
		if c.Observed.UUID != nil {
			observed = append(observed, bson.E{Key: "uuid", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: c.Observed.UUID}})
		}
		observed = append(observed, bson.E{Key: "readOnly", Value: c.Observed.ReadOnly})
		d = append(d, bson.E{Key: "observed", Value: observed})
	}
	return codec.EncodePayload(d)
}

var emptyDocument = bson.Raw{5, 0, 0, 0, 0}

// DecodeCollection reads a collection payload of side: an observed value
// carries the observation, and a desired one must not.
func DecodeCollection(payload []byte, side Side) (Collection, error) {
	observed := side == Observed
	doc, err := codec.DecodePayload(payload)
	if err != nil {
		return Collection{}, fmt.Errorf("%w: %w", ErrPayload, err)
	}
	if err := onlyKeys(doc, "options", "indexes", "renamedFrom", "observed"); err != nil {
		return Collection{}, err
	}
	options, err := requiredDocument(doc, "options")
	if err != nil {
		return Collection{}, err
	}
	collection := Collection{Options: options}
	if err := collection.decodeOwnership(doc, side); err != nil {
		return Collection{}, err
	}
	observation, present := lookup(doc, "observed")
	switch {
	case present && !observed:
		return Collection{}, fmt.Errorf("%w: a desired collection carries no observation; its UUID is observed identity, never desired state", ErrDeclaration)
	case !present && observed:
		return Collection{}, fmt.Errorf("%w: an observed collection carries its observation", ErrPayload)
	case present:
		if collection.Observed, err = decodeObservation(observation); err != nil {
			return Collection{}, err
		}
	}
	return collection, nil
}

// decodeOwnership reads the fields only a desired collection carries:
// indexes, which is "all" when present, and renamedFrom, a collection name
// of the same database other than nothing.
func (c *Collection) decodeOwnership(doc bson.Raw, side Side) error {
	indexes, hasIndexes := lookup(doc, "indexes")
	renamed, hasRenamed := lookup(doc, "renamedFrom")
	if side == Observed && (hasIndexes || hasRenamed) {
		return fmt.Errorf("%w: an observed collection carries no index ownership or rename; both are declarations", ErrPayload)
	}
	if hasIndexes {
		if indexes.Type != bson.TypeString || indexes.StringValue() != IndexesAll {
			return fmt.Errorf("%w: indexes is %q when present", ErrPayload, IndexesAll)
		}
		c.AllIndexes = true
	}
	if hasRenamed {
		name, ok := renamed.StringValueOK()
		if !ok {
			return fmt.Errorf("%w: renamedFrom is a collection name", ErrPayload)
		}
		if err := ValidateRenameSource(name); err != nil {
			return err
		}
		c.RenamedFrom = name
	}
	return nil
}

// ValidateRenameSource refuses a name a declaration cannot rename a
// collection from: one a rename cannot move ([ValidateRenameName]), and a
// name with a dot. The provider renames within the session's database
// only, and a dotted name reads as database.collection, so it is refused
// rather than taken as a collection of the session's database.
func ValidateRenameSource(name string) error {
	if err := ValidateRenameName(name); err != nil {
		return err
	}
	if strings.Contains(name, ".") {
		return fmt.Errorf("%w: renamed_from %q holds a dot; a rename stays in the session's database, so name the collection alone", ErrDeclaration, name)
	}
	return nil
}

// ValidateRenameName refuses a name a rename cannot move a collection from
// or to: one that is not a collection name, or a namespace MongoDB or the
// provider owns.
func ValidateRenameName(name string) error {
	if err := ValidateCollectionName(name); err != nil {
		return err
	}
	switch {
	case ProtectedCollection(name):
		return fmt.Errorf("%w: %q is a namespace MongoDB manages; no rename moves it", ErrDeclaration, name)
	case StorageCollection(name) != NoStorage:
		return fmt.Errorf("%w: %q holds the provider's migration state; no rename moves it", ErrDeclaration, name)
	}
	return nil
}

func decodeObservation(v bson.RawValue) (*CollectionObservation, error) {
	if v.Type != bson.TypeEmbeddedDocument {
		return nil, fmt.Errorf("%w: the observation is not a document", ErrPayload)
	}
	doc := v.Document()
	if err := onlyKeys(doc, "type", "uuid", "readOnly"); err != nil {
		return nil, err
	}
	kind, ok := lookup(doc, "type")
	if !ok || kind.Type != bson.TypeString || (kind.StringValue() != "collection" && kind.StringValue() != "timeseries") {
		return nil, fmt.Errorf("%w: the observed type is \"collection\" or \"timeseries\"", ErrPayload)
	}
	readOnly, ok := lookup(doc, "readOnly")
	if !ok || readOnly.Type != bson.TypeBoolean {
		return nil, fmt.Errorf("%w: the observed readOnly flag is a boolean", ErrPayload)
	}
	observation := &CollectionObservation{Type: kind.StringValue(), ReadOnly: readOnly.Boolean()}
	if uuid, ok := lookup(doc, "uuid"); ok {
		subtype, data, isBinary := uuid.BinaryOK()
		if !isBinary || subtype != bson.TypeBinaryUUID || len(data) != 16 {
			return nil, fmt.Errorf("%w: the observed UUID is binary subtype 4 of 16 bytes", ErrPayload)
		}
		observation.UUID = data
	}
	return observation, nil
}

// ValidateDeclaration refuses a declared collection MongoDB would refuse or
// that names state a declaration does not own.
func (c Collection) ValidateDeclaration() error {
	for _, f := range elements(c.Options) {
		if err := validateCollectionOption(f); err != nil {
			return err
		}
	}
	level, hasLevel := lookup(c.Options, "validationLevel")
	action, hasAction := lookup(c.Options, "validationAction")
	// Measured on MongoDB 9.0.9: create and collMod refuse validationAction
	// warn with validationLevel constraint.
	if hasLevel && level.StringValue() == ValidationConstraint && hasAction && action.StringValue() == ActionWarn {
		return fmt.Errorf("%w: validationLevel constraint takes validationAction error or errorAndLog, not warn", ErrDeclaration)
	}
	return nil
}

// refusedCollectionOptions are the options a declared collection may not
// carry, each with the reason.
var refusedCollectionOptions = map[string]string{
	"viewOn":   "viewOn belongs to a view; declare a view instead of a collection",
	"pipeline": "pipeline belongs to a view; declare a view instead of a collection",
	"prepareConstraintValidationLevel": "prepareConstraintValidationLevel is a step toward validationLevel constraint, not a declaration; " +
		"declare validationLevel constraint",
	"uuid":            "a collection UUID is observed identity, never desired state",
	"encryptedFields": "Queryable Encryption collections are not modeled",
}

func validateCollectionOption(f field) error {
	if reason, refused := refusedCollectionOptions[f.key]; refused {
		return fmt.Errorf("%w: %s", ErrDeclaration, reason)
	}
	switch f.key {
	case "validator", "clusteredIndex", "timeseries", "storageEngine", "indexOptionDefaults":
		if f.value.Type != bson.TypeEmbeddedDocument {
			return fmt.Errorf("%w: collection option %s is a document", ErrDeclaration, f.key)
		}
	case "validationLevel":
		return validateEnumerated(f, validationLevels)
	case "validationAction":
		return validateEnumerated(f, validationActions)
	case "collation":
		if f.value.Type != bson.TypeEmbeddedDocument {
			return fmt.Errorf("%w: collation is a document", ErrDeclaration)
		}
		return validateCollation(f.value.Document())
	case "changeStreamPreAndPostImages":
		return validatePreAndPostImages(f.value)
	case "capped":
		if f.value.Type != bson.TypeBoolean {
			return fmt.Errorf("%w: capped is a boolean", ErrDeclaration)
		}
	case "size", "max", "expireAfterSeconds":
		if number, ok := integerValue(f.value); !ok || number < 0 {
			return fmt.Errorf("%w: collection option %s is a non-negative integer", ErrDeclaration, f.key)
		}
	default:
		return fmt.Errorf("%w: %q is not a collection option the provider models", ErrDeclaration, f.key)
	}
	return nil
}

// validateEnumerated refuses an option whose value is not one of allowed.
func validateEnumerated(f field, allowed []string) error {
	if f.value.Type != bson.TypeString || !slices.Contains(allowed, f.value.StringValue()) {
		return fmt.Errorf("%w: %s is one of %q", ErrDeclaration, f.key, allowed)
	}
	return nil
}

// validatePreAndPostImages refuses a changeStreamPreAndPostImages value other
// than {enabled: <boolean>}.
func validatePreAndPostImages(v bson.RawValue) error {
	enabled, ok := v.DocumentOK()
	if !ok || onlyKeys(enabled, "enabled") != nil {
		return fmt.Errorf("%w: changeStreamPreAndPostImages is {enabled: <boolean>}", ErrDeclaration)
	}
	if flag, ok := lookup(enabled, "enabled"); !ok || flag.Type != bson.TypeBoolean {
		return fmt.Errorf("%w: changeStreamPreAndPostImages is {enabled: <boolean>}", ErrDeclaration)
	}
	return nil
}

// Project returns the comparison projection of c. MongoDB reads collection
// options as named parameters, so the projection orders them by key. It
// applies the server's documented defaults, which the server applies
// whether or not they were written: an absent validator is {}, an absent
// validationLevel is strict, an absent validationAction is error, absent
// changeStreamPreAndPostImages is {enabled: false}, an absent
// prepareConstraintValidationLevel is false, and capped: false is absent.
// The server stores none of these defaults when they are written, on 8.0
// and 9.0 alike.
//
// size, max and expireAfterSeconds are integers whatever their BSON type:
// the server stores size and max as int32 and expireAfterSeconds as int64
// whichever type the command carried. clusteredIndex and timeseries are
// projected by projectClustered and projectTimeSeries. The collation is
// projected by ProjectCollation. Every other option is kept exactly. The
// shape is a field of its own, and the observation never appears.
func (c Collection) Project() bson.Raw {
	fields := []field{
		{"shape", value(string(c.Shape()))},
		{"validator", documentValue(emptyDocument)},
		{"validationLevel", value(ValidationStrict)},
		{"validationAction", value(ActionError)},
		{"changeStreamPreAndPostImages", documentValue(document([]field{{"enabled", value(false)}}))},
		{"prepareConstraintValidationLevel", value(false)},
	}
	for _, f := range elements(c.Options) {
		index := slices.IndexFunc(fields, func(existing field) bool { return existing.key == f.key })
		switch {
		case f.key == "capped" && f.value.Type == bson.TypeBoolean && !f.value.Boolean():
			// The server stores no capped option for capped: false.
		case f.key == "collation":
			if collation := ProjectCollation(f.value.Document()); collation.Doc != nil {
				fields = append(fields, field{f.key, documentValue(collation.Doc)})
			}
		case f.key == "clusteredIndex" && f.value.Type == bson.TypeEmbeddedDocument:
			fields = append(fields, field{f.key, documentValue(projectClustered(f.value.Document()))})
		case f.key == "timeseries" && f.value.Type == bson.TypeEmbeddedDocument:
			fields = append(fields, field{f.key, documentValue(projectTimeSeries(f.value.Document()))})
		case slices.Contains(integerCollectionOptions, f.key):
			fields = append(fields, field{f.key, integerProjection(f.value)})
		case index >= 0:
			fields[index] = f
		default:
			fields = append(fields, f)
		}
	}
	return sortedDocument(fields)
}

// integerCollectionOptions are the collection options that hold an integer
// the server reads by value.
var integerCollectionOptions = []string{"size", "max", "expireAfterSeconds"}

// integerProjection returns an integral number as int64 and any other value
// as it is.
func integerProjection(v bson.RawValue) bson.RawValue {
	if number, ok := integerValue(v); ok {
		return value(number)
	}
	return v
}

// projectClustered projects a clusteredIndex option. The server adds the
// index version v, and names the index _id_ when the declaration names
// none; measured on 8.0.40 and 9.0.9. The remaining fields are named
// parameters, so they are ordered by key.
func projectClustered(clustered bson.Raw) bson.Raw {
	fields := []field{{"name", value(IDIndexName)}}
	for _, f := range elements(clustered) {
		switch f.key {
		case "v":
		case "name":
			fields[0] = f
		default:
			fields = append(fields, f)
		}
	}
	return sortedDocument(fields)
}

// bucketMaxSpanSeconds is the bucket span MongoDB gives each granularity
// when the declaration names no span.
var bucketMaxSpanSeconds = map[string]int64{"seconds": 3600, "minutes": 86400, "hours": 2592000}

// projectTimeSeries projects a timeseries option with the defaults the
// server writes, measured on 8.0.40 and 9.0.9: granularity seconds when
// neither a granularity nor custom bucketing is declared, the span of the
// granularity as bucketMaxSpanSeconds, and on 9.0 fixedBucketing: true,
// which 8.0 neither writes nor accepts. A server that holds fixedBucketing
// false keeps it in the projection. The bucketing numbers are integers
// whatever their type. The fields are named parameters, so they are
// ordered by key.
func projectTimeSeries(timeseries bson.Raw) bson.Raw {
	var fields []field
	granularity, hasGranularity := lookup(timeseries, "granularity")
	_, hasSpan := lookup(timeseries, "bucketMaxSpanSeconds")
	_, hasRounding := lookup(timeseries, "bucketRoundingSeconds")
	if !hasGranularity && !hasSpan && !hasRounding {
		granularity, hasGranularity = value("seconds"), true
		fields = append(fields, field{"granularity", granularity})
	}
	name, _ := granularity.StringValueOK()
	if span, ok := bucketMaxSpanSeconds[name]; hasGranularity && ok && !hasSpan {
		fields = append(fields, field{"bucketMaxSpanSeconds", value(span)})
	}
	for _, f := range elements(timeseries) {
		switch f.key {
		case "fixedBucketing":
			if f.value.Type != bson.TypeBoolean || !f.value.Boolean() {
				fields = append(fields, f)
			}
		case "bucketMaxSpanSeconds", "bucketRoundingSeconds":
			fields = append(fields, field{f.key, integerProjection(f.value)})
		default:
			fields = append(fields, f)
		}
	}
	return sortedDocument(fields)
}

// onlyKeys refuses a document with a key outside allowed.
func onlyKeys(doc bson.Raw, allowed ...string) error {
	for _, f := range elements(doc) {
		if !slices.Contains(allowed, f.key) {
			return fmt.Errorf("%w: unexpected field %q", ErrPayload, f.key)
		}
	}
	return nil
}

func requiredDocument(doc bson.Raw, key string) (bson.Raw, error) {
	v, ok := lookup(doc, key)
	if !ok || v.Type != bson.TypeEmbeddedDocument {
		return nil, fmt.Errorf("%w: %s is a document", ErrPayload, key)
	}
	return v.Document(), nil
}
