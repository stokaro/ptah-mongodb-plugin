package hclsource

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// Decoder turns the blocks of HCL documents into desired values. It needs no
// session: a declaration names no database, and binds to the one a session
// selects when it is compared.
type Decoder struct {
	// ProviderID is the provider identifier the value envelopes carry.
	ProviderID string
}

// Decode decodes every document of a request. It refuses the whole request
// at the first declaration it cannot read, naming its position.
func (d Decoder) Decode(request *protocol.DecodeSourceRequest) (*protocol.DecodedSource, error) {
	result := &protocol.DecodedSource{Complete: true}
	for _, document := range request.GetDocuments() {
		decoded, err := d.document(document)
		if err != nil {
			return nil, err
		}
		result.Documents = append(result.Documents, decoded)
	}
	return result, nil
}

// declared is one decoded object and where it was declared.
type declared struct {
	subject model.Subject
	at      string
}

func (d Decoder) document(document *protocol.SourceDocument) (*protocol.DecodedSourceDocument, error) {
	if document.GetFormat() != protocol.SourceDocument_HCL {
		return nil, fmt.Errorf("%w: %s: the MongoDB engine reads HCL documents only", ErrSource, document.GetFile())
	}
	decoded := &protocol.DecodedSourceDocument{Id: document.GetId(), Coverage: &protocol.ModelCoverage{Representation: protocol.ValueInput_DESIRED}}
	for _, m := range document.GetModels() {
		decoded.Coverage.Kinds = append(decoded.Coverage.Kinds, &protocol.ModelKindCoverage{
			Model: proto.CloneOf(m), Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_COMPLETE},
		})
	}
	var seen []declared
	for _, fragment := range document.GetFragments() {
		object, err := decodeFragment(document.GetFile(), fragment)
		if err != nil {
			return nil, err
		}
		subject, payload, b := object.subject, object.payload, object.block
		at := position(document.GetFile(), fragment.GetBlock().GetSpan())
		if err := collides(seen, subject, b); err != nil {
			return nil, err
		}
		seen = append(seen, declared{subject: subject, at: at})
		envelope := values.Envelope(d.ProviderID, protocol.ValueInput_DESIRED, subject.Kind, subject, payload)
		normalized, err := values.Normalize(&protocol.ValueInput{Id: fragment.GetId(), Representation: protocol.ValueInput_DESIRED, Value: envelope})
		if err != nil {
			return nil, b.fail("%s", firstLine(err))
		}
		decoded.Fragments = append(decoded.Fragments, &protocol.DecodedSourceFragment{Id: fragment.GetId(), Values: []*protocol.SourceModelValue{{
			Placement: protocol.SourceModelValue_NATIVE_OBJECT, Value: normalized,
			// The trace names the block; the host resolves its span.
			Source: &protocol.SourceTrace{DocumentId: document.GetId(), FragmentId: fragment.GetId(), Root: protocol.SourceTrace_CONTENT},
		}}})
		decoded.Coverage.Subjects = append(decoded.Coverage.Subjects, &protocol.ModelSubjectCoverage{
			Kind: subject.Kind, Subject: subject.Reference(), NormalizedSubject: subject.Reference(),
			Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_COMPLETE},
		})
	}
	return decoded, nil
}

// collides refuses a second declaration of an object, and a collection and a
// view of one name: they share a namespace.
func collides(seen []declared, subject model.Subject, b *block) error {
	for _, earlier := range seen {
		same := earlier.subject == subject
		shared := subject.Kind != model.KindIndex && earlier.subject.Kind != model.KindIndex && earlier.subject.Name == subject.Name
		if same || shared {
			return b.fail("%s is declared at %s too", subject, earlier.at)
		}
	}
	return nil
}

// fragmentObject is the object a fragment declares: its subject, its
// payload and the block that declares it.
type fragmentObject struct {
	subject model.Subject
	payload []byte
	block   *block
}

