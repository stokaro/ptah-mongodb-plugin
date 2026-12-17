//go:build integration

package integration_test

import (
	"fmt"
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// sourceFeatures are the features a host of contract 26.8 sends with a
// source document.
var sourceFeatures = []string{provider.DecodeSourceFeature, provider.EncodeSourceFeature, provider.HCLSourceFeature, provider.HCLNumbersFeature}

// export converts what the database holds to desired values and writes them
// as HCL blocks.
func (h host) export(c *qt.C, current *protocol.ComparisonState) *protocol.EncodedSource {
	c.Helper()
	convert := &protocol.ConvertValuesRequest{Engine: model.Engine, From: protocol.ValueInput_OBSERVED, To: protocol.ValueInput_DESIRED}
	for _, record := range current.GetRecords() {
		convert.Values = append(convert.Values, record.GetValue())
	}
	desired, err := h.client.ConvertValues(c.Context(), convert)
	c.Assert(err, qt.IsNil)
	encode := &protocol.EncodeSourceRequest{Engine: model.Engine, TargetFeatures: sourceFeatures, Format: protocol.SourceDocument_HCL}
	for _, value := range desired.GetValues() {
		encode.Values = append(encode.Values, &protocol.EncodeSourceValue{Placement: protocol.SourceModelValue_NATIVE_OBJECT, Value: value})
	}
	encoded, err := h.client.EncodeSource(c.Context(), encode)
	c.Assert(err, qt.IsNil)
	return encoded
}

// readBack decodes exported blocks as the host reads the file it wrote and
// returns them as the desired side of a comparison of the whole database.
func (h host) readBack(c *qt.C, encoded *protocol.EncodedSource) *protocol.ComparisonState {
	c.Helper()
	document := &protocol.SourceDocument{Id: "export", Format: protocol.SourceDocument_HCL, File: "export.hcl", ByteLength: 1 << 20}
	for _, kind := range model.ObjectKinds {
		document.Models = append(document.Models, model.Model(kind, protocol.ValueInput_DESIRED))
	}
	line := uint32(1)
	for _, fragment := range encoded.GetFragments() {
		read := fragment.GetFragment()
		block := positioned(read.GetBlock(), &line)
		document.Fragments = append(document.Fragments, &protocol.SourceFragment{
			Id: read.GetId(), Selector: read.GetSelector(), HclBlock: read.GetHclBlock(), Span: block.GetSpan(), Content: &protocol.SourceFragment_Block{Block: block},
		})
	}
	decoded, err := h.client.DecodeSource(c.Context(), &protocol.DecodeSourceRequest{Engine: model.Engine, TargetFeatures: sourceFeatures, Documents: []*protocol.SourceDocument{document}})
	c.Assert(err, qt.IsNil)
	var values []*protocol.NormalizedValue
	for _, document := range decoded.GetDocuments() {
		for _, fragment := range document.GetFragments() {
			for _, value := range fragment.GetValues() {
				values = append(values, value.GetValue())
			}
		}
	}
	state := desiredState(c, h.client, h.database, nil)
	for _, value := range values {
		subject, err := model.ParseReference(value.GetNormalizedOwner())
		c.Assert(err, qt.IsNil)
		state.Records = append(state.Records, &protocol.ComparisonRecord{Subject: subject.Local().Identity(), Kind: subject.Kind, Value: value})
	}
	slices.SortFunc(state.Records, func(a, b *protocol.ComparisonRecord) int {
		return provider.CompareIdentities(a.GetSubject(), b.GetSubject())
	})
	return state
}

// lineBytes is the length of every line of the file positioned pretends
// the host wrote.
const lineBytes = 120

func at(line, column uint32) *protocol.SourceSpan {
	offset := uint64(line-1)*lineBytes + uint64(column-1)
	return &protocol.SourceSpan{
		Start: &protocol.SourcePosition{Line: line, Column: column, ByteOffset: offset},
		End:   &protocol.SourcePosition{Line: line, Column: column + 1, ByteOffset: offset + 1},
	}
}

// positioned gives every part of an exported block a position, one line
// each, as the host's reader does after writing and reading the file.
func positioned(b *protocol.SourceBlock, line *uint32) *protocol.SourceBlock {
	b.Span = at(*line, 1)
	for i, label := range b.GetLabels() {
		label.Span = at(*line, uint32(20+10*i)) // #nosec G115 -- a block has one or two labels
	}
	for _, e := range b.GetAttributes().GetEntries() {
		*line++
		e.KeySpan, e.Value.Span = at(*line, 3), at(*line, 30)
	}
	for _, child := range b.GetChildren() {
		*line++
		positioned(child, line)
	}
	*line++
	return b
}

// losses renders the losses of an export, sorted.
func losses(encoded *protocol.EncodedSource) []string {
	var out []string
	for _, loss := range encoded.GetLosses() {
		out = append(out, loss.GetMessage())
	}
	slices.Sort(out)
	return out
}

// claimed names the claimed block types of an export, in order.
func claimed(encoded *protocol.EncodedSource) []string {
	var out []string
	for _, fragment := range encoded.GetFragments() {
		out = append(out, fmt.Sprintf("%s %s", fragment.GetFragment().GetBlock().GetType(), fragment.GetFragment().GetBlock().GetLabels()[0].GetValue()))
	}
	return out
}

// A live database exports to HCL that reads back as the database: compared
// with what the provider inspected, nothing changes, and applied to an empty
// database it creates the same objects. The _id index, the clustered index
// and the indexes of a time-series collection have no block of their own,
// and each is reported as a loss with its reason.
func TestExportRoundTripLive(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)
	for _, d := range schema {
		h.server.must(c, h.database, d.command(c))
	}
	current := h.inspected(c)

	encoded := h.export(c, current)
	compared := h.compare(c, h.readBack(c, encoded), current)

	c.Assert(compared.GetChanges(), qt.HasLen, 0, qt.Commentf("%v", compared.GetChanges()))
	c.Assert(compared.GetUndecided(), qt.HasLen, 0, qt.Commentf("%v", compared.GetUndecided()))
	c.Assert(claimed(encoded), qt.HasLen, len(schema))
	c.Assert(losses(encoded), qt.DeepEquals, []string{
		`index "_id_" on collection "MixedCase": the _id index comes with its collection`,
		`index "_id_" on collection "events": the _id index comes with its collection`,
		`index "_id_" on collection "fr": the _id index comes with its collection`,
		`index "_id_" on collection "log": the _id index comes with its collection`,
		`index "_id_" on collection "names.with.dots": the _id index comes with its collection`,
		`index "_id_" on collection "plain": the _id index comes with its collection`,
		`index "_id_" on collection "users": the _id index comes with its collection`,
		`index "byId" on collection "clustered": the clustered index is the collection's clusteredIndex option, which its clustered_index block declares`,
		`index "m_1_t_1" on collection "weather": indexes of a time-series collection are not managed: the provider neither creates nor changes them`,
	})

	empty := newHost(c)
	steps, result := empty.runState(c, empty.readBack(c, encoded))

	c.Assert(result, qt.Equals, fmt.Sprintf("APPLIED %d", len(steps)))
	c.Assert(empty.compare(c, empty.readBack(c, encoded), empty.inspected(c)).GetChanges(), qt.HasLen, 0)
	c.Assert(empty.inspected(c).GetRecords(), qt.HasLen, len(current.GetRecords()))
}
