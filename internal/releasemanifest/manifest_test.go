package releasemanifest_test

import (
	"encoding/json"
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/releasemanifest"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

func TestBuild_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	first, err := releasemanifest.Build(backend.Description())
	c.Assert(err, qt.IsNil)
	second, err := releasemanifest.Build(backend.Description())
	c.Assert(err, qt.IsNil)
	c.Assert(string(first), qt.Equals, string(second))
	c.Assert(string(first[len(first)-1:]), qt.Equals, "\n")

	var manifest releasemanifest.Manifest
	c.Assert(json.Unmarshal(first, &manifest), qt.IsNil)
	c.Assert(manifest.Provider, qt.Equals, backend.ProviderID)
	c.Assert(manifest.Engines, qt.HasLen, 1)
	c.Assert(manifest.Engines[0].ID, qt.Equals, "mongodb")
	c.Assert(manifest.Engines[0].Lines, qt.Not(qt.HasLen), 0)
}

// TestBuild_CertifiesTheLinesTheLiveJobRuns pins the lines the live job of
// ci.yml runs: each is certified on the official image of the line.
func TestBuild_CertifiesTheLinesTheLiveJobRuns(t *testing.T) {
	c := testcheck.New(t)
	out, err := releasemanifest.Build(backend.Description())
	c.Assert(err, qt.IsNil)
	var manifest releasemanifest.Manifest
	c.Assert(json.Unmarshal(out, &manifest), qt.IsNil)
	c.Assert(manifest.Engines[0].Lines, qt.DeepEquals, []releasemanifest.Line{
		{Line: "8.0", Label: "MongoDB 8.0", Support: "certified", Image: "mongo:8.0"},
		{Line: "9.0", Label: "MongoDB 9.0", Support: "certified", Image: "mongo:9.0"},
	})
}

func TestBuild_LeavesOutAnEngineWithoutLines(t *testing.T) {
	c := testcheck.New(t)
	description := &protocol.Description{ProviderId: "example.org/none", Engines: []*protocol.Engine{{Id: "none"}}}
	out, err := releasemanifest.Build(description)
	c.Assert(err, qt.IsNil)
	c.Assert(string(out), qt.Equals, "{\n  \"provider\": \"example.org/none\",\n  \"engines\": []\n}\n")
}
