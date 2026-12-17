package hclsource_test

import (
	"fmt"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/compare"
	"github.com/stokaro/ptah-mongodb-plugin/internal/hclsource"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// encode writes values as HCL and checks the reply against the SDK's rules.
func encode(c *qt.C, normalized []*protocol.NormalizedValue) *protocol.EncodedSource {
	c.Helper()
	req := &protocol.EncodeSourceRequest{Engine: model.Engine, TargetFeatures: targetFeatures, Format: protocol.SourceDocument_HCL}
	for _, value := range normalized {
		req.Values = append(req.Values, &protocol.EncodeSourceValue{Placement: protocol.SourceModelValue_NATIVE_OBJECT, Value: value})
	}
	c.Assert(provider.ValidateEncodeSourceRequest(backend.Description(), req), qt.IsNil)
	result, err := hclsource.Encode(req)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateEncodedSource(backend.Description(), req, result), qt.IsNil)
	return result
}

// positioned gives every part of an encoded block a position, one line each,
// as the host's reader would after writing and reading the file.
func positioned(b *protocol.SourceBlock, line *uint32) *protocol.SourceBlock {
	b.Span = at(*line, 1)
	for i, label := range b.GetLabels() {
		label.Span = at(*line, uint32(20+10*i)) // #nosec G115 -- a block has one or two labels
	}
	for _, e := range b.GetAttributes().GetEntries() {
		*line++
		e.KeySpan, e.Value.Span = at(*line, 3), at(*line, 15)
	}
	for _, child := range b.GetChildren() {
		*line++
		positioned(child, line)
	}
	*line++
	return b
}

// readBack decodes what Encode wrote.
func readBack(c *qt.C, encoded *protocol.EncodedSource) []*protocol.NormalizedValue {
	c.Helper()
	line := uint32(1)
	var blocks []*protocol.SourceBlock
	for _, fragment := range encoded.GetFragments() {
		blocks = append(blocks, positioned(fragment.GetFragment().GetBlock(), &line))
	}
	return decoded(decode(c, blocks...))
}

// declared is a schema that uses every block, attribute and child the
// engine claims.
func declared() []*protocol.SourceBlock {
	key := func(line uint32, path, kind string) *protocol.SourceBlock {
		return child("key", line, entry{"path", text(path)}, entry{"kind", text(kind)})
	}
	return []*protocol.SourceBlock{
		block(hclsource.CollectionBlock, "users", 1, []entry{
			{"validator", text(strictValidator)}, {"validation_level", text("strict")}, {"validation_action", text("error")},
			{"change_stream_pre_and_post_images", boolean(true)}, {"storage_engine", text(`{"wiredTiger": {"configString": "block_compressor=zstd"}}`)},
			{"index_option_defaults", text(`{"storageEngine": {"wiredTiger": {}}}`)},
		}, child("collation", 8, entry{"locale", text("en")}, entry{"case_level", boolean(true)}, entry{"case_first", text("upper")},
			entry{"strength", number("3")}, entry{"numeric_ordering", boolean(true)}, entry{"alternate", text("shifted")},
			entry{"max_variable", text("punct")}, entry{"normalization", boolean(false)}, entry{"backwards", boolean(false)})),
		block(hclsource.CollectionBlock, "log", 20, []entry{{"capped", boolean(true)}, {"size", number("4096")}, {"max", number("100")}}),
		block(hclsource.CollectionBlock, "events", 25, []entry{{"expire_after_seconds", number("86400")}}, child("clustered_index", 27, entry{"name", text("by_id")})),
		block(hclsource.CollectionBlock, "weather", 30, nil, child("timeseries", 31, entry{"time_field", text("at")}, entry{"meta_field", text("sensor")},
			entry{"bucket_max_span_seconds", number("3600")}, entry{"bucket_rounding_seconds", number("3600")})),
		block(hclsource.ViewBlock, "adults", 40, []entry{{"view_on", text("users")}, {"pipeline", text(`[{"$match": {"age": {"$gte": {"$numberInt": "18"}}}}, {"$lookup": {"from": "orders", "localField": "_id", "foreignField": "user", "as": "orders"}}]`)}},
			child("collation", 43, entry{"locale", text("fr")})),
		block(hclsource.IndexBlock, "email_1", 50, []entry{{"collection", text("users")}, {"unique", boolean(true)}, {"sparse", boolean(true)},
			{"partial_filter", text(`{"email": {"$exists": true}}`)}}, key(55, "email", "ascending"), child("collation", 58, entry{"locale", text("en")}, entry{"strength", number("2")})),
		block(hclsource.IndexBlock, "recent", 60, []entry{{"collection", text("users")}, {"hidden", boolean(true)}, {"ttl_seconds", number("3600")}}, key(64, "seen", "descending")),
		block(hclsource.IndexBlock, "search", 70, []entry{{"collection", text("users")}, {"weights", text(`{"bio": {"$numberInt": "3"}}`)},
			{"default_language", text("german")}, {"language_override", text("lang")}}, key(75, "region", "ascending"), key(78, "bio", "text")),
		block(hclsource.IndexBlock, "any", 80, []entry{{"collection", text("users")}, {"wildcard_projection", text(`{"secret": {"$numberInt": "0"}}`)}}, key(83, "$**", "wildcard")),
		block(hclsource.IndexBlock, "spread", 85, []entry{{"collection", text("users")}}, key(87, "shard", "hashed"), key(90, "where", "2dsphere")),
	}
}

