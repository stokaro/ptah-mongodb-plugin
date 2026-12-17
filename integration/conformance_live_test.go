//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"ptah.run/provider-sdk/conformance"

	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// The live part of the SDK's conformance suite: sessions opened and closed,
// a provider restarted between sessions, two inspections of an unchanged
// database that agree, and a login with the canary as its password. The
// provider executes nothing, so the checks of changes, locks and
// transactions do not apply.
func TestConformanceLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	server.must(c, database, declaration{kind: "ptah.run/mongodb/collection", name: "users", doc: `{"validator":{"a":{"$exists":true}}}`}.command(c))
	config := conformanceConfig(c)
	config.CredentialAddress = server.addressWithLogin(c, database, "conformance", conformance.Canary)
	config.Live = &conformance.Live{Address: address}

	report, err := conformance.Check(c.Context(), config)

	c.Assert(err, qt.IsNil)
	c.Assert(report.Err(), qt.IsNil)
	statuses := make(map[string]conformance.Status, len(report.Results))
	for _, result := range report.Results {
		statuses[result.ID] = result.Status
	}
	for _, id := range []string{"live.open", "live.close", "live.sessions", "live.restart", "live.inspect", "live.credentials"} {
		c.Assert(statuses[id], qt.Equals, conformance.Passed, qt.Commentf("%s", id))
	}
}
