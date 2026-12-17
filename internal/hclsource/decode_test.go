package hclsource_test

import (
	"fmt"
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
			"a collection that owns all its indexes",
			block(hclsource.CollectionBlock, "users", 1, []entry{{"indexes", text("all")}}),
			`{"options": {}, "indexes": "all"}`,
		},
		{
			"a collection that owns its declared indexes, as by default",
			block(hclsource.CollectionBlock, "users", 1, []entry{{"indexes", text("declared")}}),
			`{"options": {}}`,
		},
		{
			"a collection renamed from another",
			block(hclsource.CollectionBlock, "people", 1, []entry{{"renamed_from", text("users")}, {"validator", text(strictValidator)}}),
			`{"options": {"validator": {"$jsonSchema": {"bsonType": "object", "required": ["email"]}}}, "renamedFrom": "users"}`,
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

// A block that sets absent = true declares that its object must not exist:
// its fragment carries the absent value, {absent: true}, which a host
// carries as it carries any declared value, beside what the other blocks
// declare.
func TestDecode_Absent(t *testing.T) {
	c := testcheck.New(t)

	result := decode(c,
		block(hclsource.CollectionBlock, "logs", 1, []entry{{"absent", boolean(true)}}),
		block(hclsource.ViewBlock, "active", 3, []entry{{"absent", boolean(true)}}),
		block(hclsource.IndexBlock, "email_1", 5, []entry{{"collection", text("users")}, {"absent", boolean(true)}}),
		block(hclsource.CollectionBlock, "users", 8, []entry{{"absent", boolean(false)}}),
	)

	var values []string
	for _, fragment := range result.GetDocuments()[0].GetFragments() {
		for _, value := range fragment.GetValues() {
			reference, err := model.ParseReference(value.GetValue().GetValue().GetOwner())
			c.Assert(err, qt.IsNil)
			values = append(values, fmt.Sprintf("%s %s %s", fragment.GetId(), reference, value.GetValue().GetCanonicalProjection()))
		}
	}
	c.Assert(values, qt.DeepEquals, []string{
		`f0 collection "logs" {"absent":true}`, `f1 view "active" {"absent":true}`, `f2 index "email_1" on collection "users" {"absent":true}`,
		`f3 collection "users" {"changeStreamPreAndPostImages":{"enabled":false},"prepareConstraintValidationLevel":false,"shape":"standard",` +
			`"validationAction":"error","validationLevel":"strict","validator":{}}`,
	})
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
			"an absent collection with a validator",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "logs", 1, []entry{{"absent", boolean(true)}, {"validator", text(strictValidator)}})},
			`invalid MongoDB declaration: schema.hcl:3:3: mongodb_collection "logs": validator: an absent collection takes no other attribute`,
		},
		{
			"an absent view with its source",
			[]*protocol.SourceBlock{block(hclsource.ViewBlock, "v", 1, []entry{{"view_on", text("users")}, {"absent", boolean(true)}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_view "v": view_on: an absent view takes no other attribute`,
		},
		{
			"an absent index with a key",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"collection", text("users")}, {"absent", boolean(true)}}, key(4, "a", "ascending"))},
			`invalid MongoDB declaration: schema.hcl:4:1: mongodb_index "i": an absent index takes no key block`,
		},
		{
			"an absent index with an option",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"collection", text("users")}, {"unique", boolean(true)}, {"absent", boolean(true)}})},
			`invalid MongoDB declaration: schema.hcl:3:3: mongodb_index "i": unique: an absent index takes no other attribute but its collection`,
		},
		{
			"an absent index with no collection",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "i", 1, []entry{{"absent", boolean(true)}})},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_index "i": an index names its collection`,
		},
		{
			"the _id index declared absent",
			[]*protocol.SourceBlock{block(hclsource.IndexBlock, "_id_", 1, []entry{{"collection", text("users")}, {"absent", boolean(true)}})},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_index "_id_": the _id_ index comes and goes with its collection; it is never dropped on its own`,
		},
		{
			"an absent collection MongoDB manages",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "system.views", 1, []entry{{"absent", boolean(true)}})},
			`invalid MongoDB declaration: schema.hcl:1:1: mongodb_collection "system.views": "system.views" is a namespace MongoDB manages; a schema declares none`,
		},
		{
			"absent that is not a boolean",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "logs", 1, []entry{{"absent", text("yes")}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "logs": absent: .*`,
		},
		{
			"an index of a collection declared absent",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "logs", 1, []entry{{"absent", boolean(true)}}),
				block(hclsource.IndexBlock, "at_1", 4, []entry{{"collection", text("logs")}}, key(6, "at", "ascending"))},
			`invalid MongoDB declaration: schema.hcl:5:3: mongodb_index "at_1": collection: collection "logs" is declared absent, so no index of it can exist`,
		},
		{
			"indexes that are neither declared nor all",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, []entry{{"indexes", text("some")}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "users": indexes: is "declared" or "all"`,
		},
		{
			"indexes on a time-series collection",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "weather", 1, []entry{{"indexes", text("all")}}, child("timeseries", 3, entry{"time_field", text("at")}))},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "weather": indexes: indexes of a time-series collection are not managed`,
		},
		{
			"a time-series collection renamed",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "weather", 1, []entry{{"renamed_from", text("old")}}, child("timeseries", 3, entry{"time_field", text("at")}))},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "weather": renamed_from: the provider does not rename a time-series collection`,
		},
		{
			"a rename from another database",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "people", 1, []entry{{"renamed_from", text("crm.users")}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "people": renamed_from: renamed_from "crm.users" holds a dot; ` +
				`a rename stays in the session's database, so name the collection alone`,
		},
		{
			"a rename from a namespace MongoDB manages",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "people", 1, []entry{{"renamed_from", text("system.js")}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "people": renamed_from: "system.js" is a namespace MongoDB manages; no rename moves it`,
		},
		{
			"a collection renamed from itself",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "people", 1, []entry{{"renamed_from", text("people")}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "people": renamed_from: names the collection itself`,
		},
		{
			"a rename from a collection the document declares",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "people", 1, []entry{{"renamed_from", text("users")}}), block(hclsource.ViewBlock, "users", 5,
				[]entry{{"view_on", text("people")}, {"pipeline", text(`[]`)}})},
			`invalid MongoDB declaration: schema.hcl:2:3: mongodb_collection "people": renamed_from: "users" is declared in this document; ` +
				`a collection renamed from it cannot be declared beside it`,
		},
		{
			"a rename from a collection the document declares absent",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "users", 1, []entry{{"absent", boolean(true)}}),
				block(hclsource.CollectionBlock, "people", 5, []entry{{"renamed_from", text("users")}})},
			`invalid MongoDB declaration: schema.hcl:6:3: mongodb_collection "people": renamed_from: "users" is declared in this document; ` +
				`a collection renamed from it cannot be declared beside it`,
		},
		{
			"two collections renamed from one",
			[]*protocol.SourceBlock{block(hclsource.CollectionBlock, "people", 1, []entry{{"renamed_from", text("users")}}),
				block(hclsource.CollectionBlock, "members", 5, []entry{{"renamed_from", text("users")}})},
			`invalid MongoDB declaration: schema.hcl:6:3: mongodb_collection "members": renamed_from: "users" is renamed to "people" at schema.hcl:1:1 too`,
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