func decodeFragment(file string, fragment *protocol.SourceFragment) (fragmentObject, error) {
	source := fragment.GetBlock()
	if source == nil || fragment.GetHclBlock() == nil {
		return fragmentObject{}, fmt.Errorf("%w: %s: a fragment carries no claimed HCL block", ErrSource, file)
	}
	var labels []string
	for _, label := range source.GetLabels() {
		labels = append(labels, label.GetValue())
	}
	b := newBlock(file, source, source.GetType(), strings.Join(labels, "."))
	if len(labels) == 0 || slices.Contains(labels, "") {
		return fragmentObject{}, b.fail("a block names its object with one label")
	}
	var (
		subject model.Subject
		payload []byte
		err     error
	)
	switch source.GetType() {
	case CollectionBlock:
		subject = model.Subject{Kind: model.KindCollection, Name: b.name}
		payload, err = decodeCollection(b)
	case ViewBlock:
		subject = model.Subject{Kind: model.KindView, Name: b.name}
		payload, err = decodeView(b)
	case IndexBlock:
		subject, payload, err = decodeIndex(b)
	default:
		return fragmentObject{}, b.fail("the MongoDB engine claims no %s block", source.GetType())
	}
	if err != nil {
		return fragmentObject{}, err
	}
	if _, err := model.ParseReference(subject.Reference()); err != nil {
		return fragmentObject{}, b.fail("%s", firstLine(err))
	}
	if model.ProtectedCollection(subject.Namespace()) {
		return fragmentObject{}, b.fail("%q is a namespace MongoDB manages; a schema declares none", subject.Namespace())
	}
	if model.StorageCollection(subject.Namespace()) != model.NoStorage {
		return fragmentObject{}, b.fail("%q holds the provider's migration state; a schema declares none", subject.Namespace())
	}
	return fragmentObject{subject: subject, payload: payload, block: b}, nil
}

func decodeCollection(b *block) ([]byte, error) {
	var options bson.D
	if validator, ok, err := b.document("validator"); err != nil {
		return nil, err
	} else if ok {
		options = append(options, bson.E{Key: "validator", Value: validator})
	}
	for _, f := range []attributeField{{"validation_level", "validationLevel", str}, {"validation_action", "validationAction", str}} {
		value, ok, err := b.text(f.hcl)
		if err != nil {
			return nil, err
		}
		if ok {
			options = append(options, bson.E{Key: f.bson, Value: value})
		}
	}
	capped, err := cappedOptions(b)
	if err != nil {
		return nil, err
	}
	options = append(options, capped...)
	children, err := collectionChildren(b)
	if err != nil {
		return nil, err
	}
	options = append(options, children...)
	if seconds, ok, err := b.integer("expire_after_seconds", 0, math.MaxInt32); err != nil {
		return nil, err
	} else if ok {
		options = append(options, bson.E{Key: "expireAfterSeconds", Value: seconds})
	}
	if images, ok, err := b.flag("change_stream_pre_and_post_images"); err != nil {
		return nil, err
	} else if ok {
		options = append(options, bson.E{Key: "changeStreamPreAndPostImages", Value: bson.D{{Key: "enabled", Value: images}}})
	}
	for _, f := range []attributeField{{"storage_engine", "storageEngine", str}, {"index_option_defaults", "indexOptionDefaults", str}} {
		doc, ok, err := b.document(f.hcl)
		if err != nil {
			return nil, err
		}
		if ok {
			options = append(options, bson.E{Key: f.bson, Value: doc})
		}
	}
	return model.Collection{Options: marshal(options)}.Payload()
}

// maxCappedSize is the bound collMod and create put on a capped size: less
// than 1e15 bytes.
const maxCappedSize = 1e15 - 1

