// Package hclsource declares the HCL blocks the MongoDB engine reads, decodes
// the blocks the host evaluated into desired collections, views and indexes,
// and encodes desired values back into blocks for an export. The host owns
// the HCL syntax; this package sees evaluated values with their positions and
// never parses HCL itself. Documents a block carries, a validator or a
// pipeline, are canonical Extended JSON v2 text parsed by the codec, never a
// map of HCL values, so key order and BSON types survive.
package hclsource

import (
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// The top-level block types.
const (
	CollectionBlock = "mongodb_collection"
	IndexBlock      = "mongodb_index"
	ViewBlock       = "mongodb_view"
)

// The attributes that say what a declaration owns rather than what an
// object holds.
const (
	// absentAttribute declares that the object must not exist: a plan drops
	// it when the server holds it.
	absentAttribute = "absent"
	// indexesAttribute is "declared", the default, or "all": a collection
	// that owns all its indexes drops the ones it does not declare.
	indexesAttribute = "indexes"
	// renamedFromAttribute names the collection of the same database a
	// declared collection is renamed from.
	renamedFromAttribute = "renamed_from"
)

// The child block types.
const (
	collationChild = "collation"
	keyChild       = "key"
	clusteredChild = "clustered_index"
	timeSeries     = "timeseries"
)

func attribute(name string, kind protocol.HCLSourceAttribute_Kind) *protocol.HCLSourceAttribute {
	return &protocol.HCLSourceAttribute{Name: name, Kind: kind}
}

const (
	str    = protocol.HCLSourceAttribute_STRING
	flag   = protocol.HCLSourceAttribute_BOOL
	number = protocol.HCLSourceAttribute_NUMBER
)

// collationAttributes are the fields of a collation, in the order the
// collation document lists them.
var collationAttributes = []attributeField{
	{"locale", "locale", str}, {"case_level", "caseLevel", flag}, {"case_first", "caseFirst", str},
	{"strength", "strength", number}, {"numeric_ordering", "numericOrdering", flag}, {"alternate", "alternate", str},
	{"max_variable", "maxVariable", str}, {"normalization", "normalization", flag}, {"backwards", "backwards", flag},
}

// timeSeriesAttributes are the fields of a timeseries option.
var timeSeriesAttributes = []attributeField{
	{"time_field", "timeField", str}, {"meta_field", "metaField", str}, {"granularity", "granularity", str},
	{"bucket_max_span_seconds", "bucketMaxSpanSeconds", number}, {"bucket_rounding_seconds", "bucketRoundingSeconds", number},
}

// attributeField pairs an HCL attribute with the BSON field it spells.
type attributeField struct {
	hcl, bson string
	kind      protocol.HCLSourceAttribute_Kind
}

func attributes(fields []attributeField) []*protocol.HCLSourceAttribute {
	out := make([]*protocol.HCLSourceAttribute, 0, len(fields))
	for _, f := range fields {
		out = append(out, attribute(f.hcl, f.kind))
	}
	return out
}

func collationClaim() *protocol.HCLSourceChild {
	return &protocol.HCLSourceChild{Type: collationChild, Unlabeled: true, Attributes: attributes(collationAttributes)}
}

// Claims returns the blocks the engine reads: one top-level block per object
// kind, named by one label. A second label joins the first with a dot, as a
// collection name may hold one; MongoDB has no schemas to name.
func Claims() []*protocol.HCLSourceBlock {
	return []*protocol.HCLSourceBlock{
		{
			Site: protocol.HCLSourceBlock_TOP_LEVEL, Type: CollectionBlock, Naming: protocol.HCLSourceBlock_JOINED_NAME, Selector: CollectionBlock,
			Models: []string{model.KindCollection},
			Attributes: []*protocol.HCLSourceAttribute{
				attribute("validator", str), attribute("validation_level", str), attribute("validation_action", str),
				attribute("capped", flag), attribute("size", number), attribute("max", number),
				attribute("expire_after_seconds", number), attribute("change_stream_pre_and_post_images", flag),
				attribute("storage_engine", str), attribute("index_option_defaults", str),
				attribute(absentAttribute, flag), attribute(indexesAttribute, str), attribute(renamedFromAttribute, str),
			},
			Children: []*protocol.HCLSourceChild{
				collationClaim(),
				{Type: clusteredChild, Unlabeled: true, Attributes: []*protocol.HCLSourceAttribute{attribute("name", str)}},
				{Type: timeSeries, Unlabeled: true, Attributes: attributes(timeSeriesAttributes)},
			},
		},
		{
			Site: protocol.HCLSourceBlock_TOP_LEVEL, Type: IndexBlock, Naming: protocol.HCLSourceBlock_JOINED_NAME, Selector: IndexBlock,
			Models: []string{model.KindIndex},
			Attributes: []*protocol.HCLSourceAttribute{
				attribute("collection", str), attribute("unique", flag), attribute("sparse", flag), attribute("hidden", flag),
				attribute("partial_filter", str), attribute("ttl_seconds", number), attribute("wildcard_projection", str),
				attribute("weights", str), attribute("default_language", str), attribute("language_override", str),
				attribute(absentAttribute, flag),
			},
			Children: []*protocol.HCLSourceChild{
				{Type: keyChild, Unlabeled: true, Attributes: []*protocol.HCLSourceAttribute{attribute("path", str), attribute("kind", str)}},
				collationClaim(),
			},
		},
		{
			Site: protocol.HCLSourceBlock_TOP_LEVEL, Type: ViewBlock, Naming: protocol.HCLSourceBlock_JOINED_NAME, Selector: ViewBlock,
			Models:     []string{model.KindView},
			Attributes: []*protocol.HCLSourceAttribute{attribute("view_on", str), attribute("pipeline", str), attribute(absentAttribute, flag)},
			Children:   []*protocol.HCLSourceChild{collationClaim()},
		},
	}
}

// claimOf returns the claim of a block type.
func claimOf(blockType string) *protocol.HCLSourceBlock {
	for _, claim := range Claims() {
		if claim.GetType() == blockType {
			return claim
		}
	}
	return nil
}

// Key kinds a key block takes, and the key value each writes.
const (
	keyAscending  = "ascending"
	keyDescending = "descending"
	keyWildcard   = "wildcard"
)

// keyTypes are the key kinds whose key value is the kind's name.
var keyTypes = []string{"hashed", "text", "2dsphere", "2d"}
