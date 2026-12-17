package conformancefixture_test

import (
	"os"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/conformancefixture"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// The fixture file the release runs is the one the integration tests'
// calls and changes write: run go run ./cmd/conformance-fixtures after
// changing them.
func TestFixtures_Committed(t *testing.T) {
	c := testcheck.New(t)
	committed, err := os.ReadFile("../../conformance/fixtures.json")
	c.Assert(err, qt.IsNil)

	written, err := conformancefixture.Fixtures(c.Context(), committed)

	c.Assert(err, qt.IsNil)
	c.Assert(string(written), qt.Equals, string(committed))
}

// Writing is deterministic, and a file with no record starts one with the
// provider's own model identities.
func TestFixtures_Deterministic(t *testing.T) {
	c := testcheck.New(t)

	first, err := conformancefixture.Fixtures(c.Context(), nil)
	c.Assert(err, qt.IsNil)
	second, err := conformancefixture.Fixtures(c.Context(), first)

	c.Assert(err, qt.IsNil)
	c.Assert(string(second), qt.Equals, string(first))
}
