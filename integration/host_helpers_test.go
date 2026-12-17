//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// The variables of the host tests, the TestHost* tests that drive Ptah's
// own binary against the provider and a live server. A host test without
// the binary fails; none skips.
const (
	// hostVariable is the path of the ptah binary the host tests run, built
	// from the Ptah ref the CI leg resolved.
	hostVariable = "PTAH_HOST_TEST_BIN"
	// hostRefVariable names that ref. It is only written to the log.
	hostRefVariable = "PTAH_HOST_TEST_REF"
)

// hostCommandTimeout bounds one ptah command.
const hostCommandTimeout = 3 * time.Minute

// cli runs the ptah binary the environment names in a working directory of
// its own, with a manifest that pins the provider this test binary built.
type cli struct {
	binary, manifest, dir string
}

// newCLI returns the host of a test: the ptah binary, a manifest naming the
// provider under test with its digest, and an empty working directory, so
// no ptah.yaml or atlas.hcl of the caller's is read.
func newCLI(c *qt.C) cli {
	c.Helper()
	binary := os.Getenv(hostVariable)
	c.Assert(binary, qt.Not(qt.Equals), "", qt.Commentf("%s names the ptah binary the host tests run", hostVariable))
	c.Assert(filepath.IsAbs(binary), qt.IsTrue, qt.Commentf("%s is an absolute path: %s", hostVariable, binary))
	info, err := os.Stat(binary) // #nosec G703 -- the binary the test environment names
	c.Assert(err, qt.IsNil)
	c.Assert(info.Mode().IsRegular(), qt.IsTrue)
	c.Logf("host %s at ref %q", binary, os.Getenv(hostRefVariable))
	provider, digest := providerBinary(c)
	manifest, err := json.Marshal(map[string]any{
		"format_version": 2,
		"providers": []any{map[string]any{
			"executable":  provider,
			"sha256":      digest,
			"provider_id": backend.ProviderID,
			"engines":     []any{map[string]any{"id": model.Engine, "aliases": []string{backend.SRVScheme}}},
		}},
	})
	c.Assert(err, qt.IsNil)
	dir := c.TempDir()
	path := filepath.Join(dir, "providers.json")
	c.Assert(os.WriteFile(path, manifest, 0o600), qt.IsNil)
	work := filepath.Join(dir, "work")
	c.Assert(os.Mkdir(work, 0o700), qt.IsNil)
	return cli{binary: binary, manifest: path, dir: work}
}

// provider returns the flags that select the provider under test.
func (h cli) provider() []string {
	return []string{"--provider-config", h.manifest, "--provider-engine", model.Engine}
}

// path returns name inside the working directory.
func (h cli) path(name string) string {
	return filepath.Join(h.dir, name)
}

// write writes a file of the working directory, creating its directory.
func (h cli) write(c *qt.C, name, content string) {
	c.Helper()
	c.Assert(os.MkdirAll(filepath.Dir(h.path(name)), 0o700), qt.IsNil)
	c.Assert(os.WriteFile(h.path(name), []byte(content), 0o600), qt.IsNil)
}

// read reads a file of the working directory.
func (h cli) read(c *qt.C, name string) string {
	c.Helper()
	content, err := os.ReadFile(h.path(name))
	c.Assert(err, qt.IsNil)
	return string(content)
}

// ran is what one ptah command printed and how it exited.
type ran struct {
	stdout, stderr string
	code           int
}

// output is everything the command printed.
func (r ran) output() string {
	return r.stdout + r.stderr
}

// command returns ptah with args, ready to start in the working directory,
// with stdin empty and every PTAH_ variable of the environment removed, so
// only the flags a test passes configure it.
func (h cli) command(ctx context.Context, args ...string) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	cmd = exec.CommandContext(ctx, h.binary, args...) // #nosec G204 -- the binary the test environment names
	cmd.Dir = h.dir
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "PTAH_") {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

// run runs ptah with args and returns what it printed and its exit code. A
// command that could not start or did not exit fails the test.
func (h cli) run(c *qt.C, args ...string) ran {
	c.Helper()
	return h.runWithInput(c, "", args...)
}

// runWithInput is run with input on ptah's stdin.
func (h cli) runWithInput(c *qt.C, input string, args ...string) ran {
	c.Helper()
	ctx, cancel := context.WithTimeout(c.Context(), hostCommandTimeout)
	defer cancel()
	cmd, stdout, stderr := h.command(ctx, args...)
	cmd.Stdin = strings.NewReader(input)
	err := cmd.Run()
	result := ran{stdout: stdout.String(), stderr: stderr.String()}
	c.Logf("ptah %s\nexit: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, result.stdout, result.stderr)
	result.code = exitCode(c, err)
	return result
}

// background is a ptah command running while the test goes on.
type background struct {
	cmd            *exec.Cmd
	stdout, stderr *bytes.Buffer
	// exited is closed once the command exited; err is what Wait returned,
	// set before.
	exited chan struct{}
	err    error
}

// start starts ptah with args and returns while it runs. The test stops it
// when it ends.
func (h cli) start(c *qt.C, args ...string) *background {
	c.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hostCommandTimeout)
	cmd, stdout, stderr := h.command(ctx, args...)
	c.Assert(cmd.Start(), qt.IsNil)
	running := &background{cmd: cmd, stdout: stdout, stderr: stderr, exited: make(chan struct{})}
	go func() {
		running.err = cmd.Wait()
		cancel()
		close(running.exited)
	}()
	c.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-running.exited
	})
	return running
}

