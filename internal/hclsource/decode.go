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

// declared is one decoded object, where it was declared, and what it says
// beside its definition: that it must not exist, or the collection it is
// renamed from.
type declared struct {
	subject     model.Subject
	at          string
	block       *block
	absent      bool
	renamedFrom string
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
		seen = append(seen, declared{subject: subject, at: at, block: b, absent: object.absent, renamedFrom: object.renamedFrom})
		if object.absent {
			// No value: the fragment declares that the object does not
			// exist, which its subject's knowledge states.
			decoded.Fragments = append(decoded.Fragments, &protocol.DecodedSourceFragment{Id: fragment.GetId()})
			decoded.Coverage.Subjects = append(decoded.Coverage.Subjects, &protocol.ModelSubjectCoverage{
				Kind: subject.Kind, Subject: subject.Reference(), NormalizedSubject: subject.Reference(),
				Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_ABSENT},
			})
			continue
		}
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
	if err := consistent(seen); err != nil {
		return nil, err
	}
	return decoded, nil
}

// consistent refuses declarations of one document that contradict each
// other: an index on a collection declared absent, and a rename from a
// collection or view the document declares, or from one another collection
// is renamed from too.
func consistent(seen []declared) error {
	absent := make(map[string]bool)
	declaredNames := make(map[string]bool)
	for _, d := range seen {
		if d.subject.Kind == model.KindIndex {
			continue
		}
		declaredNames[d.subject.Name] = true
		if d.absent && d.subject.Kind == model.KindCollection {
			absent[d.subject.Name] = true
		}
	}
	sources := make(map[string]declared)
	for _, d := range seen {
		switch {
		case d.subject.Kind == model.KindIndex && !d.absent && absent[d.subject.Collection]:
			return d.block.failAt("collection", "collection %q is declared absent, so no index of it can exist", d.subject.Collection)
		case d.renamedFrom == "":
		case declaredNames[d.renamedFrom]:
			return d.block.failAt(renamedFromAttribute, "%q is declared in this document; a collection renamed from it cannot be declared beside it", d.renamedFrom)
		default:
			if earlier, twice := sources[d.renamedFrom]; twice {
				return d.block.failAt(renamedFromAttribute, "%q is renamed to %q at %s too", d.renamedFrom, earlier.subject.Name, earlier.at)
			}
			sources[d.renamedFrom] = d
		}
	}
	return nil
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
// payload and the block that declares it. An absent object has no payload.
type fragmentObject struct {
	subject     model.Subject
	payload     []byte
	block       *block
	absent      bool
	renamedFrom string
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
	absent, err := decodeAbsent(b)
	if err != nil {
		return fragmentObject{}, err
	}
	if absent {
		subject, err := absentSubject(b)
		return checkSubject(fragmentObject{subject: subject, block: b, absent: true}, err)
	}
	var (
		subject model.Subject
		payload []byte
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
	object := fragmentObject{subject: subject, payload: payload, block: b}
	if err == nil && subject.Kind == model.KindCollection {
		object.renamedFrom, err = renamedFrom(b, payload)
	}
	return checkSubject(object, err)
}

// checkSubject refuses an object whose subject a schema may not name.
func checkSubject(object fragmentObject, err error) (fragmentObject, error) {
	if err != nil {
		return fragmentObject{}, err
	}
	subject, b := object.subject, object.block
	if _, err := model.ParseReference(subject.Reference()); err != nil {
		return fragmentObject{}, b.fail("%s", firstLine(err))
	}
	if model.ProtectedCollection(subject.Namespace()) {
		return fragmentObject{}, b.fail("%q is a namespace MongoDB manages; a schema declares none", subject.Namespace())
	}
	if model.StorageCollection(subject.Namespace()) != model.NoStorage {
		return fragmentObject{}, b.fail("%q holds the provider's migration state; a schema declares none", subject.Namespace())
	}
	return object, nil
}

// decodeAbsent reads the absent attribute. A block with absent = true
// declares that its object must not exist, so it takes no other attribute,
// but the collection of an index, and no child block; each is refused at
// its position.
func decodeAbsent(b *block) (bool, error) {
	absent, _, err := b.flag(absentAttribute)
	if err != nil || !absent {
		return false, err
	}
	for _, entry := range b.source.GetAttributes().GetEntries() {
		key := entry.GetKey()
		if key == absentAttribute || key == "collection" && b.owner == IndexBlock {
			continue
		}
		return false, b.failAt(key, "an absent %s takes no other attribute%s", shortBlock(b.owner), indexException(b.owner))
	}
	if children := b.source.GetChildren(); len(children) != 0 {
		child := newBlock(b.file, children[0], b.owner, b.name)
		return false, child.fail("an absent %s takes no %s block", shortBlock(b.owner), children[0].GetType())
	}
	return true, nil
}

func indexException(owner string) string {
	if owner == IndexBlock {
		return " but its collection"
	}
	return ""
}

// shortBlock names what a block declares: collection, view or index.
func shortBlock(blockType string) string {
	return strings.TrimPrefix(blockType, "mongodb_")
}

// absentSubject returns the subject of a block declared absent. The _id
// index comes and goes with its collection and is never dropped on its own.
func absentSubject(b *block) (model.Subject, error) {
	switch b.owner {
	case CollectionBlock:
		return model.Subject{Kind: model.KindCollection, Name: b.name}, nil
	case ViewBlock:
		return model.Subject{Kind: model.KindView, Name: b.name}, nil
	case IndexBlock:
		collection, ok, err := b.text("collection")
		if err != nil {
			return model.Subject{}, err
		}
		if !ok {
			return model.Subject{}, b.fail("an index names its collection")
		}
		if b.name == model.IDIndexName {
			return model.Subject{}, b.fail("the %s index comes and goes with its collection; it is never dropped on its own", model.IDIndexName)
		}
		return model.Subject{Kind: model.KindIndex, Collection: collection, Name: b.name}, nil
	default:
		return model.Subject{}, b.fail("the MongoDB engine claims no %s block", b.owner)
	}
}

// renamedFrom returns the collection a declared collection is renamed
// from, which its payload carries, or "".
func renamedFrom(b *block, payload []byte) (string, error) {
	collection, err := model.DecodeCollection(payload, model.Desired)
	if err != nil || collection.RenamedFrom == "" {
		return "", err
	}
	if collection.RenamedFrom == b.name {
		return "", b.failAt(renamedFromAttribute, "names the collection itself")
	}
	return collection.RenamedFrom, nil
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
	collection := model.Collection{Options: marshal(options)}
	if err := ownership(b, &collection); err != nil {
		return nil, err
	}
	return collection.Payload()
}

// ownership reads what a collection declaration owns besides its options:
// all its indexes or the declared ones, and the collection it is renamed
// from. A time-series collection's indexes are not managed and it is not
// renamed, so it takes neither.
func ownership(b *block, collection *model.Collection) error {
	indexes, hasIndexes, err := b.text(indexesAttribute)
	if err != nil {
		return err
	}
	timeSeries := collection.Shape() == model.ShapeTimeSeries
	switch {
	case !hasIndexes:
	case indexes != model.IndexesDeclared && indexes != model.IndexesAll:
		return b.failAt(indexesAttribute, "is %q or %q", model.IndexesDeclared, model.IndexesAll)
	case timeSeries:
		return b.failAt(indexesAttribute, "indexes of a time-series collection are not managed")
	}
	collection.AllIndexes = indexes == model.IndexesAll
	source, renamed, err := b.text(renamedFromAttribute)
	if err != nil || !renamed {
		return err
	}
	if timeSeries {
		return b.failAt(renamedFromAttribute, "the provider does not rename a time-series collection")
	}
	if err := model.ValidateRenameSource(source); err != nil {
		return b.failAt(renamedFromAttribute, "%s", strings.TrimPrefix(firstLine(err), model.ErrDeclaration.Error()+": "))
	}
	collection.RenamedFrom = source
	return nil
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