func cappedOptions(b *block) (bson.D, error) {
	var options bson.D
	capped, isCapped, err := b.flag("capped")
	if err != nil {
		return nil, err
	}
	if isCapped && capped {
		options = append(options, bson.E{Key: "capped", Value: true})
	}
	size, hasSize, err := b.integer("size", 1, maxCappedSize)
	if err != nil {
		return nil, err
	}
	limit, hasMax, err := b.integer("max", 1, math.MaxInt32)
	if err != nil {
		return nil, err
	}
	if (hasSize || hasMax) && !capped {
		return nil, b.fail("size and max belong to a capped collection; set capped = true")
	}
	if capped && !hasSize {
		return nil, b.failAt("capped", "a capped collection needs its size in bytes")
	}
	if hasSize {
		options = append(options, bson.E{Key: "size", Value: size})
	}
	if hasMax {
		options = append(options, bson.E{Key: "max", Value: limit})
	}
	return options, nil
}

func collectionChildren(b *block) (bson.D, error) {
	var options bson.D
	collation, err := decodeCollation(b)
	if err != nil {
		return nil, err
	}
	if collation != nil {
		options = append(options, bson.E{Key: "collation", Value: collation})
	}
	clustered, err := b.child(clusteredChild)
	if err != nil {
		return nil, err
	}
	if clustered != nil {
		index := bson.D{{Key: "key", Value: bson.D{{Key: "_id", Value: int32(1)}}}, {Key: "unique", Value: true}}
		if name, ok, err := clustered.text("name"); err != nil {
			return nil, err
		} else if ok {
			index = append(index, bson.E{Key: "name", Value: name})
		}
		options = append(options, bson.E{Key: "clusteredIndex", Value: index})
	}
	series, err := b.child(timeSeries)
	if err != nil {
		return nil, err
	}
	if series != nil {
		fields, err := series.fields(timeSeriesAttributes, func(string) (int64, int64) { return 1, math.MaxInt32 })
		if err != nil {
			return nil, err
		}
		if !series.has("time_field") {
			return nil, series.fail("a timeseries block names its time_field")
		}
		options = append(options, bson.E{Key: "timeseries", Value: fields})
	}
	return options, nil
}

func decodeCollation(b *block) (bson.D, error) {
	child, err := b.child(collationChild)
	if child == nil || err != nil {
		return nil, err
	}
	fields, err := child.fields(collationAttributes, func(string) (int64, int64) { return 1, 5 })
	if err != nil {
		return nil, err
	}
	if !child.has("locale") {
		return nil, child.fail("a collation names its locale")
	}
	return fields, nil
}

func decodeView(b *block) ([]byte, error) {
	viewOn, ok, err := b.text("view_on")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, b.fail("a view names the collection or view it reads in view_on")
	}
	pipeline := bson.RawArray(emptyArray)
	if declared, ok, err := b.array("pipeline"); err != nil {
		return nil, err
	} else if ok {
		pipeline = declared
	}
	// A bson.RawArray marshals as binary data; the raw value keeps it an
	// array.
	options := bson.D{{Key: "viewOn", Value: viewOn}, {Key: "pipeline", Value: bson.RawValue{Type: bson.TypeArray, Value: pipeline}}}
	collation, err := decodeCollation(b)
	if err != nil {
		return nil, err
	}
	if collation != nil {
		options = append(options, bson.E{Key: "collation", Value: collation})
	}
	if _, err := model.ViewDependencies(marshal(options)); err != nil {
		return nil, b.failAt("pipeline", "%s", firstLine(err))
	}
	return model.View{Options: marshal(options)}.Payload()
}

// emptyArray is the BSON encoding of an empty array.
var emptyArray = []byte{5, 0, 0, 0, 0}

