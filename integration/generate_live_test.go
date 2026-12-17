//go:build integration

package integration_test

import (
	"fmt"
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/migration"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// Ptah's generate writes a plan to a migration file, and a later migration
// runs the file: the provider plans a declared schema, renders it in the
// FILE form, encodes the units as the body of a mongodb.json file, the same
// body each time, splits the body back into the units it encoded, and runs
// them. The database then holds the declaration, and a second plan against
// it is empty.
func TestGenerateMigrationLive(t *testing.T) {
	c := testcheck.New(t)
	h := newHost(c)
	planned := h.plan(c, h.declared(c, schema))
	c.Assert(planned.GetDiagnostics(), qt.HasLen, 0, qt.Commentf("%v", planned.GetDiagnostics()))
	request := &protocol.EncodeMigrationRequest{Engine: model.Engine, Format: migration.Extension, Direction: protocol.EncodeMigrationRequest_UP,
		Description: "schema", Units: h.renderIn(c, protocol.RenderRequest_FILE, planned)}

	encoded, err := h.client.EncodeMigration(c.Context(), request)
	c.Assert(err, qt.IsNil)
	again, err := h.client.EncodeMigration(c.Context(), request)
	c.Assert(err, qt.IsNil)
	split, err := h.client.SplitMigration(c.Context(), &protocol.SplitMigrationRequest{Engine: model.Engine, Format: migration.Extension, Body: encoded.GetBody()})
	c.Assert(err, qt.IsNil)
	units := splitUnits(c, h.client, encoded.GetBody())
	execution, err := h.execute(c.Context(), units)

	c.Assert(provider.ValidateEncodedMigration(backend.Description(), request, encoded), qt.IsNil)
	c.Assert(again.GetBody(), qt.Equals, encoded.GetBody())
	c.Assert(provider.ValidateMigrationRoundTrip(request, split), qt.IsNil)
	c.Assert(sources(split), qt.All(qt.Matches), `\{"op":"native","kind":"ptah\.run/mongodb/(collection|view|index)",.*`)
	c.Assert(outcome(c, execution, err), qt.Equals, fmt.Sprintf("APPLIED %d", len(schema)))
	h.converged(c, schema)
}

// sources are the text of each unit of a split, as the file holds it.
func sources(split *protocol.MigrationSplit) []string {
	out := make([]string, 0, len(split.GetUnits()))
	for _, unit := range split.GetUnits() {
		out = append(out, unit.GetSource())
	}
	return out
}
