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
	}{
		{"a host and a database", "mongodb://localhost:27017/app", "app"},
		{"credentials", "mongodb://user:s3cret@localhost/app", "app"},
		{"credentials checked against another database", "mongodb://user:s3cret@localhost/app?authSource=admin", "app"},
		{"a replica set", "mongodb://a:27017,b:27017/App_2?replicaSet=rs0&readPreference=secondary", "App_2"},
		{"a percent-encoded password", "mongodb://user:p%40ss@localhost/app", "app"},
		{"a database name with a dash", "mongodb://localhost/my-app", "my-app"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			target, err := address.Parse(test.uri)

			c.Assert(err, qt.IsNil)
			c.Assert(target, qt.DeepEquals, address.Target{URI: test.uri, Database: test.database})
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
