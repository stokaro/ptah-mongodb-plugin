//go:build integration

package integration_test

import (
	"encoding/json"
	"testing"

	qt "github.com/frankban/quicktest"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// providerCheck is the part of `ptah providers check --json` a user reads to
// know that Ptah can run the provider.
type providerCheck struct {
	Status    string `json:"status"`
	PinStatus string `json:"pin_status"`
	EngineID  string `json:"engine_id"`
	Provider  struct {
		ProviderID string   `json:"provider_id"`
		Revision   uint32   `json:"protocol_revision"`
		Features   []string `json:"features"`
	} `json:"provider"`
	ReleaseLines []struct {
		Line string `json:"line"`
	} `json:"release_lines"`
}

// Ptah starts the provider the manifest pins, negotiates a common contract
// and reports it compatible, with the features a native engine is served by
// and the release lines the provider declares.
func TestHostProvidersCheck(t *testing.T) {
	c := testcheck.New(t)
	h := newCLI(c)

	result := h.run(c, append([]string{"providers", "check", "--json"}, h.provider()...)...)

	c.Assert(result.code, qt.Equals, 0)
	var check providerCheck
	c.Assert(json.Unmarshal([]byte(result.stdout), &check), qt.IsNil)
	c.Assert(check.Status, qt.Equals, "compatible")
	c.Assert(check.PinStatus, qt.Equals, "pinned")
	c.Assert(check.EngineID, qt.Equals, model.Engine)
	c.Assert(check.Provider.ProviderID, qt.Equals, backend.ProviderID)
	c.Assert(check.Provider.Revision, qt.Equals, provider.Revision)
	c.Assert(check.Provider.Features, qt.Contains, provider.ExecuteFeature)
	c.Assert(check.Provider.Features, qt.Contains, provider.MigrationFormatFeature)
	c.Assert(check.Provider.Features, qt.Not(qt.Contains), provider.AnalyzeSQLFeature)
	c.Assert(check.ReleaseLines, qt.HasLen, 2)
	c.Assert([]string{check.ReleaseLines[0].Line, check.ReleaseLines[1].Line}, qt.DeepEquals, []string{"8.0", "9.0"})
}
