package guide_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/guide"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// page is a guide that marks one block of each kind and shows one
// illustration, as a page of docs/ writes them, inside a list item too.
const page = "---\ntitle: A guide\n---\n\n# A guide\n\n" +
	"Save this as `schema.hcl`:\n\n" +
	"<!-- guide: file schema.hcl -->\n```hcl\nmongodb_collection \"users\" {\n}\n```\n\n" +
	"<!-- guide: run -->\n```console exits=2\nptah schema inspect --db-url \"$MONGODB_URL\"\n```\n\n" +
	"<!-- guide: stderr -->\n```text\nError: <reason>\n```\n\n" +
	"<!-- guide: install -->\n```console\nptah providers install mongodb\n```\n\n" +
	"1. Read the lock:\n\n" +
	"   <!-- guide: mongosh -->\n   ```javascript\n   db.getCollection(\"ptah.locks\").find()\n   ```\n\n" +
	"<!-- guide: stdout -->\n```text\n[]\n```\n\n" +
	"```text illustration\nmongodb://host:27017/app\n```\n"

func TestParse_HappyPath(t *testing.T) {
	c := testcheck.New(t)

	steps, err := guide.Parse([]byte(page))

	c.Assert(err, qt.IsNil)
	c.Assert(steps, qt.DeepEquals, []guide.Step{
		{Kind: guide.File, Line: 10, Path: "schema.hcl", Body: "mongodb_collection \"users\" {\n}\n"},
		{Kind: guide.Run, Line: 16, Body: "ptah schema inspect --db-url \"$MONGODB_URL\"\n", Exit: 2},
		{Kind: guide.Stderr, Line: 21, Body: "Error: <reason>\n"},
		{Kind: guide.Install, Line: 26, Body: "ptah providers install mongodb\n"},
		{Kind: guide.Mongosh, Line: 33, Body: "db.getCollection(\"ptah.locks\").find()\n"},
		{Kind: guide.Stdout, Line: 38, Body: "[]\n"},
	})
}

// A page that marks no block is not a guide: it has no step, whatever its
// blocks are.
func TestParse_NotAGuide(t *testing.T) {
	c := testcheck.New(t)

	steps, err := guide.Parse([]byte("# Usage\n\n```console\nptah providers check --provider-engine mongodb\n```\n"))

	c.Assert(err, qt.IsNil)
	c.Assert(steps, qt.HasLen, 0)
}

func TestParse_FailurePath(t *testing.T) {
	for _, test := range []struct {
		name, page, want string
	}{
		{name: "an unmarked block", page: "<!-- guide: run -->\n```console\nptah version\n```\n\n```console\nptah version\n```\n",
			want: `(?s).*line 6: a block of a guide is a marked step or carries illustration after its language.*`},
		{name: "a marker above prose", page: "<!-- guide: run -->\nRun it.\n```console\nptah version\n```\n",
			want: `(?s).*line 1: a guide marker is not directly above a fenced block.*`},
		{name: "a marker at the end", page: "```text illustration\nx\n```\n<!-- guide: run -->\n",
			want: `(?s).*line 4: a guide marker is not directly above a fenced block.*`},
		{name: "an unknown kind", page: "<!-- guide: exec -->\n```console\nptah version\n```\n",
			want: `(?s).*guide marker "exec" is not one of file, run, install, mongosh, stdout or stderr.*`},
		{name: "a malformed marker", page: "<!-- guide:run-->x\n```console\nptah version\n```\n",
			want: `(?s).*line 1: a guide marker is <!-- guide: <kind> \[path\] --> on a line of its own.*`},
		{name: "a file without a path", page: "<!-- guide: file -->\n```hcl\nx\n```\n",
			want: `(?s).*a file marker names a relative path of plain names, not "".*`},
		{name: "a file outside the directory", page: "<!-- guide: file ../schema.hcl -->\n```hcl\nx\n```\n",
			want: `(?s).*a file marker names a relative path of plain names, not "\.\./schema\.hcl".*`},
		{name: "an absolute file", page: "<!-- guide: file /etc/passwd -->\n```text\nx\n```\n",
			want: `(?s).*a file marker names a relative path of plain names, not "/etc/passwd".*`},
		{name: "a run with an argument", page: "<!-- guide: run now -->\n```console\nptah version\n```\n",
			want: `(?s).*a run marker takes no argument.*`},
		{name: "a run in bash", page: "<!-- guide: run -->\n```bash\nptah version\n```\n",
			want: `(?s).*a run block is a console block, not "bash".*`},
		{name: "a mongosh script in json", page: "<!-- guide: mongosh -->\n```json\n{}\n```\n",
			want: `(?s).*a mongosh block is a javascript block, not "json".*`},
		{name: "output in console", page: "<!-- guide: run -->\n```console\nptah version\n```\n<!-- guide: stdout -->\n```console\nv1\n```\n",
			want: `(?s).*a stdout block is a text block, not "console".*`},
		{name: "output before any step", page: "<!-- guide: stdout -->\n```text\nv1\n```\n",
			want: `(?s).*line 1: stdout output follows no step that runs.*`},
		{name: "an install of something else", page: "<!-- guide: install -->\n```console\nptah providers install mongodb --version 1.0.0\n```\n",
			want: `(?s).*an install block holds "ptah providers install mongodb" alone.*`},
		{name: "an exit status on output", page: "<!-- guide: run -->\n```console\nptah version\n```\n<!-- guide: stdout -->\n```text exits=1\nv1\n```\n",
			want: `(?s).*only a run block declares an exit status.*`},
		{name: "a marked illustration", page: "<!-- guide: run -->\n```console illustration\nptah version\n```\n",
			want: `(?s).*a marked block is run, so it carries no illustration.*`},
		{name: "an empty run", page: "<!-- guide: run -->\n```console\n```\n",
			want: `(?s).*a run block is empty.*`},
		{name: "an open fence", page: "<!-- guide: run -->\n```console\nptah version\n",
			want: `(?s).*line 2: the fenced block is not closed.*`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			steps, err := guide.Parse([]byte(test.page))

			c.Assert(err, qt.ErrorIs, guide.ErrPage)
			c.Assert(err, qt.ErrorMatches, test.want)
			c.Assert(steps, qt.HasLen, 0)
		})
	}
}