// Encoding what a schema declares and decoding the result gives the same
// objects: every block, attribute and child the engine claims survives.
func TestEncode_RoundTrip(t *testing.T) {
	c := testcheck.New(t)
	schema := decoded(decode(c, declared()...))

	encoded := encode(c, schema)

	c.Assert(encoded.GetLosses(), qt.HasLen, 0)
	c.Assert(encoded.GetFragments(), qt.HasLen, len(schema))
	c.Assert(projections(c, readBack(c, encoded)), qt.DeepEquals, projections(c, schema))
}

// What a collection declaration owns besides its options, all its indexes
// and the collection it is renamed from, is written back and reads back
// whole; the canonical projection, which compares options alone, cannot
// show it.
func TestEncode_Ownership(t *testing.T) {
	c := testcheck.New(t)
	schema := decoded(decode(c, block(hclsource.CollectionBlock, "people", 1, []entry{{"indexes", text("all")}, {"renamed_from", text("users")}})))

	encoded := encode(c, schema)

	var attributes []string
	for _, e := range encoded.GetFragments()[0].GetFragment().GetBlock().GetAttributes().GetEntries() {
		attributes = append(attributes, e.GetKey()+" = "+e.GetValue().GetText())
	}
	c.Assert(attributes, qt.DeepEquals, []string{"indexes = all", "renamed_from = users"})
	back := readBack(c, encoded)
	c.Assert(canonical(c, back[0].GetValue().GetPayload()), qt.Equals, canonical(c, schema[0].GetValue().GetPayload()))
}

// A value that declares its object absent is written as absent = true, with
// the collection of an index, and reads back as the same absent value.
func TestEncode_Absent(t *testing.T) {
	c := testcheck.New(t)
	schema := decoded(decode(c,
		block(hclsource.CollectionBlock, "logs", 1, []entry{{"absent", boolean(true)}}),
		block(hclsource.ViewBlock, "active", 3, []entry{{"absent", boolean(true)}}),
		block(hclsource.IndexBlock, "email_1", 5, []entry{{"collection", text("users")}, {"absent", boolean(true)}}),
	))

	encoded := encode(c, schema)

	var blocks []string
	for _, fragment := range encoded.GetFragments() {
		b := fragment.GetFragment().GetBlock()
		line := b.GetType() + " " + b.GetLabels()[0].GetValue()
		for _, e := range b.GetAttributes().GetEntries() {
			line += fmt.Sprintf(" %s=%s%t", e.GetKey(), e.GetValue().GetText(), e.GetValue().GetBoolean())
		}
		blocks = append(blocks, line)
	}
	c.Assert(blocks, qt.DeepEquals, []string{
		"mongodb_collection logs absent=true", "mongodb_view active absent=true", "mongodb_index email_1 collection=usersfalse absent=true",
	})
	c.Assert(projections(c, readBack(c, encoded)), qt.DeepEquals, projections(c, schema))
}

// Documents are written as indented canonical Extended JSON, which the
// host's writer can spell as a heredoc, and a pipeline keeps its order.
func TestEncode_Documents(t *testing.T) {
	c := testcheck.New(t)
	view := decoded(decode(c, declared()[4]))

	encoded := encode(c, view)

	attributes := encoded.GetFragments()[0].GetFragment().GetBlock().GetAttributes().GetEntries()
	c.Assert(attributes[1].GetKey(), qt.Equals, "pipeline")
	c.Assert(attributes[1].GetValue().GetText(), qt.Equals, `[
  {
    "$match": {
      "age": {
        "$gte": {
          "$numberInt": "18"
        }
      }
    }
  },
  {
    "$lookup": {
      "from": "orders",
      "localField": "_id",
      "foreignField": "user",
      "as": "orders"
    }
  }
]
`)
}

