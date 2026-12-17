// Command conformance-fixtures writes conformance/fixtures.json, the
// fixture file the release's conformance step runs, from the calls and
// changes the integration tests give the suite. It keeps the model
// identities the file records and adds the provider's own. Run it from the
// repository root:
//
//	go run ./cmd/conformance-fixtures
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/stokaro/ptah-mongodb-plugin/internal/conformancefixture"
)

// dir and name are the fixture file's directory, relative to the
// repository root, and its name.
const (
	dir  = "conformance"
	name = "fixtures.json"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	recorded, err := root.ReadFile(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	out, err := conformancefixture.Fixtures(context.Background(), recorded)
	if err != nil {
		return err
	}
	return root.WriteFile(name, out, 0o600)
}
