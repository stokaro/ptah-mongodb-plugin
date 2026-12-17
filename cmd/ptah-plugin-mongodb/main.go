// Command ptah-plugin-mongodb serves MongoDB to Ptah through the
// experimental provider protocol. Ptah starts it as a subprocess; it is not
// a command-line tool.
package main

import (
	"fmt"
	"os"

	"ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
)

func main() {
	if err := runtime.Serve(backend.Server()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
