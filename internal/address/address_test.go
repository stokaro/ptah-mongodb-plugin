package address_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/address"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// The target database is the URI path, and only the path: authSource names
// where the credentials live and never stands in for it.
func TestParse_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, uri, database string
		hosts               []string
	}{
		{"a host and a database", "mongodb://localhost:27017/app", "app", []string{"localhost:27017"}},
		{"credentials", "mongodb://user:s3cret@localhost/app", "app", []string{"localhost"}},
		{"credentials checked against another database", "mongodb://user:s3cret@localhost/app?authSource=admin", "app", []string{"localhost"}},
		{"a replica set", "mongodb://a:27017,b:27017/App_2?replicaSet=rs0&readPreference=secondary", "App_2", []string{"a:27017", "b:27017"}},
		{"a percent-encoded password", "mongodb://user:p%40ss@localhost/app", "app", []string{"localhost"}},
		{"a database name with a dash", "mongodb://localhost/my-app", "my-app", []string{"localhost"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			target, err := address.Parse(test.uri)

			c.Assert(err, qt.IsNil)
			c.Assert(target, qt.DeepEquals, address.Target{URI: test.uri, Database: test.database, Hosts: test.hosts})
		})
	}
}

// Database reads the path as Parse does and resolves nothing: an SRV
// address with a host that has no SRV record still names its database, and
// options that only the SRV scheme takes are not read.
func TestDatabase_HappyPath(t *testing.T) {
	for _, test := range []struct {
		name, uri, database string
	}{
		{"a host and a database", "mongodb://localhost:27017/app", "app"},
		{"credentials and options", "mongodb://user:s3cret@a,b/app?replicaSet=rs0&authSource=admin", "app"},
		{"an SRV address", "mongodb+srv://user:s3cret@cluster.invalid/app", "app"},
		{"an SRV address with SRV options", "mongodb+srv://user:s3cret@cluster.invalid/app?srvServiceName=db&srvMaxHosts=2", "app"},
		{"an SRV address whose password holds a question mark", "mongodb+srv://user:s3?cret@cluster.invalid/app?tls=true", "app"},
		{"a percent-encoded path", "mongodb+srv://cluster.invalid/my%2Dapp", "my-app"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			database, err := address.Database(test.uri)

			c.Assert(err, qt.IsNil)
			c.Assert(database, qt.Equals, test.database)
		})
	}
}

func TestDatabase_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, uri string
		want      error
	}{
		{"another scheme", "postgres://user:s3cret@localhost/app", address.ErrScheme},
		{"no database", "mongodb+srv://user:s3cret@cluster.invalid/?authSource=app", address.ErrNoDatabase},
		{"the admin database", "mongodb+srv://user:s3cret@cluster.invalid/admin", address.ErrProtectedDatabase},
		{"a database name MongoDB refuses", "mongodb://user:s3cret@localhost/a%24b", address.ErrInvalid},
		{"an invalid option", "mongodb://user:s3cret@localhost/app?tls=maybe", address.ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			database, err := address.Database(test.uri)

			c.Assert(err, qt.ErrorIs, test.want)
			c.Assert(err.Error(), qt.Not(qt.Contains), "s3cret")
			c.Assert(database, qt.Equals, "")
		})
	}
}

// No refusal quotes the address: each is the package's fixed text, so the
// password in every row stays out of it.
func TestParse_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, uri string
		want      error
	}{
		{"another scheme", "postgres://user:s3cret@localhost/app", address.ErrScheme},
		{"no scheme", "user:s3cret@localhost/app", address.ErrScheme},
		{"no database", "mongodb://user:s3cret@localhost:27017", address.ErrNoDatabase},
		{"an empty path", "mongodb://user:s3cret@localhost:27017/", address.ErrNoDatabase},
		{"authSource alone", "mongodb://user:s3cret@localhost/?authSource=app", address.ErrNoDatabase},
		{"the admin database", "mongodb://user:s3cret@localhost/admin", address.ErrProtectedDatabase},
		{"the local database", "mongodb://user:s3cret@localhost/local", address.ErrProtectedDatabase},
		{"the config database", "mongodb://user:s3cret@localhost/config", address.ErrProtectedDatabase},
		{"a database name MongoDB refuses", "mongodb://user:s3cret@localhost/a%24b", address.ErrInvalid},
		{"an option value the parser refuses", "mongodb://user:s3cret@localhost/app?tls=maybe", address.ErrInvalid},
		{"an invalid percent-encoding", "mongodb://user:s3cret%zz@localhost/app", address.ErrInvalid},
		{"no host", "mongodb://user:s3cret@/app", address.ErrInvalid},
		{"an SRV address with a port", "mongodb+srv://user:s3cret@cluster.example.com:27017/app", address.ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			target, err := address.Parse(test.uri)

			c.Assert(err, qt.ErrorIs, test.want)
			c.Assert(err.Error(), qt.Not(qt.Contains), "s3cret")
			c.Assert(err.Error(), qt.Not(qt.Contains), "localhost")
			c.Assert(target, qt.DeepEquals, address.Target{})
		})
	}
}