// observed builds the observed value of subject from its listCollections or
// listIndexes document, as inspection reports it.
func observed(c *qt.C, subject model.Subject, payload func(bson.Raw) ([]byte, error), text string) *protocol.NormalizedValue {
	c.Helper()
	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)
	c.Assert(err, qt.IsNil)
	raw, err := payload(doc)
	c.Assert(err, qt.IsNil)
	value, err := values.Normalize(&protocol.ValueInput{Id: subject.String(), Representation: protocol.ValueInput_OBSERVED,
		Value: values.Envelope(backend.ProviderID, protocol.ValueInput_OBSERVED, subject.Kind, subject, raw)})
	c.Assert(err, qt.IsNil)
	return value
}

func observedCollection(options bson.Raw) ([]byte, error) {
	return model.Collection{Options: options, Observed: &model.CollectionObservation{Type: "collection", UUID: make([]byte, 16)}}.Payload()
}

func observedIndex(spec bson.Raw) ([]byte, error) { return model.Index{Spec: spec}.Payload() }

func observedView(options bson.Raw) ([]byte, error) { return model.View{Options: options}.Payload() }

// A live database exports to HCL that decodes to objects the comparer finds
// equal to the database: what the server generates, index versions, a text
// index's stored key and a collation's ICU version, is left out of the export
// and makes no difference. A pending prepareUnique is left out too, so the
// comparison plans to clear it: it is a step of an unfinished conversion,
// never a declaration. An index the server stores without a collation on a
// collection with a default one has the simple collation, and the export
// says so. The _id index, a clustered index and the indexes of a
// time-series collection get no block of their own, each reported as a loss
// that says why.
func TestEncode_ExportReadsBackEqual(t *testing.T) {
	c := testcheck.New(t)
	collection := func(name string) model.Subject {
		return model.Subject{Kind: model.KindCollection, Database: "app", Name: name}
	}
	index := func(collection, name string) model.Subject {
		return model.Subject{Kind: model.KindIndex, Database: "app", Collection: collection, Name: name}
	}
	view := model.Subject{Kind: model.KindView, Database: "app", Name: "adults"}
	read := []*protocol.NormalizedValue{
		observed(c, collection("users"), observedCollection, `{"validator": `+strictValidator+`, "validationLevel": "moderate"}`),
		observed(c, collection("people"), observedCollection, `{"collation": {"locale": "fr", "caseLevel": false, "caseFirst": "off", "strength": {"$numberInt": "2"}, "numericOrdering": false, `+
			`"alternate": "non-ignorable", "maxVariable": "punct", "normalization": false, "backwards": false, "version": "57.1"}}`),
		observed(c, collection("events"), observedCollection, `{"clusteredIndex": {"v": {"$numberInt": "2"}, "key": {"_id": {"$numberInt": "1"}}, "name": "_id_", "unique": true}}`),
		observed(c, index("people", "_id_"), observedIndex, `{"v": {"$numberInt": "2"}, "key": {"_id": {"$numberInt": "1"}}, "name": "_id_", `+
			`"collation": {"locale": "fr", "caseLevel": false, "caseFirst": "off", "strength": {"$numberInt": "2"}, "numericOrdering": false, `+
			`"alternate": "non-ignorable", "maxVariable": "punct", "normalization": false, "backwards": false, "version": "57.1"}}`),
		observed(c, index("people", "simple_1"), observedIndex, `{"v": {"$numberInt": "2"}, "key": {"y": {"$numberInt": "1"}}, "name": "simple_1"}`),
		observed(c, index("users", "bio_text"), observedIndex, `{"v": {"$numberInt": "2"}, "key": {"_fts": "text", "_ftsx": {"$numberInt": "1"}}, "name": "bio_text", `+
			`"weights": {"bio": {"$numberInt": "1"}}, "default_language": "english", "language_override": "language", "textIndexVersion": {"$numberInt": "3"}}`),
		observed(c, index("users", "email_1"), observedIndex, `{"v": {"$numberInt": "2"}, "key": {"email": {"$numberDouble": "1.0"}}, "name": "email_1", "prepareUnique": true}`),
		observed(c, view, observedView, `{"viewOn": "users", "pipeline": [{"$match": {"age": {"$gte": {"$numberInt": "18"}}}}]}`),
		observed(c, index("events", "_id_"), observedIndex, `{"v": {"$numberInt": "2"}, "key": {"_id": {"$numberInt": "1"}}, "name": "_id_", "unique": true, "clustered": true}`),
		observed(c, index("users", "_id_"), observedIndex, `{"v": {"$numberInt": "2"}, "key": {"_id": {"$numberInt": "1"}}, "name": "_id_"}`),
		observed(c, collection("weather"), observedTimeSeries, `{"timeseries": {"timeField": "t", "metaField": "m", "granularity": "seconds", "bucketMaxSpanSeconds": {"$numberInt": "3600"}}}`),
		observed(c, index("weather", "m_1_t_1"), observedIndex, `{"v": {"$numberInt": "2"}, "key": {"m": {"$numberInt": "1"}, "t": {"$numberInt": "1"}}, "name": "m_1_t_1"}`),
	}
	var desired []*protocol.NormalizedValue
	for _, value := range read {
		converted, err := values.Convert(backend.ProviderID, protocol.ValueInput_OBSERVED, protocol.ValueInput_DESIRED, value)
		c.Assert(err, qt.IsNil)
		desired = append(desired, converted)
	}

	exported := readBack(c, encode(c, desired))
	result, err := compare.Comparer{ProviderID: backend.ProviderID}.Compare(comparison(c, exported, read))

	c.Assert(err, qt.IsNil)
	c.Assert(result.GetUndecided(), qt.HasLen, 0)
	c.Assert(result.GetChanges(), qt.HasLen, 1)
	c.Assert(result.GetChanges()[0].GetSubject().GetName().GetNormalized(), qt.Equals, "email_1")
	c.Assert(lossMessages(encode(c, desired)), qt.DeepEquals, []string{
		`index "_id_" on collection "people": the _id index comes with its collection`,
		`index "_id_" on collection "events": the clustered index is the collection's clusteredIndex option, which its clustered_index block declares`,
		`index "_id_" on collection "users": the _id index comes with its collection`,
		`index "m_1_t_1" on collection "weather": indexes of a time-series collection are not managed: the provider neither creates nor changes them`,
	})
}

