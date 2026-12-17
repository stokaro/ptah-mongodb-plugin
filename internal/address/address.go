// Package address reads the address a session opens: a mongodb:// or
// mongodb+srv:// URI, parsed by the MongoDB Go driver's own parser, whose
// path names the database the session targets.
//
// The target database is the URI path and nothing else. authSource names
// the database that holds the user's credentials, and the driver uses the
// path database as the default authSource when the URI names none; neither
// rule runs the other way, so a URI without a path database is refused even
// when it names an authSource.
//
// No error this package returns quotes the address or any part of it: an
// address carries credentials.
package address

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// Errors Parse returns. Each refusal wraps exactly one of them, and its text
// is fixed.
var (
	// ErrScheme reports an address that is not a MongoDB URI.
	ErrScheme = errors.New("the address is not a mongodb:// or mongodb+srv:// URI")
	// ErrInvalid reports a URI the driver's parser refuses.
	ErrInvalid = errors.New("the address is not a valid MongoDB URI")
	// ErrResolve reports a mongodb+srv:// URI whose SRV or TXT records could
	// not be read.
	ErrResolve = errors.New("the SRV record of the address could not be resolved")
	// ErrNoDatabase reports a URI without a target database.
	ErrNoDatabase = errors.New("the address names no database: write the target database as the URI path, " +
		"as in mongodb://host:27017/app; authSource names the database that holds the credentials, not the target")
	// ErrProtectedDatabase reports a URI whose path names admin, local or
	// config.
	ErrProtectedDatabase = errors.New("the address targets a database MongoDB owns (admin, local or config)")
)

// Target is a parsed address.
type Target struct {
	// URI is the address as given. It carries credentials and is never
	// written anywhere.
	URI string
	// Database is the target database: the URI path.
	Database string
	// SRV reports a mongodb+srv:// URI.
	SRV bool
	// Hosts are the hosts the URI names, or the hosts the SRV record of a
	// mongodb+srv:// URI names.
	Hosts []string
}

// Parse reads uri with the driver's parser. A mongodb+srv:// URI is resolved
// through DNS as the driver resolves it, so Parse is not pure for one.
func Parse(uri string) (Target, error) {
	if !strings.HasPrefix(uri, connstring.SchemeMongoDB+"://") && !strings.HasPrefix(uri, connstring.SchemeMongoDBSRV+"://") {
		return Target{}, ErrScheme
	}
	parsed, err := connstring.ParseAndValidate(uri)
	if err != nil {
		return Target{}, classify(err)
	}
	if err := checkDatabase(parsed.Database); err != nil {
		return Target{}, err
	}
	return Target{URI: uri, Database: parsed.Database, SRV: parsed.Scheme == connstring.SchemeMongoDBSRV, Hosts: parsed.Hosts}, nil
}

// Database returns the database uri targets, as Parse reads it, without
// resolving anything: the path of a mongodb+srv:// URI is read as the path of
// a mongodb:// URI with the same user and hosts, and its options, which may
// need the SRV scheme, are not read. Open still parses the whole URI.
func Database(uri string) (string, error) {
	rest, srv := strings.CutPrefix(uri, connstring.SchemeMongoDBSRV+"://")
	if srv {
		// The driver ends the user information at the first @ and the hosts
		// and path at the first ? after it.
		hosts := strings.Index(rest, "@") + 1
		if query := strings.Index(rest[hosts:], "?"); query >= 0 {
			rest = rest[:hosts+query]
		}
		uri = connstring.SchemeMongoDB + "://" + rest
	} else if !strings.HasPrefix(uri, connstring.SchemeMongoDB+"://") {
		return "", ErrScheme
	}
	parsed, err := connstring.ParseAndValidate(uri)
	if err != nil {
		return "", classify(err)
	}
	if err := checkDatabase(parsed.Database); err != nil {
		return "", err
	}
	return parsed.Database, nil
}

func checkDatabase(database string) error {
	if database == "" {
		return ErrNoDatabase
	}
	if err := model.ValidateDatabaseName(database); err != nil {
		return fmt.Errorf("%w: the URI path is not a database name MongoDB accepts", ErrInvalid)
	}
	if model.ProtectedDatabase(database) {
		return ErrProtectedDatabase
	}
	return nil
}

// classify maps a parser error to one of this package's errors. The driver's
// own text never reaches the caller: it may name an option, and this package
// promises a fixed text.
func classify(err error) error {
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr):
		return ErrResolve
	case errors.Is(err, connstring.ErrInvalidOption):
		return fmt.Errorf("%w: an option is invalid", ErrInvalid)
	case errors.Is(err, connstring.ErrInvalidPercentEncoding):
		return fmt.Errorf("%w: it contains an invalid percent-encoding", ErrInvalid)
	default:
		return ErrInvalid
	}
}
