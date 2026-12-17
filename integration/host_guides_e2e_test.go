//go:build integration

package integration_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/guide"
	"github.com/stokaro/ptah-mongodb-plugin/internal/releasemanifest"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// The variables of the guide test. Without the first two, each guide
// installs the provider this test built, from a release the test lays out
// and serves itself.
const (
	// guideVersionVariable is the provider release a guide's install step
	// installs. Set alone, the step downloads it from GitHub, as a reader
	// does: the release workflow sets it once the release is published.
	guideVersionVariable = "PTAH_GUIDE_TEST_INSTALL_VERSION"
	// guideBaseVariable is a mirror of GitHub's release download layout that
	// holds that version, passed to ptah providers install as
	// --download-base-url: the release workflow serves the archives
	// GoReleaser built, before it publishes them.
	guideBaseVariable = "PTAH_GUIDE_TEST_INSTALL_BASE"
	// guideMongoshVariable is the command that runs mongosh, such as
	// "docker run --rm --network host --entrypoint mongosh mongo:9.0", split
	// at spaces.
	// The test appends the guide's address, --quiet and --eval with the
	// script. A guide with a mongosh step fails without it.
	guideMongoshVariable = "PTAH_GUIDE_TEST_MONGOSH"
)

// guideRelease is the version of the release the test serves itself.
const guideRelease = "0.0.0-guide"

// releaseProject is the archive prefix and executable name of a release, as
// cmd/provider-manifest and .goreleaser.yaml name them.
const releaseProject = "ptah-plugin-mongodb"

// minimumGuides is the fewest guides the test runs, so a page that stops
// being a guide is noticed rather than dropped from the run.
const minimumGuides = 6

// TestHostGuides follows every guide of docs/ as a reader does, against the
// live server: it saves each file a guide shows, runs each command with the
// ptah binary the environment names first on PATH, and checks the output the
// guide shows. Each guide starts from an empty working directory, a home with
// no provider installed, and a database of its own that $MONGODB_URL names.
// The install step installs the release the test chooses; the guide shows
// the command alone. The steps run under sh, so the test runs on Linux and
// macOS.
func TestHostGuides(t *testing.T) {
	c := testcheck.New(t)
	live := liveServer(c)
	ptah := hostBinary(c)
	install := guideInstall(c)
	mongosh := strings.Fields(os.Getenv(guideMongoshVariable))
	pages := guidePages(c)

	for _, page := range pages {
		t.Run(page.name, func(t *testing.T) {
			c := testcheck.New(t)
			_, address := live.freshDatabase(c)
			reader := newGuideReader(c, ptah, address, install, mongosh)

			for _, step := range page.steps {
				reader.follow(c, page.name, step)
			}
		})
	}
	c.Assert(len(pages) >= minimumGuides, qt.IsTrue, qt.Commentf("docs/ holds %d guides, fewer than %d", len(pages), minimumGuides))
}

// guidePage is one page of docs/ that marks steps.
type guidePage struct {
	name  string
	steps []guide.Step
}

// guidePages reads every page of docs/ and returns the guides among them, in
// file name order.
func guidePages(c *qt.C) []guidePage {
	c.Helper()
	names, err := filepath.Glob(filepath.Join("..", "docs", "*.md"))
	c.Assert(err, qt.IsNil)
	var pages []guidePage
	for _, name := range names {
		content, err := os.ReadFile(name) // #nosec G304 -- a page of the repository's docs/
		c.Assert(err, qt.IsNil)
		steps, err := guide.Parse(content)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", name))
		if len(steps) > 0 {
			pages = append(pages, guidePage{name: filepath.Base(name), steps: steps})
		}
	}
	return pages
}

// hostBinary returns the ptah binary the environment names.
func hostBinary(c *qt.C) string {
	c.Helper()
	binary := os.Getenv(hostVariable)
	c.Assert(binary, qt.Not(qt.Equals), "", qt.Commentf("%s names the ptah binary the host tests run", hostVariable))
	c.Assert(filepath.IsAbs(binary), qt.IsTrue, qt.Commentf("%s is an absolute path: %s", hostVariable, binary))
	c.Logf("host %s at ref %q", binary, os.Getenv(hostRefVariable))
	return binary
}

