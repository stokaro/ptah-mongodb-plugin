// Package guide reads the runnable guides in docs/: the steps a page marks
// for a reader to follow, in page order, and the output it says they print.
// The integration test that runs the guides against a live server reads them
// through this package, so a guide's commands are written on the page and
// nowhere else, and a step removed from the page leaves the run.
//
// A page marks a fenced block with an HTML comment on the line directly above
// its opening fence. The documentation site renders no HTML comment, so the
// marker is invisible to a reader:
//
//	<!-- guide: file schema.hcl -->  the block is a file the reader saves under that path
//	<!-- guide: run -->              a console block of commands the reader runs
//	<!-- guide: install -->          the console block that installs the provider
//	<!-- guide: mongosh -->          a javascript block the reader runs in mongosh
//	<!-- guide: stdout -->           a text block the step above prints on standard output
//	<!-- guide: stderr -->           a text block the step above prints on standard error
//
// A run block that is meant to end with a status other than 0 declares it
// after its language, as Ptah's documentation does: ```console exits=2.
//
// In a page that marks any block, every other fenced block carries
// illustration after its language, the word Ptah's documentation uses for a
// block a page shows and does not run. A block that is neither is refused, so
// an example cannot drop out of the run unnoticed.
package guide

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Kind is what a step asks of the reader.
type Kind int

// The kinds of step.
const (
	// File is a file the reader saves.
	File Kind = iota + 1
	// Run is a block of commands the reader runs.
	Run
	// Install is the command that installs the provider. It is a step of its
	// own because a test runs it against a release it chooses.
	Install
	// Mongosh is a script the reader runs in mongosh against the database.
	Mongosh
	// Stdout is output the step above prints on standard output.
	Stdout
	// Stderr is output the step above prints on standard error.
	Stderr
)

// String names the kind as a marker writes it.
func (k Kind) String() string {
	switch k {
	case File:
		return "file"
	case Run:
		return "run"
	case Install:
		return "install"
	case Mongosh:
		return "mongosh"
	case Stdout:
		return "stdout"
	case Stderr:
		return "stderr"
	default:
		return "unknown"
	}
}

// InstallCommand is the one command an install step holds.
const InstallCommand = "ptah providers install mongodb"

// Step is one marked block of a page.
type Step struct {
	Kind Kind
	// Line is the line of the block's opening fence, counted from 1.
	Line int
	// Path is the file a File step names, relative to the reader's working
	// directory, with forward slashes.
	Path string
	// Body is the block's content without its fences, each line ending in a
	// newline.
	Body string
	// Exit is the status a Run step ends with: 0 unless the block declares
	// exits=N.
	Exit int
}

// ErrPage marks a page whose markers this package cannot read. Every error
// Parse returns wraps it.
var ErrPage = errors.New("the guide page cannot be read")

