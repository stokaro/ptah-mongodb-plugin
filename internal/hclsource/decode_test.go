package hclsource_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/hclsource"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

const strictValidator = `{"$jsonSchema": {"bsonType": "object", "required": ["email"]}}`

// Each block decodes into the payload its object kind carries, with the
// documents it holds parsed as canonical Extended JSON, the key blocks of an
// index in order, and the stages of a pipeline in order. A declared object
// names no database.
func TestDecode_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name  string
		block *protocol.SourceBlock
		want  string
	}{
		{
			"a collection with a validator and a collation",
			block(hclsource.CollectionBlock, "users", 1, []entry{
				{"validator", text(strictValidator)}, {"validation_level", text("moderate")}, {"validation_action", text("warn")},
			}, child("collation", 5, entry{"locale", text("fr")}, entry{"strength", number("2")})),
			`{"options": {"validator": {"$jsonSchema": {"bsonType": "object", "required": ["email"]}}, "validationLevel": "moderate", ` +
				`"validationAction": "warn", "collation": {"locale": "fr", "strength": {"$numberInt": "2"}}}}`,
		},
		{
			"a capped collection",
			block(hclsource.CollectionBlock, "log", 1, []entry{{"capped", boolean(true)}, {"size", number("1048576")}, {"max", number("1000")}}),
			`{"options": {"capped": true, "size": {"$numberLong": "1048576"}, "max": {"$numberLong": "1000"}}}`,
		},
		{
			"a clustered collection that expires documents",
			block(hclsource.CollectionBlock, "events", 1, []entry{{"expire_after_seconds", number("3600")}}, child("clustered_index", 3)),
			`{"options": {"clusteredIndex": {"key": {"_id": {"$numberInt": "1"}}, "unique": true}, "expireAfterSeconds": {"$numberLong": "3600"}}}`,
		},
		{
			"a time-series collection",
			block(hclsource.CollectionBlock, "weather", 1, nil, child("timeseries", 2, entry{"time_field", text("at")}, entry{"meta_field", text("sensor")}, entry{"granularity", text("hours")})),
			`{"options": {"timeseries": {"timeField": "at", "metaField": "sensor", "granularity": "hours"}}}`,
		},
		{
			"a collection whose name the two labels join",
			&protocol.SourceBlock{Type: hclsource.CollectionBlock, Labels: []*protocol.SourceLabel{{Value: "orders", Span: at(1, 20)}, {Value: "archive", Span: at(1, 30)}}, Attributes: &protocol.SourceMapping{}, Span: at(1, 1)},
			`{"options": {}}`,
		},
		{
			"a compound index in key order",
			block(hclsource.IndexBlock, "by_name", 1, []entry{{"collection", text("users")}, {"unique", boolean(true)}, {"partial_filter", text(`{"active": true}`)}},
				child("key", 5, entry{"path", text("last")}, entry{"kind", text("descending")}),
				child("key", 8, entry{"path", text("first")}, entry{"kind", text("ascending")})),
			`{"spec": {"key": {"last": {"$numberInt": "-1"}, "first": {"$numberInt": "1"}}, "name": "by_name", "unique": true, "partialFilterExpression": {"active": true}}}`,
		},
		{
			"a TTL index, hidden",
			block(hclsource.IndexBlock, "at_1", 1, []entry{{"collection", text("events")}, {"ttl_seconds", number("60")}, {"hidden", boolean(true)}},
				child("key", 5, entry{"path", text("at")}, entry{"kind", text("ascending")})),
			`{"spec": {"key": {"at": {"$numberInt": "1"}}, "name": "at_1", "hidden": true, "expireAfterSeconds": {"$numberInt": "60"}}}`,
		},
		{
			"a wildcard index with a projection",
			block(hclsource.IndexBlock, "any", 1, []entry{{"collection", text("users")}, {"wildcard_projection", text(`{"secret": {"$numberInt": "0"}}`)}},
				child("key", 4, entry{"path", text("$**")}, entry{"kind", text("wildcard")})),
			`{"spec": {"key": {"$**": {"$numberInt": "1"}}, "name": "any", "wildcardProjection": {"secret": {"$numberInt": "0"}}}}`,
		},
		{
			"a hashed, a text and a geospatial key",
			block(hclsource.IndexBlock, "mixed", 1, []entry{{"collection", text("places")}, {"default_language", text("french")}},
				child("key", 4, entry{"path", text("region")}, entry{"kind", text("2dsphere")}),
				child("key", 7, entry{"path", text("body")}, entry{"kind", text("text")})),
			`{"spec": {"key": {"region": "2dsphere", "body": "text"}, "name": "mixed", "default_language": "french"}}`,
		},
		{
			"a view, its stages in order",
			block(hclsource.ViewBlock, "active_users", 1, []entry{{"view_on", text("users")}, {"pipeline", text(`[{"$match": {"active": true}}, {"$project": {"email": {"$numberInt": "1"}}}]`)}}),
			`{"options": {"viewOn": "users", "pipeline": [{"$match": {"active": true}}, {"$project": {"email": {"$numberInt": "1"}}}]}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			values := decoded(decode(c, test.block))

			c.Assert(values, qt.HasLen, 1)
			c.Assert(values[0].GetValue().GetOwner().GetDatabase(), qt.Equals, "")
			c.Assert(canonical(c, values[0].GetValue().GetPayload()), qt.Equals, canonicalText(c, test.want))
		})
	}
}

// Each value is traced to the block it came from, and the document's
// coverage names every object it declares as complete.
func TestDecode_Trace(t *testing.T) {
	c := testcheck.New(t)
	req := request(c, block(hclsource.CollectionBlock, "users", 4, nil))

	result, err := hclsource.Decoder{ProviderID: backend.ProviderID}.Decode(req)
	c.Assert(err, qt.IsNil)

	document := result.GetDocuments()[0]
	span, err := provider.ResolveSourceTrace(model.Engine, req.GetDocuments()[0], document.GetFragments()[0].GetValues()[0].GetSource())
	c.Assert(err, qt.IsNil)
	c.Assert(span.GetStart().GetLine(), qt.Equals, uint32(4))
	c.Assert(document.GetCoverage().GetSubjects(), qt.HasLen, 1)
	c.Assert(document.GetCoverage().GetSubjects()[0].GetKnowledge().GetState(), qt.Equals, protocol.ModelKnowledge_COMPLETE)
}

// A refusal names the file, line and column of the attribute or block it
// refuses, and says why without quoting the text it refused.
func TestDecode_FailurePath(t *testing.T) {
	key := func(line uint32, path, kind string) *protocol.SourceBlock {
		return child("key", line, entry{"path", text(path)}, entry{"kind", text(kind)})
	}
	for _, test := range []struct {
		name   string
		blocks []*protocol.SourceBlock
		want   string
	}{
		{
			"a validator that is not Extended JSON",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, []entry{{"validation_level", text("strict")}, {"validator", text(`{"secret": `)}})},
			`invalid MongoDB declaration: schema.hcl:3:3: mongodb_collection "users": validator: the text is not one canonical Extended JSON v2 document`,
		},
		{
			"a validator that repeats a key",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, []entry{{"validator", text(`{"a": true, "a": false}`)}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "users": validator: document repeats a key`,
		},
		{
			"a bare number in a validator",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, []entry{{"validator", text(`{"age": {"$gt": 17}}`)}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "users": validator: document is not canonical Extended JSON v2: a bare number .*`,
		},
		{
			"a pipeline that is not an array",
			[]*protocol.SourceBlock{block(hclsource.ViewBlock, "v", 1, []entry{{"view_on", text("users")}, {"pipeline", text(`{"$match": {}}`)}})},
			`invalid MongoDB declaration: schema.hcl:3:3: mongodb_view "v": pipeline: the text is not one canonical Extended JSON v2 array`,
		},
		{
			"a view that writes",
			[]*protocol.SourceBlock{block(hclsource.ViewBlock, "v", 1, []entry{{"view_on", text("users")}, {"pipeline", text(`[{"$out": "copy"}]`)}})},
			`invalid MongoDB declaration: schema.hcl:3:3: mongodb_view "v": pipeline: .*a view cannot hold the stage \$out, which writes.*`,
		},
		{
			"a view that writes from a nested pipeline",
			[]*protocol.SourceBlock{block(hclsource.ViewBlock, "v", 1, []entry{{"view_on", text("users")},
				{"pipeline", text(`[{"$lookup": {"from": "orders", "as": "o", "pipeline": [{"$merge": {"into": "x"}}]}}]`)}})},
			`invalid MongoDB declaration: schema.hcl:3:3: mongodb_view "v": pipeline: .*a view cannot hold the stage \$merge, which writes.*`,
		},
		{
			"a view with no source",
			[]*protocol.SourceBlock{block(hclsource.ViewBlock, "v", 7, nil)},
			`invalid MongoDB declaration: schema.hcl:7:1: mongodb_view "v": a view names the collection or view it reads in view_on`,
		},
		{
			"an index with no key",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"collection", text("users")}})},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_index "i": an index declares its key with key blocks, one per field, in order`,
		},
		{
			"an index with no collection",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, nil, key(2, "a", "ascending"))},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_index "i": an index names its collection`,
		},
		{
			"an unknown key kind",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"collection", text("users")}}, key(3, "a", "upward"))},
			`invalid MongoDB declaration: schema.hcl:5:3: mongodb_index "i": kind: kind is one of ascending, descending, wildcard, .*`,
		},
		{
			"a wildcard kind on a plain path",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"collection", text("users")}}, key(3, "a", "wildcard"))},
			`invalid MongoDB declaration: schema.hcl:4:3: mongodb_index "i": path: a wildcard key's path is \$\*\* or ends with \.\$\*\*`,
		},
		{
			"a path keyed twice",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"collection", text("users")}}, key(3, "a", "ascending"), key(6, "a", "descending"))},
			`invalid MongoDB declaration: schema.hcl:7:3: mongodb_index "i": path: path "a" is keyed twice`,
		},
		{
			"a TTL that is not a whole number",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"collection", text("users")}, {"ttl_seconds", number("1.5")}}, key(4, "a", "ascending"))},
			`invalid MongoDB declaration: schema.hcl:3:3: mongodb_index "i": ttl_seconds: is a whole number from 0 to 2147483647`,
		},
		{
			"a size without capped",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "log", 1, []entry{{"size", number("4096")}})},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_collection "log": size and max belong to a capped collection; set capped = true`,
		},
		{
			"a collection MongoDB manages",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "system.views", 1, nil)},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_collection "system.views": "system.views" is a namespace MongoDB manages; a schema declares none`,
		},
		{
			"the provider's history collection",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "ptah.history", 1, nil)},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_collection "ptah.history": "ptah.history" holds the provider's migration state; a schema declares none`,
		},
		{
			"a view named as the provider's lock collection",
			[]*protocol.SourceBlock{block(hclsource.ViewBlock, "ptah.locks", 1, []entry{{"view_on", text("users")}, {"pipeline", text(`[]`)}})},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_view "ptah.locks": "ptah.locks" holds the provider's migration state; a schema declares none`,
		},
		{
			"a collection declared twice",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, nil), block(hclsource.CollectionBlock, "users", 9, nil)},
			`invalid MongoDB declaration: schema.hcl:9:1: mongodb_collection "users": collection "users" is declared at schema.hcl:1:1 too`,
		},
		{
			"a view and a collection of one name",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, nil), block(hclsource.ViewBlock, "users", 9, []entry{{"view_on", text("people")}})},
			`invalid MongoDB declaration: schema.hcl:9:1: mongodb_view "users": view "users" is declared at schema.hcl:1:1 too`,
		},
		{
			"a second collation",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, nil, child("collation", 2, entry{"locale", text("fr")}), child("collation", 5, entry{"locale", text("de")}))},
			`invalid MongoDB declaration: schema.hcl:5:1: mongodb_collection "users": declares a second collation block`,
		},
		{
			"a collation without a locale",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, nil, child("collation", 2, entry{"strength", number("2")}))},
			`invalid MongoDB declaration: schema.hcl:2:1: mongodb_collection "users": a collation names its locale`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			result, err := hclsource.Decoder{ProviderID: backend.ProviderID}.Decode(request(c, test.blocks...))

			c.Assert(err, qt.ErrorIs, hclsource.ErrSource)
			c.Assert(err, qt.ErrorMatches, test.want)
			c.Assert(err.Error(), qt.Not(qt.Contains), "secret")
			c.Assert(result, qt.IsNil)
		})
	}
}