// guideInstall returns the flags the install step adds to ptah providers
// install mongodb: the release the environment names, or a release of the
// provider this test built, served by the test.
func guideInstall(c *qt.C) []string {
	c.Helper()
	version, base := os.Getenv(guideVersionVariable), os.Getenv(guideBaseVariable)
	switch {
	case version != "" && base != "":
		c.Logf("guides install release %s from %s", version, base)
		return []string{"--version", version, "--download-base-url", base}
	case version != "":
		c.Logf("guides install release %s from GitHub", version)
		return []string{"--version", version}
	default:
		c.Assert(base, qt.Equals, "", qt.Commentf("%s needs %s", guideBaseVariable, guideVersionVariable))
		return []string{"--version", guideRelease, "--download-base-url", serveRelease(c)}
	}
}

// serveRelease lays out a release of the provider this test built, at
// guideRelease, as GitHub serves a release's assets: the archive for this
// platform, ptah-provider.json and checksums.txt. It returns the base the
// installer reads it from.
func serveRelease(c *qt.C) string {
	c.Helper()
	binary, _ := providerBinary(c)
	executable, err := os.ReadFile(binary) // #nosec G304 -- the provider this test built
	c.Assert(err, qt.IsNil)
	manifest, err := releasemanifest.BuildProvider(backend.Description(), guideRelease, releaseProject, releaseProject)
	c.Assert(err, qt.IsNil)
	archive, name := releaseArchive(c, executable)

	repository := strings.TrimPrefix(backend.ProviderID, "github.com/")
	root := c.TempDir()
	dir := filepath.Join(root, filepath.FromSlash(repository), "releases", "download", "v"+guideRelease)
	c.Assert(os.MkdirAll(dir, 0o700), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(dir, name), archive, 0o600), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(dir, releasemanifest.ProviderDocumentName), manifest, 0o600), qt.IsNil)
	// checksums.txt lists every asset the installer reads, as GoReleaser's
	// does.
	sums := checksumLine(archive, name) + checksumLine(manifest, releasemanifest.ProviderDocumentName)
	c.Assert(os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(sums), 0o600), qt.IsNil)

	server := httptest.NewServer(http.FileServer(http.Dir(root)))
	c.Cleanup(server.Close)
	return server.URL
}

// checksumLine is the line of checksums.txt for an asset.
func checksumLine(content []byte, name string) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:]) + "  " + name + "\n"
}

// releaseArchive packs executable as the release archive of this platform
// packs it, and returns the archive and its name.
func releaseArchive(c *qt.C, executable []byte) (archive []byte, name string) {
	c.Helper()
	base := fmt.Sprintf("%s_%s_%s_%s", releaseProject, guideRelease, runtime.GOOS, runtime.GOARCH)
	var out bytes.Buffer
	if runtime.GOOS == "windows" {
		writer := zip.NewWriter(&out)
		file, err := writer.Create(releaseProject + ".exe")
		c.Assert(err, qt.IsNil)
		_, err = file.Write(executable)
		c.Assert(err, qt.IsNil)
		c.Assert(writer.Close(), qt.IsNil)
		return out.Bytes(), base + ".zip"
	}
	compressed := gzip.NewWriter(&out)
	writer := tar.NewWriter(compressed)
	c.Assert(writer.WriteHeader(&tar.Header{Name: releaseProject, Mode: 0o755, Size: int64(len(executable)), Typeflag: tar.TypeReg}), qt.IsNil)
	_, err := writer.Write(executable)
	c.Assert(err, qt.IsNil)
	c.Assert(writer.Close(), qt.IsNil)
	c.Assert(compressed.Close(), qt.IsNil)
	return out.Bytes(), base + ".tar.gz"
}

// guideReader follows one guide: its working directory, its environment and
// what the last step that ran printed.
type guideReader struct {
	dir, address string
	env          []string
	install      []string
	mongosh      []string
	last         ran
}

// newGuideReader returns a reader in an empty working directory, with ptah
// first on PATH, a home and cache directories of its own, no PTAH_ variable
// of the test's environment, and MONGODB_URL set to address.
func newGuideReader(c *qt.C, ptah, address string, install, mongosh []string) *guideReader {
	c.Helper()
	root := c.TempDir()
	bin, home, work := filepath.Join(root, "bin"), filepath.Join(root, "home"), filepath.Join(root, "work")
	for _, dir := range []string{bin, home, work} {
		c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	}
	c.Assert(os.Symlink(ptah, filepath.Join(bin, "ptah")), qt.IsNil)
	var env []string
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if strings.HasPrefix(name, "PTAH_") || strings.HasPrefix(name, "XDG_") ||
			strings.EqualFold(name, "PATH") || name == "HOME" || name == "MONGODB_URL" {
			continue
		}
		env = append(env, variable)
	}
	env = append(env,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+home,
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"LOCALAPPDATA="+filepath.Join(home, "AppData", "Local"),
		"APPDATA="+filepath.Join(home, "AppData", "Roaming"),
		"MONGODB_URL="+address,
	)
	return &guideReader{dir: work, address: address, env: env, install: install, mongosh: mongosh}
}

