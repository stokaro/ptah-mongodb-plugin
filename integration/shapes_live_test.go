//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// shapes are collections that are not standard collections, declared as a
// user writes them.
var shapes = []declaration{
	{kind: model.KindCollection, name: "weather", doc: `{"timeseries":{"timeField":"t","metaField":"m"}}`},
	{kind: model.KindCollection, name: "hourly", doc: `{"timeseries":{"timeField":"t","granularity":"hours"},"expireAfterSeconds":{"$numberInt":"86400"}}`},
	{kind: model.KindCollection, name: "custom", doc: `{"timeseries":{"timeField":"t","bucketMaxSpanSeconds":{"$numberInt":"120"},"bucketRoundingSeconds":{"$numberInt":"120"}}}`},
	{kind: model.KindCollection, name: "clustered", doc: `{"clusteredIndex":{"key":{"_id":{"$numberInt":"1"}},"unique":true}}`},
	{kind: model.KindCollection, name: "expiring", doc: `{"clusteredIndex":{"key":{"_id":{"$numberInt":"1"}},"unique":true,"name":"byId"},"expireAfterSeconds":{"$numberInt":"60"}}`},
	{kind: model.KindCollection, name: "log", doc: `{"capped":true,"size":{"$numberLong":"70000"},"max":{"$numberLong":"5"}}`},
	{kind: model.KindIndex, collection: "weather", name: "m_1", doc: `{"key":{"m":{"$numberInt":"1"}}}`},
}

// bucketsByLine is what each line lists for the time-series collections
// beside them: 8.0 lists the bucket collections and system.views, since a
// time-series collection there is a view over its buckets, and the provider
// reports each as an object it does not describe; 9.0 lists none.
var bucketsByLine = map[string][]string{
	"8.0": {
		"collection system.buckets.custom UNREPRESENTABLE",
		"collection system.buckets.hourly UNREPRESENTABLE",
		"collection system.buckets.weather UNREPRESENTABLE",
		"collection system.views UNREPRESENTABLE",
	},
	"9.0": nil,
}

// Time-series, clustered and capped collections inspect back as their
// declarations. The index the server creates on a time-series collection's
// meta and time fields and the clustered index are never planned for
// removal, and the bucket collections MongoDB owns are reported as such. A
// time-series collection has no _id index.
func TestShapesRoundTripLive(t *testing.T) {
	c := testcheck.New(t)
	server := liveServer(c)
	database, address := server.freshDatabase(c)
	for _, d := range shapes {
		server.must(c, database, d.command(c))
	}
	client := startProvider(c)
	session := openSession(c, client, address)

	current, schema := currentState(c, client, session)
	changes := compareModels(c, client, database, desiredState(c, client, database, shapes), current)

	c.Assert(changes, qt.DeepEquals, []string(nil))
	c.Assert(subjects(c, schema), qt.DeepEquals, merged([]string{
		"collection clustered COMPLETE",
		"collection custom COMPLETE",
		"collection expiring COMPLETE",
		"collection hourly COMPLETE",
		"collection log COMPLETE",
		"collection weather COMPLETE",
		"index clustered/_id_ COMPLETE",
		"index expiring/byId COMPLETE",
		"index log/_id_ COMPLETE",
		"index weather/m_1 COMPLETE",
		"index weather/m_1_t_1 COMPLETE",
	}, bucketsByLine[server.line]))
}