func decodeIndex(b *block) (model.Subject, []byte, error) {
	collection, ok, err := b.text("collection")
	if err != nil {
		return model.Subject{}, nil, err
	}
	if !ok {
		return model.Subject{}, nil, b.fail("an index names its collection")
	}
	subject := model.Subject{Kind: model.KindIndex, Collection: collection, Name: b.name}
	key, err := decodeKey(b)
	if err != nil {
		return model.Subject{}, nil, err
	}
	spec := bson.D{{Key: "key", Value: key}, {Key: "name", Value: b.name}}
	for _, f := range []attributeField{{"unique", "unique", flag}, {"sparse", "sparse", flag}, {"hidden", "hidden", flag}} {
		value, ok, err := b.flag(f.hcl)
		if err != nil {
			return model.Subject{}, nil, err
		}
		if ok && value {
			spec = append(spec, bson.E{Key: f.bson, Value: true})
		}
	}
	options, err := indexOptions(b)
	if err != nil {
		return model.Subject{}, nil, err
	}
	spec = append(spec, options...)
	payload, err := model.Index{Spec: marshal(spec)}.Payload()
	return subject, payload, err
}

func indexOptions(b *block) (bson.D, error) {
	var spec bson.D
	for _, f := range []attributeField{{"partial_filter", "partialFilterExpression", str}, {"wildcard_projection", "wildcardProjection", str}, {"weights", "weights", str}} {
		doc, ok, err := b.document(f.hcl)
		if err != nil {
			return nil, err
		}
		if ok {
			spec = append(spec, bson.E{Key: f.bson, Value: doc})
		}
	}
	for _, f := range []attributeField{{"default_language", "default_language", str}, {"language_override", "language_override", str}} {
		value, ok, err := b.text(f.hcl)
		if err != nil {
			return nil, err
		}
		if ok {
			spec = append(spec, bson.E{Key: f.bson, Value: value})
		}
	}
	if seconds, ok, err := b.integer("ttl_seconds", 0, math.MaxInt32); err != nil {
		return nil, err
	} else if ok {
		spec = append(spec, bson.E{Key: "expireAfterSeconds", Value: int32(seconds)}) // #nosec G115 -- integer bounds seconds to [0, MaxInt32]
	}
	collation, err := decodeCollation(b)
	if err != nil {
		return nil, err
	}
	if collation != nil {
		spec = append(spec, bson.E{Key: "collation", Value: collation})
	}
	return spec, nil
}

// decodeKey reads the key blocks, in order, into a key pattern.
func decodeKey(b *block) (bson.D, error) {
	keys := b.children(keyChild)
	if len(keys) == 0 {
		return nil, b.fail("an index declares its key with key blocks, one per field, in order")
	}
	var key bson.D
	for _, k := range keys {
		path, ok, err := k.text("path")
		if err != nil {
			return nil, err
		}
		if !ok || path == "" {
			return nil, k.fail("a key block names its path")
		}
		kind, ok, err := k.text("kind")
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, k.failAt("path", "a key block names its kind")
		}
		value, err := keyValue(k, path, kind)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(key, func(e bson.E) bool { return e.Key == path }) {
			return nil, k.failAt("path", "path %q is keyed twice", path)
		}
		key = append(key, bson.E{Key: path, Value: value})
	}
	return key, nil
}

func keyValue(k *block, path, kind string) (any, error) {
	wildcard := path == "$**" || strings.HasSuffix(path, ".$**")
	switch {
	case kind == keyWildcard && wildcard:
		return int32(1), nil
	case kind == keyWildcard:
		return nil, k.failAt("path", "a wildcard key's path is $** or ends with .$**")
	case kind == keyAscending:
		return int32(1), nil
	case kind == keyDescending:
		return int32(-1), nil
	case slices.Contains(keyTypes, kind) && !wildcard:
		return kind, nil
	default:
		return nil, k.failAt("kind", "kind is one of %s, %s, %s, hashed, text, 2dsphere or 2d, and a $** path takes wildcard, ascending or descending",
			keyAscending, keyDescending, keyWildcard)
	}
}

// marshal encodes a document the decoder built from checked values.
func marshal(d bson.D) bson.Raw {
	if d == nil {
		d = bson.D{}
	}
	raw, err := bson.Marshal(d)
	if err != nil {
		panic(fmt.Sprintf("hclsource: marshaling a built document: %v", err))
	}
	return raw
}