// follow takes one step of page.
func (r *guideReader) follow(c *qt.C, page string, step guide.Step) {
	c.Helper()
	at := qt.Commentf("%s:%d", page, step.Line)
	switch step.Kind {
	case guide.File:
		path := filepath.Join(r.dir, filepath.FromSlash(step.Path))
		// guide.Parse accepts only a relative path of plain names, so path is
		// under the reader's directory.
		c.Assert(os.MkdirAll(filepath.Dir(path), 0o700), qt.IsNil, at)       // #nosec G703 -- under the reader's directory
		c.Assert(os.WriteFile(path, []byte(step.Body), 0o600), qt.IsNil, at) // #nosec G703 -- under the reader's directory
	case guide.Run:
		r.last = r.run(c, r.env, "sh", "-e", "-c", step.Body)
		c.Assert(r.last.code, qt.Equals, step.Exit, at, qt.Commentf("stdout:\n%s\nstderr:\n%s", r.last.stdout, r.last.stderr))
	case guide.Install:
		r.last = r.run(c, r.env, "ptah", append(strings.Fields(guide.InstallCommand)[1:], r.install...)...)
		c.Assert(r.last.code, qt.Equals, 0, at, qt.Commentf("stdout:\n%s\nstderr:\n%s", r.last.stdout, r.last.stderr))
	case guide.Mongosh:
		c.Assert(r.mongosh, qt.Not(qt.HasLen), 0, at, qt.Commentf("%s names the command that runs mongosh", guideMongoshVariable))
		// mongosh is the test's tool, not the reader's: it runs in the
		// test's environment, which configures docker.
		args := append(slices.Clone(r.mongosh[1:]), r.address, "--quiet", "--eval", step.Body)
		r.last = r.run(c, os.Environ(), r.mongosh[0], args...)
		c.Assert(r.last.code, qt.Equals, 0, at, qt.Commentf("stdout:\n%s\nstderr:\n%s", r.last.stdout, r.last.stderr))
	case guide.Stdout:
		c.Assert(guide.Expect(step.Body, r.last.stdout), qt.IsNil, at, qt.Commentf("stdout:\n%s", r.last.stdout))
	case guide.Stderr:
		c.Assert(guide.Expect(step.Body, r.last.stderr), qt.IsNil, at, qt.Commentf("stderr:\n%s", r.last.stderr))
	default:
		c.Fatalf("%s: step of kind %s", at, step.Kind)
	}
}

// run runs a program in the reader's working directory with env, with stdin
// empty, and returns what it printed and its exit code. The PATH of env finds
// the program.
func (r *guideReader) run(c *qt.C, env []string, program string, args ...string) ran {
	c.Helper()
	ctx, cancel := context.WithTimeout(c.Context(), hostCommandTimeout)
	defer cancel()
	path, err := lookPath(program, env)
	c.Assert(err, qt.IsNil)
	cmd := exec.CommandContext(ctx, path, args...) // #nosec G204 G702 -- a step of a guide of this repository
	cmd.Dir, cmd.Env, cmd.Stdin = r.dir, env, strings.NewReader("")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	result := ran{stdout: stdout.String(), stderr: stderr.String()}
	c.Logf("%s %s\nexit: %v\nstdout:\n%s\nstderr:\n%s", program, strings.Join(args, " "), err, result.stdout, result.stderr)
	result.code = exitCode(c, err)
	return result
}

// lookPath finds program on the PATH of env.
func lookPath(program string, env []string) (string, error) {
	for _, variable := range env {
		if value, found := strings.CutPrefix(variable, "PATH="); found {
			for _, dir := range filepath.SplitList(value) {
				candidate := filepath.Join(dir, program)
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() { // #nosec G703 -- a directory of the reader's PATH
					return candidate, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%s is on no directory of the guide's PATH: %w", program, exec.ErrNotFound)
}
