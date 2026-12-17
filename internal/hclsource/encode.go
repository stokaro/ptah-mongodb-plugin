package hclsource

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// errLoss marks a value an HCL block cannot hold whole. The encoder reports
// it as a loss and writes nothing of the value.
var errLoss = errors.New("the HCL blocks cannot hold")

// Encode writes desired values as the blocks [Decoder] reads: one top-level
// block per object, collections first, then views, then indexes. Documents a
// block carries are indented canonical Extended JSON, which the host's
// writer can spell as a heredoc. A value a block cannot hold whole is reported
// as a loss and not written.
func Encode(request *protocol.EncodeSourceRequest) (*protocol.EncodedSource, error) {
	if request.GetFormat() != protocol.SourceDocument_HCL {
		return nil, fmt.Errorf("%w: the MongoDB engine writes HCL documents only", ErrSource)
	}
	result := &protocol.EncodedSource{Complete: true}
	encoded := make(map[string][]*protocol.EncodedFragment)
	owners, err := collections(request)
	if err != nil {
		return nil, err
	}
	for _, value := range request.GetValues() {
		envelope := value.GetValue().GetValue()
		subject, err := model.ParseReference(envelope.GetOwner())
		if err != nil {
			return nil, err
		}
		block, err := owners.encodeValue(subject, envelope.GetPayload())
		var implied impliedError
		if errors.Is(err, errLoss) || errors.As(err, &implied) {
			result.Losses = append(result.Losses, &protocol.EncodeLoss{ValueId: value.GetValue().GetId(), Message: subject.Local().String() + ": " + err.Error()})
			continue
		}
		if err != nil {
			return nil, err
		}
		claim := claimOf(block.GetType())
		fragment := &protocol.SourceFragment{Id: "f" + strconv.Itoa(fragmentCount(encoded)),
			Selector: claim.GetSelector(), HclBlock: proto.CloneOf(claim), Content: &protocol.SourceFragment_Block{Block: block}}
		encoded[subject.Kind] = append(encoded[subject.Kind], &protocol.EncodedFragment{
			Fragment: fragment, ValueIds: []string{value.GetValue().GetId()}, Placement: protocol.EncodedFragment_AFTER_TABLES,
		})
	}
	for _, kind := range []string{model.KindCollection, model.KindView, model.KindIndex} {
		result.Fragments = append(result.Fragments, encoded[kind]...)
	}
	return result, nil
}

func fragmentCount(encoded map[string][]*protocol.EncodedFragment) int {
	count := 0
	for _, fragments := range encoded {
		count += len(fragments)
	}
	return count
}

// owners are the collections of an encoding batch, by name, which decide
// whether an index of one is declared on its own.
type owners map[string]model.Collection

func collections(request *protocol.EncodeSourceRequest) (owners, error) {
	out := make(owners)
	for _, value := range request.GetValues() {
		envelope := value.GetValue().GetValue()
		subject, err := model.ParseReference(envelope.GetOwner())
		if err != nil {
			return nil, err
		}
		if subject.Kind != model.KindCollection {
			continue
		}
		object, err := model.DecodeObject(subject, envelope.GetPayload(), model.Desired)
		if err != nil {
			return nil, err
		}
		if !object.Absent {
			out[subject.Name] = *object.Collection
		}
	}
	return out, nil
}

func (o owners) encodeValue(subject model.Subject, payload []byte) (*protocol.SourceBlock, error) {
	object, err := model.DecodeObject(subject, payload, model.Desired)
	if err != nil {
		return nil, err
	}
	switch {
	case object.Absent:
		return encodeAbsent(subject), nil
	case object.Collection != nil:
		return encodeCollection(subject, *object.Collection)
	case object.View != nil:
		return encodeView(subject, object.View.Options)
	}
	if reason := o.implied(subject); reason != "" {
		return nil, impliedError(reason)
	}
	return encodeIndex(subject, o.simpleCollation(subject, object.Index.Spec))
}

