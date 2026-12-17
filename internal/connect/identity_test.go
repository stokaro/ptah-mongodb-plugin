package connect_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

func reply(c *qt.C, text string) bson.Raw {
	c.Helper()
	var doc bson.Raw
	c.Assert(bson.UnmarshalExtJSON([]byte(text), false, &doc), qt.IsNil)
	return doc
}

// A server is identified from what hello and buildInfo say and from the
// address's hosts. The FerretDB and hosted-service signatures follow their
// documentation and the drivers' specification; no such server was measured.
func TestReadIdentity_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name             string
		hello, buildInfo string
		hosts            []string
		want             connect.Identity
	}{
		{"a mongod", `{"isWritablePrimary": true}`, `{"version": "9.0.9"}`, []string{"db.example.com:27017"}, connect.Identity{Version: "9.0.9"}},
		{"a mongos", `{"isWritablePrimary": true, "msg": "isdbgrid"}`, `{"version": "8.0.40"}`, nil, connect.Identity{Version: "8.0.40", Router: true}},
		{"a member of a shard's replica set, as 8.0.40 and 9.0.9 answer", `{"setName": "sh0", "isWritablePrimary": true, "isImplicitDefaultMajorityWC": true}`, `{"version": "9.0.9"}`, nil,
			connect.Identity{Version: "9.0.9", ShardMember: true}},
		{"a shard member whose implicit default write concern is not majority", `{"setName": "sh0", "isWritablePrimary": true, "isImplicitDefaultMajorityWC": false}`, `{"version": "8.0.40"}`, nil,
			connect.Identity{Version: "8.0.40", ShardMember: true}},
		{"a member of a plain replica set", `{"setName": "rs0", "isWritablePrimary": true}`, `{"version": "8.0.40"}`, nil, connect.Identity{Version: "8.0.40"}},
		{"FerretDB 1", `{"isWritablePrimary": true}`, `{"version": "7.0.77", "ferretdbVersion": "v1.24.0"}`, nil, connect.Identity{Version: "7.0.77", FerretDB: true}},
		{"FerretDB 2", `{"isWritablePrimary": true}`, `{"version": "7.0.77", "ferretdb": {"version": "v2.1.0"}}`, nil, connect.Identity{Version: "7.0.77", FerretDB: true}},
		{"Amazon DocumentDB", `{"isWritablePrimary": true}`, `{"version": "5.0.0"}`, []string{"docs.cluster-c1.eu-west-1.docdb.amazonaws.com:27017"},
			connect.Identity{Version: "5.0.0", Hosted: "Amazon DocumentDB"}},
		{"Amazon DocumentDB elastic, spelled in capitals", `{"isWritablePrimary": true}`, `{"version": "5.0.0"}`, []string{"DOCS-123.EU-WEST-1.DOCDB-ELASTIC.AMAZONAWS.COM"},
			connect.Identity{Version: "5.0.0", Hosted: "Amazon DocumentDB"}},
		{"Azure Cosmos DB", `{"isWritablePrimary": true}`, `{"version": "4.2.0"}`, []string{"replica.example.com:27017", "acct.mongo.cosmos.azure.com:10255"},
			connect.Identity{Version: "4.2.0", Hosted: "Azure Cosmos DB"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got, err := connect.ReadIdentity(reply(c, test.hello), reply(c, test.buildInfo), test.hosts)

			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.DeepEquals, test.want)
		})
	}
}

func TestReadIdentity_FailurePath(t *testing.T) {
	c := testcheck.New(t)

	got, err := connect.ReadIdentity(reply(c, `{}`), bson.Raw{0x05, 0x00}, nil)

	c.Assert(err, qt.IsNotNil)
	c.Assert(got, qt.DeepEquals, connect.Identity{})
}
