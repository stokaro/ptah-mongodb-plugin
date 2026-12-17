//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// nineOnly are validation settings MongoDB 9.0 added: the constraint level
// and the errorAndLog action.
var nineOnly = []declaration{
	{kind: model.KindCollection, name: "constrained", doc: `{"validator":{"$jsonSchema":{"required":["a"]}},"validationLevel":"constraint"}`},
	{kind: model.KindCollection, name: "logged", doc: `{"validator":{"a":{"$exists":true}},"validationAction":"errorAndLog"}`},
	{kind: model.KindCollection, name: "both", doc: `{"validator":{"$jsonSchema":{"required":["a"]}},"validationLevel":"constraint","validationAction":"errorAndLog"}`},
}

// Each line holds the settings it accepts and refuses the others.
var (
	acceptedByLine = map[string][]declaration{"8.0": nil, "9.0": nineOnly}
	refusedByLine  = map[string][]declaration{"8.0": nineOnly, "9.0": nil}
)

// A collection the server accepts with a 9.0 validation setting inspects
// back as its declaration; 8.0 refuses to create one.
func TestValidationSettingsLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	for _, d := range refusedByLine[server.line] {
		_, err := server.run(c, database, d.command(c))
		c.Assert(err, qt.ErrorMatches, `.*(Enumeration value|validationLevel|validationAction).*`, qt.Commentf("%s", d.name))
	}
	for _, d := range acceptedByLine[server.line] {
		server.must(c, database, d.command(c))
	}
	client := startProvider(c)
	session := openSession(c, client, address)

	current, schema := currentState(c, client, session)
	changes := compareModels(c, client, database, desiredState(c, client, database, acceptedByLine[server.line]), current)

	c.Assert(changes, qt.DeepEquals, []string(nil))
	c.Assert(subjects(c, schema), qt.HasLen, 2*len(acceptedByLine[server.line]))
}