// simpleCollation returns an index specification that states the simple
// collation when the index has none and its collection a default one. The
// server stores an index created with the simple collation on such a
// collection without a collation field, and a block without one would
// declare an index that takes the collection's default.
func (o owners) simpleCollation(subject model.Subject, spec bson.Raw) bson.Raw {
	collection, known := o[subject.Collection]
	if _, err := spec.LookupErr("collation"); err == nil || !known || collection.Collation() == nil {
		return spec
	}
	elements, err := spec.Elements()
	if err != nil {
		return spec
	}
	d := make(bson.D, 0, len(elements)+1)
	for _, element := range elements {
		d = append(d, bson.E{Key: element.Key(), Value: element.Value()})
	}
	d = append(d, bson.E{Key: "collation", Value: bson.D{{Key: "locale", Value: "simple"}}})
	raw, err := bson.Marshal(d)
	if err != nil {
		return spec
	}
	return raw
}

// impliedError is why an index gets no block of its own: the export holds
// it some other way, or the provider does not manage it.
type impliedError string

func (e impliedError) Error() string { return string(e) }

// implied returns why an index gets no block of its own, or "". The _id
// index comes with its collection and the clustered index is the
// collection's clusteredIndex option, so a block of either would say what
// the collection's block says; the comparison plans neither. The indexes of
// a time-series collection are not managed: the comparison neither creates
// nor changes them, so a block would make the export unappliable to an
// empty database.
func (o owners) implied(subject model.Subject) string {
	collection, known := o[subject.Collection]
	clustered, _ := collection.Options.Lookup("clusteredIndex").DocumentOK()
	clusteredName, named := clustered.Lookup("name").StringValueOK()
	switch {
	case subject.Name == model.IDIndexName && (!known || clustered == nil):
		return "the _id index comes with its collection"
	case clustered != nil && (subject.Name == clusteredName || !named && subject.Name == model.IDIndexName):
		return "the clustered index is the collection's clusteredIndex option, which its clustered_index block declares"
	case known && collection.Shape() == model.ShapeTimeSeries:
		return "indexes of a time-series collection are not managed: the provider neither creates nor changes them"
	default:
		return ""
	}
}

// writer builds one block.
type writer struct {
	block *protocol.SourceBlock
}

func newWriter(blockType, name string) *writer {
	return &writer{block: &protocol.SourceBlock{Type: blockType, Labels: []*protocol.SourceLabel{{Value: name}}, Attributes: &protocol.SourceMapping{}}}
}

func (w *writer) set(key string, value *protocol.SourceValue) {
	w.block.Attributes.Entries = append(w.block.Attributes.Entries, &protocol.SourceEntry{Key: key, Value: value})
}

func (w *writer) text(key, text string) {
	w.set(key, &protocol.SourceValue{Value: &protocol.SourceValue_Text{Text: text}})
}

func (w *writer) flag(key string, value bool) {
	w.set(key, &protocol.SourceValue{Value: &protocol.SourceValue_Boolean{Boolean: value}})
}

func (w *writer) number(key string, v bson.RawValue) error {
	whole, ok := wholeNumber(v)
	if !ok {
		return fmt.Errorf("%w: %s, which is not a whole number", errLoss, key)
	}
	w.set(key, &protocol.SourceValue{Value: &protocol.SourceValue_Number{Number: strconv.FormatInt(whole, 10)}})
	return nil
}

func (w *writer) document(key string, v bson.RawValue) error {
	doc, ok := v.DocumentOK()
	if !ok {
		return fmt.Errorf("%w: %s, which is not a document", errLoss, key)
	}
	text, err := codec.FormatIndented(doc)
	if err != nil {
		return err
	}
	w.text(key, text)
	return nil
}

func (w *writer) child(blockType string) *writer {
	child := &writer{block: &protocol.SourceBlock{Type: blockType, Attributes: &protocol.SourceMapping{}}}
	w.block.Children = append(w.block.Children, child.block)
	return child
}

