package hclsource_test

import (
	"fmt"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/hclsource"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// entry is one attribute of a block, as the host evaluated it.
type entry struct {
	key   string
	value *protocol.SourceValue
}

func text(value string) *protocol.SourceValue {
	return &protocol.SourceValue{Value: &protocol.SourceValue_Text{Text: value}}
}

func number(value string) *protocol.SourceValue {
	return &protocol.SourceValue{Value: &protocol.SourceValue_Number{Number: value}}
}

func boolean(value bool) *protocol.SourceValue {
	return &protocol.SourceValue{Value: &protocol.SourceValue_Boolean{Boolean: value}}
}

// at is a one-byte span at line and column of a document whose lines are
// lineBytes long.
func at(line, column uint32) *protocol.SourceSpan {
	offset := uint64(line-1)*lineBytes + uint64(column-1)
	return &protocol.SourceSpan{
		Start: &protocol.SourcePosition{Line: line, Column: column, ByteOffset: offset},
		End:   &protocol.SourcePosition{Line: line, Column: column + 1, ByteOffset: offset + 1},
	}
}

const lineBytes = 80

// block builds an evaluated block that starts at line and holds one
// attribute per following line, then its children.
func block(blockType, label string, line uint32, entries []entry, children ...*protocol.SourceBlock) *protocol.SourceBlock {
	b := &protocol.SourceBlock{Type: blockType, Attributes: &protocol.SourceMapping{}, Children: children, Span: at(line, 1)}
	if label != "" {
		b.Labels = []*protocol.SourceLabel{{Value: label, Span: at(line, 20)}}
	}
	for i, e := range entries {
		e.value.Span = at(line+uint32(i)+1, 15)                                                                                                  // #nosec G115 -- a test block holds a few entries
		b.Attributes.Entries = append(b.Attributes.Entries, &protocol.SourceEntry{Key: e.key, KeySpan: at(line+uint32(i)+1, 3), Value: e.value}) // #nosec G115 -- a test block holds a few entries
	}
	return b
}

func child(blockType string, line uint32, entries ...entry) *protocol.SourceBlock {
	return block(blockType, "", line, entries)
}

// claimOf returns the engine's claim of a block type.
func claimOf(c *qt.C, blockType string) *protocol.HCLSourceBlock {
	c.Helper()
	for _, claim := range hclsource.Claims() {
		if claim.GetType() == blockType {
			return claim
		}
	}
	c.Fatalf("no claim of %s", blockType)
	return nil
}

// targetFeatures are the features a host of contract 26.8 negotiates for
// source documents.
var targetFeatures = []string{provider.DecodeSourceFeature, provider.EncodeSourceFeature, provider.HCLSourceFeature, provider.HCLNumbersFeature}

// request builds a decode request of one HCL document holding blocks, each
// a fragment of its claim.
func request(c *qt.C, blocks ...*protocol.SourceBlock) *protocol.DecodeSourceRequest {
	c.Helper()
	document := &protocol.SourceDocument{Id: "schema", Format: protocol.SourceDocument_HCL, File: "schema.hcl", ByteLength: 64 * 1024}
	for _, kind := range model.ObjectKinds {
		document.Models = append(document.Models, model.Model(kind, protocol.ValueInput_DESIRED))
	}
	for i, b := range blocks {
		claim := claimOf(c, b.GetType())
		document.Fragments = append(document.Fragments, &protocol.SourceFragment{
			Id: fmt.Sprintf("f%d", i), Selector: claim.GetSelector(), HclBlock: claim, Span: b.GetSpan(), Content: &protocol.SourceFragment_Block{Block: b},
		})
	}
	return &protocol.DecodeSourceRequest{Engine: model.Engine, TargetFeatures: targetFeatures, Documents: []*protocol.SourceDocument{document}}
}

// decode decodes blocks and checks the reply against the SDK's rules.
func decode(c *qt.C, blocks ...*protocol.SourceBlock) *protocol.DecodedSource {
	c.Helper()
	req := request(c, blocks...)
	c.Assert(provider.ValidateSourceRequest(backend.Description(), req), qt.IsNil)
	result, err := hclsource.Decoder{ProviderID: backend.ProviderID}.Decode(req)
	c.Assert(err, qt.IsNil)
	c.Assert(provider.ValidateDecodedSource(backend.Description(), req, result), qt.IsNil)
	return result
}

// decoded returns the decoded values of a reply, in order.
func decoded(result *protocol.DecodedSource) []*protocol.NormalizedValue {
	var out []*protocol.NormalizedValue
	for _, document := range result.GetDocuments() {
		for _, fragment := range document.GetFragments() {
			for _, value := range fragment.GetValues() {
				out = append(out, value.GetValue())
			}
		}
	}
	return out
}

// projections returns the canonical projection of each value, keyed by its
// owner, which a round trip must keep.
func projections(c *qt.C, normalized []*protocol.NormalizedValue) map[string]string {
	c.Helper()
	out := make(map[string]string, len(normalized))
	for _, value := range normalized {
		subject, err := model.ParseReference(value.GetValue().GetOwner())
		c.Assert(err, qt.IsNil)
		out[subject.Local().String()] = string(value.GetCanonicalProjection())
	}
	return out
}

// canonical writes BSON as canonical Extended JSON, for a comparison a
// person can read.
func canonical(c *qt.C, raw []byte) string {
	c.Helper()
	text, err := bson.MarshalExtJSON(bson.Raw(raw), true, false)
	c.Assert(err, qt.IsNil)
	return string(text)
}

// canonicalText rewrites canonical Extended JSON as canonical writes it.
func canonicalText(c *qt.C, text string) string {
	c.Helper()
	var raw bson.Raw
	c.Assert(bson.UnmarshalExtJSON([]byte(text), true, &raw), qt.IsNil)
	return canonical(c, raw)
}
