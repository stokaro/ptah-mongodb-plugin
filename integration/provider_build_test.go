//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
)

// providerBinaryVariable names a provider binary built elsewhere, such as the
// one a release archives, so the release workflow tests the provider it
// publishes rather than a build of its own.
const providerBinaryVariable = "PTAH_MONGODB_PROVIDER_BIN"

// providerBuild is the provider binary this test process compiled, in a
// directory TestMain removes, or the reason it could not be built. One build
// serves every test, and a failed build is not retried by each test after it.
var providerBuild struct {
	sync.Mutex
	done                         bool
	dir, binary, digest, failure string
}

func TestMain(m *testing.M) {
	code := m.Run()
	providerBuild.Lock()
	if providerBuild.dir != "" {
		_ = os.RemoveAll(providerBuild.dir)
	}
	providerBuild.Unlock()
	os.Exit(code)
}

// providerBinary returns the provider binary and its digest.
func providerBinary(c *qt.C) (binary, digest string) {
	c.Helper()
	providerBuild.Lock()
	defer providerBuild.Unlock()
	if !providerBuild.done {
		providerBuild.failure = buildProvider()
		providerBuild.done = true
	}
	c.Assert(providerBuild.failure, qt.Equals, "")
	return providerBuild.binary, providerBuild.digest
}

// buildProvider compiles the provider, with the race detector when this test
// binary has it, and returns why it could not, or the empty string. The
// caller holds providerBuild.
func buildProvider() string {
	if prebuilt := os.Getenv(providerBinaryVariable); prebuilt != "" {
		return useProvider(prebuilt)
	}
	dir, err := os.MkdirTemp("", "ptah-plugin-mongodb-build-")
	if err != nil {
		return err.Error()
	}
	providerBuild.dir = dir
	name := "ptah-plugin-mongodb"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(dir, name)
	args := []string{"build", "-o", binary}
	if raceEnabled {
		args = append(args, "-race")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// #nosec G204 -- the go tool with this test's own build flags and output path
	output, err := exec.CommandContext(ctx, "go", append(args, "../cmd/ptah-plugin-mongodb")...).CombinedOutput()
	if err != nil {
		return fmt.Sprintf("build provider: %v: %s", err, output)
	}
	return useProvider(binary)
}

// useProvider takes the binary at path as the provider, with its digest, and
// returns why it cannot, or the empty string. The caller holds providerBuild.
func useProvider(path string) string {
	contents, err := os.ReadFile(path) // #nosec G304 G703 -- the binary this test built, or the one the release workflow names
	if err != nil {
		return fmt.Sprintf("read the provider: %v", err)
	}
	digest := sha256.Sum256(contents)
	providerBuild.binary, providerBuild.digest = path, hex.EncodeToString(digest[:])
	return ""
}