// fields writes a document's fields as a child's attributes, and refuses a
// field the child has no attribute for.
func (w *writer) fields(doc bson.Raw, spelled []attributeField, what string) error {
	elements, err := doc.Elements()
	if err != nil {
		return err
	}
	for _, element := range elements {
		index := slices.IndexFunc(spelled, func(f attributeField) bool { return f.bson == element.Key() })
		if index < 0 {
			return fmt.Errorf("%w: %s field %s", errLoss, what, element.Key())
		}
		f, v := spelled[index], element.Value()
		switch f.kind {
		case protocol.HCLSourceAttribute_BOOL:
			if v.Type != bson.TypeBoolean {
				return fmt.Errorf("%w: %s field %s, which is not a boolean", errLoss, what, f.bson)
			}
			w.flag(f.hcl, v.Boolean())
		case protocol.HCLSourceAttribute_NUMBER:
			if err := w.number(f.hcl, v); err != nil {
				return err
			}
		default:
			if v.Type != bson.TypeString {
				return fmt.Errorf("%w: %s field %s, which is not a string", errLoss, what, f.bson)
			}
			w.text(f.hcl, v.StringValue())
		}
	}
	return nil
}

// encodeCollection writes a collection's block: its options, and what the
// declaration owns besides, which a value an inspection converted never
// carries.
func encodeCollection(subject model.Subject, collection model.Collection) (*protocol.SourceBlock, error) {
	w := newWriter(CollectionBlock, subject.Name)
	elements, err := collection.Options.Elements()
	if err != nil {
		return nil, err
	}
	for _, element := range elements {
		if err := collectionField(w, element.Key(), element.Value()); err != nil {
			return nil, err
		}
	}
	if collection.AllIndexes {
		w.text(indexesAttribute, model.IndexesAll)
	}
	if collection.RenamedFrom != "" {
		w.text(renamedFromAttribute, collection.RenamedFrom)
	}
	return w.block, nil
}

func collectionField(w *writer, key string, v bson.RawValue) error {
	switch key {
	case "validator":
		return w.document("validator", v)
	case "validationLevel", "validationAction":
		w.text(map[string]string{"validationLevel": "validation_level", "validationAction": "validation_action"}[key], v.StringValue())
	case "capped":
		if v.Boolean() {
			w.flag("capped", true)
		}
	case "size", "max":
		return w.number(key, v)
	case "expireAfterSeconds":
		return w.number("expire_after_seconds", v)
	case "changeStreamPreAndPostImages":
		enabled, _ := v.Document().Lookup("enabled").BooleanOK()
		w.flag("change_stream_pre_and_post_images", enabled)
	case "storageEngine":
		return w.document("storage_engine", v)
	case "indexOptionDefaults":
		return w.document("index_option_defaults", v)
	case "collation":
		return w.child(collationChild).fields(v.Document(), collationAttributes, "collation")
	case "clusteredIndex":
		return clusteredIndex(w, v.Document())
	case "timeseries":
		return w.child(timeSeries).fields(v.Document(), timeSeriesAttributes, "timeseries")
	default:
		return fmt.Errorf("%w: collection option %s", errLoss, key)
	}
	return nil
}

// clusteredIndex writes a clustered index, whose key is {_id: 1} and which
// is unique: the block holds its name alone.
func clusteredIndex(w *writer, index bson.Raw) error {
	child := w.child(clusteredChild)
	elements, err := index.Elements()
	if err != nil {
		return err
	}
	for _, element := range elements {
		v := element.Value()
		switch element.Key() {
		case "key":
			key, ok := v.DocumentOK()
			if !ok || !idKey(key) {
				return fmt.Errorf("%w: a clustered index keyed on another field than _id", errLoss)
			}
		case "unique":
			if v.Type != bson.TypeBoolean || !v.Boolean() {
				return fmt.Errorf("%w: a clustered index that is not unique", errLoss)
			}
		case "name":
			child.text("name", v.StringValue())
		default:
			return fmt.Errorf("%w: clustered index field %s", errLoss, element.Key())
		}
	}
	return nil
}

func idKey(key bson.Raw) bool {
	elements, err := key.Elements()
	if err != nil || len(elements) != 1 || elements[0].Key() != "_id" {
		return false
	}
	direction, ok := wholeNumber(elements[0].Value())
	return ok && direction == 1
}

