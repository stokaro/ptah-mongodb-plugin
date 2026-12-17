//go:build integration

package integration_test

import (
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/proto"
	"ptah.run/provider-sdk/conformance"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/conformancefixture"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// render is a step that renders the native operations, one change each.
func render(c *qt.C, operations ...model.Operation) conformance.Step {
	c.Helper()
	request := &protocol.RenderRequest{Engine: model.Engine}
	for _, o := range operations {
		request.Changes = append(request.Changes, operationChange(c, "0."+strconv.Itoa(len(request.Changes))+" "+string(o.Op), o))
	}
	return conformance.Step{Render: request}
}

// collectionUUID reads the UUID listCollections reports for name.
func (s server) collectionUUID(c *qt.C, database, name string) []byte {
	c.Helper()
	reply, err := s.run(c, database, bson.D{{Key: "listCollections", Value: 1}, {Key: "filter", Value: bson.D{{Key: "name", Value: name}}}})
	c.Assert(err, qt.IsNil)
	batch, err := reply.Lookup("cursor", "firstBatch").Array().Values()
	c.Assert(err, qt.IsNil)
	c.Assert(batch, qt.HasLen, 1)
	_, uuid := batch[0].Document().Lookup("info", "uuid").Binary()
	return uuid
}

// The live part of the SDK's conformance suite: sessions opened and closed,
// a provider restarted between sessions, two inspections of an unchanged
// database that agree, a login with the canary as its password, a lock two
// processes contend for, transactions, a history read, changes applied and
// reverted, and units the server refuses: a stale schema operation, a view
// drop whose view is not there, and a document operation on a collection
// that is not there. The changes and refused units of the release's
// fixture file run beside the test's own.
func TestConformanceLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	// collMod writes validationLevel and validationAction into the options
	// when it sets a validator, so the collection states them from the
	// start and the revert reads back as the start.
	server.must(c, database, declaration{kind: model.KindCollection, name: "users",
		doc: `{"validator":{"a":{"$exists":true}},"validationLevel":"strict","validationAction":"error"}`}.command(c))
	uuid := server.collectionUUID(c, database, "users")
	expect := model.Expectation{UUID: uuid}
	spec := ejson(c, `{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`)
	a, b := ejson(c, `{"validator":{"a":{"$exists":true}}}`), ejson(c, `{"validator":{"b":{"$exists":true}}}`)
	stale := render(c, model.Operation{Op: model.OpModifyCollection, Collection: "users", Body: b, Was: a, Expect: model.Expectation{UUID: make([]byte, 16)}})
	refused, err := backend.New().Render(c.Context(), stale.Render)
	c.Assert(err, qt.IsNil)
	// The release's own changes and refused units run here too.
	released, err := conformancefixture.Changes()
	c.Assert(err, qt.IsNil)
	releasedRefused, err := conformancefixture.Refused(c.Context())
	c.Assert(err, qt.IsNil)
	config := conformanceConfig(c)
	config.CredentialAddress = server.addressWithLogin(c, database, "conformance", conformance.Canary)
	config.Live = &conformance.Live{
		Address: address,
		Changes: append([]conformance.Change{
			{
				Name:   "index",
				Apply:  render(c, model.Operation{Op: model.OpCreateIndex, Collection: "users", Index: "a_1", Body: ejson(c, `{"key":{"a":{"$numberInt":"1"}},"name":"a_1"}`), Expect: expect}),
				Revert: render(c, model.Operation{Op: model.OpDropIndex, Collection: "users", Index: "a_1", Expect: model.Expectation{UUID: uuid, Index: spec}}),
			},
			{
				Name:   "validator",
				Apply:  render(c, model.Operation{Op: model.OpModifyCollection, Collection: "users", Body: b, Was: a, Expect: expect}),
				Revert: render(c, model.Operation{Op: model.OpModifyCollection, Collection: "users", Body: a, Was: b, Expect: expect}),
			},
		}, released...),
		Refused: append(refused.GetUnits(), releasedRefused...),
		Calls: []conformance.LiveCall{{
			Name: "history",
			Request: func(session *protocol.Session) proto.Message {
				return &protocol.ReadHistoryRequest{Scope: historyScope(session, ""), MaxRevisions: 100}
			},
		}},
	}

	report, err := conformance.Check(c.Context(), config)

	c.Assert(err, qt.IsNil)
	c.Assert(report.Err(), qt.IsNil)
	c.Assert(notApplicable(report), qt.DeepEquals, []string{
		"models.recorded: the configuration records no model identity",
	})
}

// notApplicable lists the checks of a report that did not apply, with the
// suite's reason.
func notApplicable(report *conformance.Report) []string {
	var out []string
	for _, result := range report.Results {
		if result.Status == conformance.NotApplicable {
			out = append(out, result.ID+": "+result.Detail)
		}
	}
	return out
}