func TestExpect_HappyPath(t *testing.T) {
	const output = "time=1 level=INFO msg=start\n" +
		"Installed github.com/stokaro/ptah-mongodb-plugin 0.4.0 for linux/amd64 (mongodb), minimum contract 26.9\n" +
		"executable: /home/u/.cache/ptah/providers/x\n"
	for _, test := range []struct{ name, want string }{
		{name: "a line in full", want: "executable: /home/u/.cache/ptah/providers/x\n"},
		{name: "a part of a line", want: "minimum contract 26.9"},
		{name: "placeholders", want: "Installed github.com/stokaro/ptah-mongodb-plugin <version> for <platform> (mongodb), minimum contract <contract>\n"},
		{name: "lines in order, blank lines left out", want: "msg=start\n\nexecutable: <path>\n"},
		{name: "a long line wrapped at its spaces", want: "Installed github.com/stokaro/ptah-mongodb-plugin <version>\n  for <platform> (mongodb),\n  minimum contract 26.9\n"},
		{name: "nothing", want: "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			c.Assert(guide.Expect(test.want, output), qt.IsNil)
		})
	}
}

func TestExpect_FailurePath(t *testing.T) {
	const output = "first\nsecond (with brackets)\n"
	for _, test := range []struct{ name, want, missing string }{
		{name: "a line not printed", want: "third\n", missing: `"third"`},
		{name: "lines out of order", want: "second\nfirst\n", missing: `"first"`},
		{name: "a placeholder that matches nothing", want: "first<rest>\n", missing: `"first<rest>"`},
		{name: "special characters are literal", want: "second (with .*)\n", missing: `"second \(with \.\*\)"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			err := guide.Expect(test.want, output)

			c.Assert(err, qt.ErrorIs, guide.ErrMissing)
			c.Assert(err, qt.ErrorMatches, `the output lacks a line the guide shows: `+test.missing)
		})
	}
}

// minimumGuides is the fewest guides docs/ holds. A guide that stops being
// one, because its markers went, drops below it.
const minimumGuides = 6

// Every page of docs/ reads: a guide's markers are well formed, and every
// other block of a guide is an illustration. The integration test runs the
// guides; this test fails a broken marker without a server.
func TestParse_DocsPages(t *testing.T) {
	c := testcheck.New(t)
	pages, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	c.Assert(err, qt.IsNil)
	guides := 0
	for _, name := range pages {
		t.Run(filepath.Base(name), func(t *testing.T) {
			c := testcheck.New(t)
			content, err := os.ReadFile(name) // #nosec G304 -- a page of the repository's docs/

			c.Assert(err, qt.IsNil)
			steps, err := guide.Parse(content)
			c.Assert(err, qt.IsNil)
			guides += min(len(steps), 1)
		})
	}
	c.Assert(guides >= minimumGuides, qt.IsTrue, qt.Commentf("docs/ holds %d guides, fewer than %d", guides, minimumGuides))
	c.Assert(strings.Join(pages, " "), qt.Contains, "getting-started.md")
}