// wait waits for the command to exit and returns what it printed.
func (b *background) wait(c *qt.C) ran {
	c.Helper()
	<-b.exited
	result := ran{stdout: b.stdout.String(), stderr: b.stderr.String()}
	c.Logf("ptah %s\nexit: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(b.cmd.Args[1:], " "), b.err, result.stdout, result.stderr)
	result.code = exitCode(c, b.err)
	return result
}

// kill ends the command as a crash would, with no chance to clean up, and
// waits for it.
func (b *background) kill(c *qt.C) {
	c.Helper()
	c.Assert(b.cmd.Process.Kill(), qt.IsNil)
	<-b.exited
}

// exitCode reads the exit code of a finished command. A command that did
// not start or was ended by the test's deadline fails the test.
func exitCode(c *qt.C, err error) int {
	c.Helper()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	c.Assert(err, qt.IsNil)
	return 0
}

// waitFor polls condition until it holds or a minute passes.
func waitFor(c *qt.C, what string, condition func() bool) {
	c.Helper()
	deadline := time.Now().Add(time.Minute)
	for !condition() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	c.Assert(condition(), qt.IsTrue, qt.Commentf("%s in time", what))
}

// revisions returns the revisions of the migration history Ptah keeps in
// database, as "version state direction applied/total", or none while Ptah
// keeps no history there.
func (s server) revisions(c *qt.C, database string) []string {
	c.Helper()
	var history struct {
		Revisions []struct {
			Version   string `bson:"version"`
			State     string `bson:"state"`
			Direction string `bson:"direction"`
			Applied   int64  `bson:"applied"`
			Total     int64  `bson:"total"`
		} `bson:"revisions"`
	}
	err := s.client.Database(database).Collection(model.HistoryCollection).FindOne(c.Context(), bson.D{}).Decode(&history)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil
	}
	c.Assert(err, qt.IsNil)
	out := make([]string, 0, len(history.Revisions))
	for _, revision := range history.Revisions {
		out = append(out, strings.Join([]string{revision.Version, revision.State, revision.Direction,
			strconv.FormatInt(revision.Applied, 10) + "/" + strconv.FormatInt(revision.Total, 10)}, " "))
	}
	return out
}

// namespaces returns the collections and views of database a user made, as
// "name options" with the options as canonical Extended JSON, sorted by
// name. MongoDB's own collections and the provider's storage are left out.
func (s server) namespaces(c *qt.C, database string) []string {
	c.Helper()
	specs, err := s.client.Database(database).ListCollectionSpecifications(c.Context(), bson.D{})
	c.Assert(err, qt.IsNil)
	var out []string
	for _, spec := range specs {
		if model.ProtectedCollection(spec.Name) || strings.HasPrefix(spec.Name, "ptah.") {
			continue
		}
		options, err := bson.MarshalExtJSON(spec.Options, true, false)
		c.Assert(err, qt.IsNil)
		out = append(out, spec.Type+" "+spec.Name+" "+string(options))
	}
	slices.Sort(out)
	return out
}

// indexSpecs returns the specifications of collection's indexes as
// canonical Extended JSON, in the order listIndexes reports them.
func (s server) indexSpecs(c *qt.C, database, collection string) []string {
	c.Helper()
	cursor, err := s.client.Database(database).Collection(collection).Indexes().List(c.Context())
	c.Assert(err, qt.IsNil)
	var specs []bson.Raw
	c.Assert(cursor.All(c.Context(), &specs), qt.IsNil)
	out := make([]string, 0, len(specs))
	for _, spec := range specs {
		text, err := bson.MarshalExtJSON(spec, true, false)
		c.Assert(err, qt.IsNil)
		out = append(out, string(text))
	}
	return out
}

// settleBatches waits until the record of the unit in flight stops
// changing: the provider of a killed host stops at its next batch, once it
// sees the call canceled.
func (s server) settleBatches(c *qt.C, database string) {
	c.Helper()
	previous := int64(-1)
	waitFor(c, "the backfill stopped", func() bool {
		time.Sleep(500 * time.Millisecond)
		current := s.savedBatches(c.Context(), database)
		settled := current == previous
		previous = current
		return settled
	})
}