var (
	marker    = regexp.MustCompile(`^\s*<!--\s*guide:\s*([a-z]+)(?:\s+(\S+))?\s*-->\s*$`)
	anyMarker = regexp.MustCompile(`^\s*<!--\s*guide:`)
	fence     = regexp.MustCompile("^(\\s*)(`{3,}|~{3,})(.*)$")
	exits     = regexp.MustCompile(`^exits=(\d{1,3})$`)
	filePath  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(?:/[A-Za-z0-9_][A-Za-z0-9_.-]*)*$`)
)

// kinds maps a marker's word to its kind.
var kinds = map[string]Kind{
	"file": File, "run": Run, "install": Install, "mongosh": Mongosh, "stdout": Stdout, "stderr": Stderr,
}

// languages are the fence languages each kind takes. A File step takes any.
var languages = map[Kind]string{
	Run: "console", Install: "console", Mongosh: "javascript", Stdout: "text", Stderr: "text",
}

// block is one fenced block of a page.
type block struct {
	line  int
	words []string
	body  string
	// mark is the marker directly above the block, or nil.
	mark []string
	// markLine is the marker's line.
	markLine int
}

// Parse returns the steps a page marks, in page order. A page that marks no
// block is no guide, and Parse returns no step and no error.
func Parse(page []byte) ([]Step, error) {
	blocks, err := scan(string(page))
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(blocks, func(b block) bool { return b.mark != nil }) {
		return nil, nil
	}
	var steps []Step
	var problems []error
	ran := false
	for _, b := range blocks {
		if b.mark == nil {
			if !slices.Contains(b.words, "illustration") {
				problems = append(problems, fmt.Errorf("line %d: a block of a guide is a marked step or carries illustration after its language", b.line))
			}
			continue
		}
		step, err := readStep(b)
		if err != nil {
			problems = append(problems, fmt.Errorf("line %d: %w", b.markLine, err))
			continue
		}
		switch step.Kind {
		case Run, Install, Mongosh:
			ran = true
		case Stdout, Stderr:
			if !ran {
				problems = append(problems, fmt.Errorf("line %d: %s output follows no step that runs", b.markLine, step.Kind))
				continue
			}
		case File:
		}
		steps = append(steps, step)
	}
	if err := errors.Join(problems...); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPage, err)
	}
	return steps, nil
}

// readStep reads the step one marked block is.
func readStep(b block) (Step, error) {
	kind, known := kinds[b.mark[0]]
	if !known {
		return Step{}, fmt.Errorf("guide marker %q is not one of file, run, install, mongosh, stdout or stderr", b.mark[0])
	}
	step := Step{Kind: kind, Line: b.line, Body: b.body}
	argument := b.mark[1]
	switch {
	case kind == File && !filePath.MatchString(argument):
		return Step{}, fmt.Errorf("a file marker names a relative path of plain names, not %q", argument)
	case kind != File && argument != "":
		return Step{}, fmt.Errorf("a %s marker takes no argument", kind)
	}
	step.Path = path.Clean(argument)
	if kind != File {
		step.Path = ""
	}
	language := ""
	if len(b.words) > 0 {
		language = b.words[0]
	}
	if want, fixed := languages[kind]; fixed && language != want {
		return Step{}, fmt.Errorf("a %s block is a %s block, not %q", kind, want, language)
	}
	for _, word := range b.words[min(1, len(b.words)):] {
		status := exits.FindStringSubmatch(word)
		switch {
		case word == "illustration":
			return Step{}, errors.New("a marked block is run, so it carries no illustration")
		case status != nil && kind == Run:
			step.Exit, _ = strconv.Atoi(status[1])
		case status != nil:
			return Step{}, fmt.Errorf("only a run block declares an exit status")
		}
	}
	if kind == Install && strings.TrimSpace(b.body) != InstallCommand {
		return Step{}, fmt.Errorf("an install block holds %q alone", InstallCommand)
	}
	if strings.TrimSpace(b.body) == "" {
		return Step{}, fmt.Errorf("a %s block is empty", kind)
	}
	return step, nil
}

// scan returns the fenced blocks of a page with the marker above each. A
// marker that is not directly above an opening fence, and a fence that is not
// closed, are errors.
func scan(page string) ([]block, error) {
	lines := strings.Split(strings.ReplaceAll(page, "\r\n", "\n"), "\n")
	var blocks []block
	var problems []error
	var pending []string
	pendingLine := 0
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if found := marker.FindStringSubmatch(line); found != nil {
			if pending != nil {
				problems = append(problems, fmt.Errorf("line %d: a guide marker is not directly above a fenced block", pendingLine))
			}
			pending, pendingLine = found[1:], i+1
			continue
		}
		if anyMarker.MatchString(line) {
			problems = append(problems, fmt.Errorf("line %d: a guide marker is <!-- guide: <kind> [path] --> on a line of its own", i+1))
			continue
		}
		open := fence.FindStringSubmatch(line)
		if open == nil {
			if pending != nil {
				problems = append(problems, fmt.Errorf("line %d: a guide marker is not directly above a fenced block", pendingLine))
				pending = nil
			}
			continue
		}
		indent, delimiter, info := open[1], open[2], strings.TrimSpace(open[3])
		b := block{line: i + 1, words: strings.Fields(info), mark: pending, markLine: pendingLine}
		pending = nil
		var body strings.Builder
		closed := false
		for i++; i < len(lines); i++ {
			trimmed := strings.TrimLeft(lines[i], " \t")
			if strings.HasPrefix(trimmed, delimiter) && strings.Trim(trimmed, delimiter[:1]) == "" {
				closed = true
				break
			}
			body.WriteString(strings.TrimPrefix(lines[i], indent))
			body.WriteByte('\n')
		}
		if !closed {
			problems = append(problems, fmt.Errorf("line %d: the fenced block is not closed", b.line))
			break
		}
		b.body = body.String()
		blocks = append(blocks, b)
	}
	if pending != nil {
		problems = append(problems, fmt.Errorf("line %d: a guide marker is not directly above a fenced block", pendingLine))
	}
	if err := errors.Join(problems...); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPage, err)
	}
	return blocks, nil
}

// placeholder is a part of an expected line that stands for text that differs
// from run to run, such as <version> or <timestamp>.
var placeholder = regexp.MustCompile(`<[a-z][a-z0-9 ._-]*>`)

// ErrMissing marks output that lacks a line a page expects.
var ErrMissing = errors.New("the output lacks a line the guide shows")

// Expect checks that output holds the lines of want in order. Each line of
// want that is not blank has to appear inside one line of output, after the
// text the line before it matched, with each placeholder such as <version>
// standing for one or more characters of that line. So a page may wrap one
// long line of output into several lines at its spaces. It returns an error
// wrapping ErrMissing that names the first line it did not find.
func Expect(want, output string) error {
	output = strings.ReplaceAll(output, "\r\n", "\n")
	at := 0
	for line := range strings.SplitSeq(want, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		found := regexp.MustCompile(expectedPattern(line)).FindStringIndex(output[at:])
		if found == nil {
			return fmt.Errorf("%w: %q", ErrMissing, line)
		}
		at += found[1]
	}
	return nil
}

// expectedPattern quotes an expected line and turns each placeholder into a
// match of one or more characters.
func expectedPattern(line string) string {
	var pattern strings.Builder
	last := 0
	for _, span := range placeholder.FindAllStringIndex(line, -1) {
		pattern.WriteString(regexp.QuoteMeta(line[last:span[0]]))
		pattern.WriteString(`[^\n]+?`)
		last = span[1]
	}
	pattern.WriteString(regexp.QuoteMeta(line[last:]))
	return pattern.String()
}