// encodeAbsent writes the block of an object declared absent: absent = true,
// and the collection of an index. An export of a database writes none,
// since every object it reads exists.
func encodeAbsent(subject model.Subject) *protocol.SourceBlock {
	blocks := map[string]string{model.KindCollection: CollectionBlock, model.KindView: ViewBlock, model.KindIndex: IndexBlock}
	w := newWriter(blocks[subject.Kind], subject.Name)
	if subject.Kind == model.KindIndex {
		w.text("collection", subject.Collection)
	}
	w.flag(absentAttribute, true)
	return w.block
}

func encodeView(subject model.Subject, options bson.Raw) (*protocol.SourceBlock, error) {
	w := newWriter(ViewBlock, subject.Name)
	w.text("view_on", options.Lookup("viewOn").StringValue())
	pipeline, err := codec.FormatIndentedArray(options.Lookup("pipeline").Array())
	if err != nil {
		return nil, err
	}
	w.text("pipeline", pipeline)
	if collation, ok := options.Lookup("collation").DocumentOK(); ok {
		if err := w.child(collationChild).fields(collation, collationAttributes, "collation"); err != nil {
			return nil, err
		}
	}
	return w.block, nil
}

func encodeIndex(subject model.Subject, spec bson.Raw) (*protocol.SourceBlock, error) {
	w := newWriter(IndexBlock, subject.Name)
	w.text("collection", subject.Collection)
	elements, err := spec.Elements()
	if err != nil {
		return nil, err
	}
	for _, element := range elements {
		if err := indexField(w, element.Key(), element.Value()); err != nil {
			return nil, err
		}
	}
	return w.block, nil
}

var indexDocuments = map[string]string{"partialFilterExpression": "partial_filter", "wildcardProjection": "wildcard_projection", "weights": "weights"}

func indexField(w *writer, key string, v bson.RawValue) error {
	switch key {
	case "name":
	case "key":
		return keyBlocks(w, v.Document())
	case "unique", "sparse", "hidden":
		if v.Boolean() {
			w.flag(key, true)
		}
	case "partialFilterExpression", "wildcardProjection", "weights":
		return w.document(indexDocuments[key], v)
	case "default_language", "language_override":
		if v.Type != bson.TypeString {
			return fmt.Errorf("%w: index option %s, which is not a string", errLoss, key)
		}
		w.text(key, v.StringValue())
	case "expireAfterSeconds":
		return w.number("ttl_seconds", v)
	case "collation":
		return w.child(collationChild).fields(v.Document(), collationAttributes, "collation")
	default:
		return fmt.Errorf("%w: index option %s", errLoss, key)
	}
	return nil
}

// keyBlocks writes one key block per field of a key pattern, in order.
func keyBlocks(w *writer, key bson.Raw) error {
	elements, err := key.Elements()
	if err != nil {
		return err
	}
	for _, element := range elements {
		kind, err := keyKind(element.Key(), element.Value())
		if err != nil {
			return err
		}
		child := w.child(keyChild)
		child.text("path", element.Key())
		child.text("kind", kind)
	}
	return nil
}

func keyKind(path string, v bson.RawValue) (string, error) {
	if v.Type == bson.TypeString && slices.Contains(keyTypes, v.StringValue()) {
		return v.StringValue(), nil
	}
	direction, ok := wholeNumber(v)
	wildcard := path == "$**" || strings.HasSuffix(path, ".$**")
	switch {
	case ok && direction == 1 && wildcard:
		return keyWildcard, nil
	case ok && direction == 1:
		return keyAscending, nil
	case ok && direction == -1:
		return keyDescending, nil
	default:
		return "", fmt.Errorf("%w: key %s, whose value is neither 1, -1 nor a key kind", errLoss, path)
	}
}

// wholeNumber reads a BSON number that holds a whole value.
func wholeNumber(v bson.RawValue) (int64, bool) {
	switch v.Type {
	case bson.TypeInt32:
		return int64(v.Int32()), true
	case bson.TypeInt64:
		return v.Int64(), true
	case bson.TypeDouble:
		d := v.Double()
		if d != float64(int64(d)) {
			return 0, false
		}
		return int64(d), true
	default:
		return 0, false
	}
}