func lossMessages(encoded *protocol.EncodedSource) []string {
	var out []string
	for _, loss := range encoded.GetLosses() {
		out = append(out, loss.GetMessage())
	}
	return out
}

func observedTimeSeries(options bson.Raw) ([]byte, error) {
	return model.Collection{Options: options, Observed: &model.CollectionObservation{Type: "timeseries", UUID: make([]byte, 16)}}.Payload()
}

// comparison builds a comparison of desired and current values in the
// database app, read whole.
func comparison(c *qt.C, desired, current []*protocol.NormalizedValue) *protocol.CompareModelsRequest {
	c.Helper()
	state := func(representation protocol.ValueInput_Representation, normalized []*protocol.NormalizedValue) *protocol.ComparisonState {
		s := &protocol.ComparisonState{Representation: representation, Coverage: &protocol.ComparisonCoverage{}}
		for _, kind := range model.ObjectKinds {
			s.Coverage.Kinds = append(s.Coverage.Kinds, &protocol.ComparisonKindCoverage{Model: model.Model(kind, representation),
				Sources: []*protocol.ComparisonKnowledgeSource{{Outside: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_COMPLETE}}}})
		}
		for _, value := range normalized {
			subject, err := model.ParseReference(value.GetValue().GetOwner())
			c.Assert(err, qt.IsNil)
			s.Records = append(s.Records, &protocol.ComparisonRecord{Kind: subject.Kind, Subject: subject.Local().Identity(), Value: value})
		}
		return s
	}
	return &protocol.CompareModelsRequest{
		Engine: model.Engine, ComparisonId: backend.ComparisonID, Kinds: model.ObjectKinds, DatabasePath: "app",
		Desired: state(protocol.ValueInput_DESIRED, desired), Current: state(protocol.ValueInput_OBSERVED, current),
	}
}

// A value a block cannot hold whole is reported as a loss and not written.
func TestEncode_Losses(t *testing.T) {
	c := testcheck.New(t)
	subject := model.Subject{Kind: model.KindIndex, Collection: "places", Name: "grid"}
	raw, err := model.Index{Spec: bson.Raw(mustMarshal(c, bson.D{{Key: "key", Value: bson.D{{Key: "at", Value: "2d"}}}, {Key: "name", Value: "grid"}, {Key: "bits", Value: int32(20)}}))}.Payload()
	c.Assert(err, qt.IsNil)
	value, err := values.Normalize(&protocol.ValueInput{Id: "grid", Representation: protocol.ValueInput_DESIRED,
		Value: values.Envelope(backend.ProviderID, protocol.ValueInput_DESIRED, subject.Kind, subject, raw)})
	c.Assert(err, qt.IsNil)

	encoded := encode(c, []*protocol.NormalizedValue{value})

	c.Assert(encoded.GetFragments(), qt.HasLen, 0)
	c.Assert(encoded.GetLosses(), qt.CmpEquals(protocmp.Transform()), []*protocol.EncodeLoss{{ValueId: "grid", Message: fmt.Sprintf("%s: the HCL blocks cannot hold: index option bits", subject)}})
}

func mustMarshal(c *qt.C, d bson.D) []byte {
	c.Helper()
	raw, err := bson.Marshal(d)
	c.Assert(err, qt.IsNil)
	return raw
}
