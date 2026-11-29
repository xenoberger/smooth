package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const migrations = `---
task: add the first migrations
project: api
about: [api, web]
date: 2023-11-14
---

## Running the second migration only renames a column, so nothing is squashed

**Trap:** it looked finished.

**Evidence:** api@abc123, recheck with a grep.

` + "```md\n## not a fact, it sits in a code fence\n```" + `

**Apply:** migrate once.

## Calling ` + "`setState`" + ` inside an effect loops when the dependency is the state itself

**Trap:** none

**Evidence:** api@abc123

**Apply:** read ACME_ADMIN_TOKEN first.
`

const rules = `## Every migration is reviewed before merge

**Apply:** ask.

## Tests run on SQLite

**Apply:** do not assume Postgres.
`

const correcting = `## Correction to ` + "`api/1700000050-standing-notes/rules.md`" + `: tests run on Postgres now

**Evidence:** web@def456
`

const domain = `## The custom domain check runs before login

**Trap:** none

**Evidence:** it showed up during a migration.
`

func TestMain(m *testing.M) {
	time.Local = time.UTC // days print in local time; pin it
	os.Exit(m.Run())
}

// fixture is a home with three projects and a store holding the memories of proj1 and proj2,
// a memory whose directory is gone, and a global one. The start directory is proj2/src.
func fixture(t *testing.T) env {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := env{home: filepath.Join(root, "home"), store: filepath.Join(root, "store")}
	e.now = func() time.Time { return time.Unix(1800000000, 0).UTC() }
	e.cwd = filepath.Join(e.home, "Projects", "proj2", "src")
	put := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		// each entry is written when its session starts
		if m := session.FindStringSubmatch(filepath.Base(filepath.Dir(path))); m != nil {
			secs, _ := strconv.ParseInt(m[1], 10, 64)
			if err := os.Chtimes(path, time.Unix(secs, 0), time.Unix(secs, 0)); err != nil {
				t.Fatal(err)
			}
		}
	}
	mem := func(owner string, parts ...string) string {
		return filepath.Join(append([]string{e.store, "dirs", "home", owner, leaf}, parts...)...)
	}
	for _, d := range []string{"Projects/proj1", "Projects/proj2/src", "Projects/proj3/.git", "Projects/proj3/sub"} {
		if err := os.MkdirAll(filepath.Join(e.home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(mem("Projects/proj1", "1700000000-alpha", "one.md"), "## proj1 keeps its own secret handshake\n\n**Apply:** none\n")
	put(mem("Projects/gone", "1700000000-old", "old.md"), "## An old fact\n")
	put(mem("Projects/proj2", "api", "1700000100-migrations", "adding.md"), migrations)
	put(mem("Projects/proj2", "api", "1700000100-migrations", "assets", "dump.md"), "## a raw dump, not a fact\n")
	put(mem("Projects/proj2", "api", "1700000050-standing-notes", "rules.md"), rules)
	put(mem("Projects/proj2", "web", "1700000200-fix", "correcting.md"), correcting)
	put(mem("Projects/proj2", "web", "1700000300-domain", "domain.md"), domain)
	put(mem("Projects/proj2", "README.md"), "## the protocol, not a fact\n")
	put(mem("Projects/proj2", "web", "notes.md"), "## a loose document, not a fact\n")
	put(filepath.Join(e.store, "global", "1700000400-tools", "zsh.md"), "## zsh treats an unmatched glob as an error\n\n**Apply:** quote it.\n")
	return e
}

// smooth runs the command line and returns stdout, stderr and the exit code.
func smooth(e env, stdin string, args ...string) (string, string, int) {
	var out, errw bytes.Buffer
	code := run(e, args, strings.NewReader(stdin), &out, &errw)
	return out.String(), errw.String(), code
}

func TestWordsAndTerms(t *testing.T) {
	cases := []struct {
		text, query string
		want        bool
	}{
		{"we migrate nightly", "migration", true},
		{"three migrations ran", "migrate", true},
		{"calls setState in a loop", "state", true},
		{"the domain is live", "in", false},
		{"it fails often", "fail", true},
		{"it failed once", "fails", true},
		{"read IBLAI_ADMIN_TOKEN first", "IBLAI_ADMIN_TOKEN", true},
		{"read IBLAI_ADMIN_TOKEN first", "admin", true},
		{"a plain sentence", "plane", false},
		{"the e2e suite", "e2e", true},
	}
	for _, c := range cases {
		got := true
		for _, term := range terms([]string{c.query}) {
			got = got && strings.Contains(words(c.text), " "+term)
		}
		if got != c.want {
			t.Errorf("%q in %q: got %v, want %v (terms %v, words %q)", c.query, c.text, got, c.want, terms([]string{c.query}), words(c.text))
		}
	}
}

func TestScope(t *testing.T) {
	e := fixture(t)
	out, _, code := smooth(e, "", "find", "glob")
	if code != 0 || !strings.Contains(out, "zsh treats") || !strings.Contains(out, "searched proj2 6 + global 1 facts") {
		t.Fatalf("proj2/src should read proj2 and global: code %d\n%s", code, out)
	}
	if out, errs, code := smooth(e, "", "find", "handshake"); code != 1 || out != "" || !strings.Contains(errs, "no fact matches") {
		t.Fatalf("a sibling's memory must stay out of reach: code %d\n%s%s", code, out, errs)
	}
	if out, _, code := smooth(e, "", "find", "-C", filepath.Join(e.home, "Projects", "proj1"), "handshake"); code != 0 || !strings.Contains(out, "secret handshake") {
		t.Fatalf("-C should read another directory's memory: code %d\n%s", code, out)
	}
	if out, _, code := smooth(e, "", "find", "handshake", "-C", "~/Projects/proj1"); code != 0 || !strings.Contains(out, "secret handshake") {
		t.Fatalf("flags after the terms, and ~, should work: code %d\n%s", code, out)
	}
	e.cwd = filepath.Join(e.home, "Projects", "nowhere")
	if out, _, code := smooth(e, "", "find", "glob"); code != 0 || !strings.Contains(out, "searched global 1 facts · 1 memories belong to directories that are gone") {
		t.Fatalf("with no memory above, global is read and the orphan is named: code %d\n%s", code, out)
	}
	e.store = filepath.Join(e.home, "no-store")
	if _, errs, code := smooth(e, "", "find", "glob"); code != 2 || !strings.Contains(errs, "no memory for") {
		t.Fatalf("no memory at all is an error, not an empty answer: code %d\n%s", code, errs)
	}
}

func TestFind(t *testing.T) {
	e := fixture(t)
	out, _, _ := smooth(e, "", "find", "migration")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "3 of 3 · ") {
		t.Fatalf("want a header and three facts:\n%s", out)
	}
	if !strings.Contains(lines[1], "*! Every migration is reviewed") {
		t.Errorf("the standing note should lead, marked as a note with a later correction:\n%s", out)
	}
	if !strings.Contains(lines[3], "custom domain check") {
		t.Errorf("a body-only match should rank after heading matches:\n%s", out)
	}
	if strings.Contains(out, "not a fact") {
		t.Errorf("fenced headings, assets, README and loose documents are not facts:\n%s", out)
	}
	if out, _, _ := smooth(e, "", "find", "-p", "web", "migration"); !strings.Contains(out, "2 of 2") || !strings.Contains(out, "second migration") {
		t.Errorf("-p should keep the project's facts and those whose about: names it:\n%s", out)
	}
	if out, _, code := smooth(e, "", "find", "migration", "unobtainium"); code != 0 || !strings.HasPrefix(out, "no fact has all of: migration unobtainium · 3 of 3 with some") {
		t.Errorf("a query no fact fully matches should say so and show partial matches: code %d\n%s", code, out)
	}
	out, _, _ = smooth(e, "", "find", "migration", "reviewed")
	lines = strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "1 with every term, then 2 of 2 with some (~) · ") ||
		!strings.Contains(lines[1], "  *! Every migration") || !strings.Contains(lines[2], "  ~ ") || !strings.Contains(lines[3], "  ~ ") {
		t.Errorf("facts lacking a term follow the full matches, marked ~:\n%s", out)
	}
	if out, _, _ := smooth(e, "", "find", "ACME_ADMIN_TOKEN"); !strings.Contains(out, "1 of 1") {
		t.Errorf("an identifier should match as its words:\n%s", out)
	}
	if _, errs, code := smooth(e, "", "find", "-g", "migration"); code != 2 || !strings.Contains(errs, "'g' in -g") {
		t.Errorf("a flag the command does not take must fail loudly: code %d %s", code, errs)
	}
}

func TestClip(t *testing.T) {
	long := strings.Repeat("word ", 40) + "the needle sits here " + strings.Repeat("tail ", 20)
	got := clip(long, 140, "needl")
	if !strings.Contains(got, "needle") || len([]rune(got)) > 200 {
		t.Errorf("a match past the cut should be shown in a short window: %q", got)
	}
	if got := clip("short", 140, "x"); got != "short" {
		t.Errorf("a short heading is left alone: %q", got)
	}
}

func TestShowAndNotes(t *testing.T) {
	e := fixture(t)
	out, _, _ := smooth(e, "", "notes")
	if out != "api  2 rules in 1 files\n" {
		t.Fatalf("notes should list projects: %q", out)
	}
	if out, _, _ := smooth(e, "", "notes", "api"); out != "rules  2\n" {
		t.Fatalf("notes api should list files: %q", out)
	}
	out, _, _ = smooth(e, "", "notes", "api", "rules")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasSuffix(lines[1], "  Tests run on SQLite") || !strings.HasPrefix(lines[2], "later: ") || !strings.Contains(lines[2], "Correction to") {
		t.Fatalf("notes api rules should print both rules in full, then the correction once: %q", out)
	}
	if _, errs, code := smooth(e, "", "notes", "web"); code != 1 || !strings.Contains(errs, "projects with notes: api") {
		t.Errorf("a project without notes should name the ones that have them: %d %s", code, errs)
	}
	id := strings.Fields(lines[1])[0]
	out, _, code := smooth(e, "", "show", id[:6])
	if code != 0 || !strings.HasPrefix(out, "api/1700000050-standing-notes/rules.md · 2023-11-14\n## Tests run on SQLite\n\n**Apply:** do not assume Postgres.\n") {
		t.Fatalf("show should print the path, the day and the whole fact: %d\n%s", code, out)
	}
	if !strings.Contains(out, "later: ") || !strings.Contains(out, "correction · Correction to") {
		t.Errorf("show should name the later fact that corrects this file:\n%s", out)
	}
	if _, errs, code := smooth(e, "", "show", "ffffffff"); code != 1 || !strings.Contains(errs, "run find again") {
		t.Errorf("an unknown id should say how to recover: %d %s", code, errs)
	}
}

// A correction written late in a session that started before the corrected file's session is
// dated by its file, so it is still listed under the facts it corrects.
func TestDatedByFile(t *testing.T) {
	e := fixture(t)
	late := filepath.Join(e.store, "dirs", "home", "Projects", "proj2", leaf, "web", "1700000010-early", "late.md")
	if err := os.MkdirAll(filepath.Dir(late), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(late, []byte("## Correction to `api/1700000050-standing-notes/rules.md`: SQLite is gone\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	written := time.Unix(1700100000, 0) // 2023-11-16, after rules.md (1700000050)
	if err := os.Chtimes(late, written, written); err != nil {
		t.Fatal(err)
	}
	out, _, _ := smooth(e, "", "notes", "api", "rules")
	id := strings.Fields(strings.Split(out, "\n")[1])[0]
	if out, _, _ := smooth(e, "", "show", id); !strings.Contains(out, "2023-11-16 correction · Correction to `api/1700000050-standing-notes/rules.md`: SQLite is gone") {
		t.Errorf("the late correction should be listed, dated by its file:\n%s", out)
	}
	// the corrected file grows after the correction was written: the correction stays listed
	rules := filepath.Join(e.store, "dirs", "home", "Projects", "proj2", leaf, "api", "1700000050-standing-notes", "rules.md")
	if err := os.Chtimes(rules, time.Unix(1700200000, 0), time.Unix(1700200000, 0)); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := smooth(e, "", "show", id); !strings.Contains(out, "SQLite is gone") {
		t.Errorf("a cited file that grows later should keep its later facts:\n%s", out)
	}
}

func TestNew(t *testing.T) {
	e := fixture(t)
	sub := filepath.Join(e.home, "Projects", "proj3", "sub")
	want := filepath.Join(e.store, "dirs", "home", "Projects", "proj3", leaf, "1800000000-first", "task.md")
	out, _, code := smooth(e, "", "new", "-C", sub, "first", "task")
	if code != 0 || out != "created the memory of ~/Projects/proj3\n1 memories belong to directories that are gone: smooth dirs\n"+want+"\n" {
		t.Fatalf("new should create the memory at the git root and say so: %d\n%s", code, out)
	}
	if text, _ := os.ReadFile(want); !strings.Contains(string(text), "date: 2027-01-15") || !strings.Contains(string(text), "**Evidence:**") {
		t.Errorf("without a body the entry is the template with today's date:\n%s", text)
	}
	if _, errs, code := smooth(e, "", "new", "-C", sub, "first", "task"); code != 2 || !strings.Contains(errs, "never overwrites") {
		t.Errorf("new must refuse to overwrite: %d %s", code, errs)
	}
	body := "---\ntask: t\n---\n\n## A fact worth keeping\n\n**Apply:** keep it.\n"
	out, _, code = smooth(e, body, "new", "-C", sub, "-p", "api", "1800000000-first", "second", "-")
	if code == 0 {
		t.Fatalf("a session directory that does not exist under the project must be refused:\n%s", out)
	}
	out, _, code = smooth(e, body, "new", "-C", sub, "1800000000-first", "second", "-")
	added := filepath.Join(filepath.Dir(want), "second.md")
	if code != 0 || out != added+"\n" {
		t.Fatalf("a second task should join the session directory: %d\n%s", code, out)
	}
	if text, _ := os.ReadFile(added); string(text) != body {
		t.Errorf("the body from stdin should be written as given:\n%s", text)
	}
	if _, errs, code := smooth(e, "no facts here\n", "new", "-C", sub, "x", "y", "-"); code != 2 || !strings.Contains(errs, "at least one") {
		t.Errorf("an entry without a fact must be refused: %d %s", code, errs)
	}
	if out, _, code := smooth(e, "", "find", "-C", sub, "keeping"); code != 0 || !strings.Contains(out, "A fact worth keeping") {
		t.Errorf("the new fact should be found from below the git root: %d\n%s", code, out)
	}
	out, _, code = smooth(e, body, "new", "-g", "-p", "tools", "shell", "quoting", "-")
	if code != 0 || out != filepath.Join(e.store, "global", "tools", "1800000000-shell", "quoting.md")+"\n" {
		t.Errorf("-g should write to the global memory: %d\n%s", code, out)
	}
	if _, errs, code := smooth(e, "", "new", "bad name", "task"); code != 2 || !strings.Contains(errs, "not a name") {
		t.Errorf("names with spaces must be refused: %d %s", code, errs)
	}
}

func TestAssets(t *testing.T) {
	e := fixture(t)
	sub := filepath.Join(e.home, "Projects", "proj3", "sub")
	put := func(path, text string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(e.home, "dump.sh"), "echo raw\n", 0o755)
	put(filepath.Join(e.home, "run", "logs", "a.log"), "a\n", 0o644)
	body := "## A fact with a dump beside it\n\n**Apply:** read the dump.\n"
	session := filepath.Join(e.store, "dirs", "home", "Projects", "proj3", leaf, "1800000000-probe")
	at := filepath.Join(e.store, "assets", "dirs", "home", "Projects", "proj3", "1800000000-probe")
	out, errs, code := smooth(e, body, "new", "-C", sub, "probe", "x", "-", "-a", "~/dump.sh", "--asset", filepath.Join(e.home, "run"))
	if code != 0 || !strings.HasSuffix(out, filepath.Join(session, "x.md")+"\n"+filepath.Join(at, "dump.sh")+"\n"+filepath.Join(at, "run")+"\n") {
		t.Fatalf("new -a should copy each asset beside the entry and print its path: %d %s\n%s", code, errs, out)
	}
	if info, err := os.Stat(filepath.Join(at, "dump.sh")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("a file asset keeps its mode: %v %v", info, err)
	}
	if data, _ := os.ReadFile(filepath.Join(at, "run", "logs", "a.log")); string(data) != "a\n" {
		t.Errorf("a folder asset is copied whole: %q", data)
	}
	for _, c := range []struct{ task, asset, says string }{
		{"y", "~/dump.sh", "never overwrites"},
		{"z", "~/nowhere", "no asset"},
	} {
		_, errs, code := smooth(e, body, "new", "-C", sub, "1800000000-probe", c.task, "-", "-a", c.asset)
		if code != 2 || !strings.Contains(errs, c.says) || exists(filepath.Join(session, c.task+".md")) {
			t.Errorf("a refused asset (%s) must fail loudly and write no entry: %d %s", c.asset, code, errs)
		}
	}
	out, _, _ = smooth(e, "", "find", "-C", sub, "dump")
	id := strings.Fields(strings.Split(out, "\n")[1])[0]
	if out, _, _ := smooth(e, "", "show", "-C", sub, id); !strings.Contains(out, "assets: "+at+"/  dump.sh run/\n") {
		t.Errorf("show should list the session's assets:\n%s", out)
	}
	if out, _, code := smooth(e, body, "new", "-g", "-p", "tools", "probe", "q", "-", "-a", "~/dump.sh"); code != 0 ||
		!strings.Contains(out, filepath.Join(e.store, "assets", "global", "tools", "1800000000-probe", "dump.sh")) {
		t.Errorf("-g keeps its assets under assets/global: %d\n%s", code, out)
	}
	gone := filepath.Join(e.store, "assets", "dirs", "home", "Projects", "gone")
	put(filepath.Join(gone, "1700000000-old", "x.txt"), "x", 0o644)
	if out, _, _ := smooth(e, "", "dirs"); !strings.Contains(out, ", and mv "+gone+" ") {
		t.Errorf("dirs should say how to re-key a gone directory's assets too:\n%s", out)
	}
}

func TestDirs(t *testing.T) {
	e := fixture(t)
	out, _, code := smooth(e, "", "dirs")
	for _, want := range []string{"~/Projects/proj1  1 facts\n", "~/Projects/proj2  6 facts\n", "~/Projects/gone  1 facts  directory gone; to re-key: mv ", "global  1 facts\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("dirs should print %q: %d\n%s", want, code, out)
		}
	}
}

// tree hashes every file under root, so a read that changes anything shows.
func tree(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		fmt.Fprintf(h, "%s %d %x\n", path, len(data), sha256.Sum256(data))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestReadsChangeNothing(t *testing.T) {
	e := fixture(t)
	root := filepath.Dir(e.store)
	before := tree(t, root)
	for _, args := range [][]string{{"find", "migration"}, {"find", "nothing-like-it"}, {"notes"}, {"notes", "api", "rules"}, {"show", "ffffffff"}, {"dirs"}} {
		smooth(e, "", args...)
	}
	if tree(t, root) != before {
		t.Fatal("a read command changed the store")
	}
}

type reply struct {
	ID     any
	Result map[string]json.RawMessage
	Error  *struct {
		Code    int
		Message string
	}
}

// talk runs smooth mcp and sends one line at a time, waiting for each request's reply before the
// next, then closes stdin: the SDK drops what is still pending when stdin closes.
func talk(t *testing.T, e env, lines ...string) map[string]reply {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var errs bytes.Buffer
	code := make(chan int, 1)
	go func() {
		code <- run(e, []string{"mcp"}, inR, outW, &errs)
		outW.Close()
	}()
	sc := bufio.NewScanner(outR)
	sc.Buffer(nil, 1<<20)
	got := map[string]reply{}
	for _, l := range lines {
		if _, err := io.WriteString(inW, l+"\n"); err != nil {
			t.Fatalf("writing %s: %v", l, err)
		}
		if !strings.Contains(l, `"id"`) {
			continue // a notification gets no reply
		}
		if !sc.Scan() {
			t.Fatalf("no reply to %s: %v, code %d, stderr %q", l, sc.Err(), <-code, errs.String())
		}
		var r reply
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("stdout must carry only JSON lines: %v in %q", err, sc.Text())
		}
		got[fmt.Sprint(r.ID)] = r
	}
	inW.Close()
	if sc.Scan() {
		t.Errorf("a line nobody asked for: %s", sc.Text())
	} else if err := sc.Err(); err != nil {
		t.Errorf("reading the replies: %v", err)
	}
	if c := <-code; c != 0 || errs.Len() > 0 {
		t.Fatalf("mcp: code %d, stderr %q", c, errs.String())
	}
	return got
}

func TestMCP(t *testing.T) {
	e := fixture(t)
	cli, _, _ := smooth(e, "", "find", "migration")
	str := func(raw json.RawMessage) string { s := ""; json.Unmarshal(raw, &s); return s }
	text := func(r reply) string {
		var content []struct{ Text string }
		if json.Unmarshal(r.Result["content"], &content) != nil || len(content) != 1 {
			return ""
		}
		return content[0].Text
	}
	failed := func(r reply) bool { return string(r.Result["isError"]) == "true" }

	got := talk(t, e,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"find","arguments":{"terms":["migration"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"show","arguments":{"ids":["ffffffff"]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"show","arguments":{"ids":"not-a-list"}}}`,
	)
	if str(got["1"].Result["protocolVersion"]) != "2025-06-18" || got["1"].Result["serverInfo"] == nil || str(got["1"].Result["instructions"]) != instructions {
		t.Errorf("initialize should answer in the legacy shape, with the instructions: %+v", got["1"])
	}
	var list []struct{ Name string }
	json.Unmarshal(got["2"].Result["tools"], &list)
	if n := len(got["2"].Result["tools"]); n == 0 || n > 2000 || fmt.Sprint(list) != "[{dirs} {find} {new} {notes} {show}]" {
		t.Errorf("want the five tools, which the SDK lists by name, under 2000 bytes: %d bytes, %+v", n, list)
	}
	if text(got["3"]) != cli || failed(got["3"]) {
		t.Errorf("a tool must return exactly what the command line prints:\n%q\n%q", text(got["3"]), cli)
	}
	if !strings.Contains(text(got["4"]), "run find again") || failed(got["4"]) {
		t.Errorf("a miss is an answer, not a tool error: %+v", got["4"])
	}
	if !failed(got["5"]) {
		t.Errorf("bad arguments are a tool error the model can correct: %+v", got["5"])
	}

	asset := filepath.Join(e.home, "mcp.txt")
	if err := os.WriteFile(asset, []byte("m"), 0o644); err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal(asset)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	got = talk(t, e,
		`{"jsonrpc":"2.0","id":"d","method":"server/discover","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/list","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{`+meta+`,"name":"find","arguments":{"terms":["migration"]}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{`+meta+`,"name":"new","arguments":{"topic":"m","task":"x","project":"api","body":"## An MCP fact\n","assets":[`+string(quoted)+`]}}}`,
	)
	var versions []string
	json.Unmarshal(got["d"].Result["supportedVersions"], &versions)
	if !slices.Contains(versions, "2026-07-28") {
		t.Errorf("server/discover should offer 2026-07-28: %+v", got["d"])
	}
	if string(got["7"].Result["ttlMs"]) != "3600000" {
		t.Errorf("a 2026-07-28 tool list carries the hour-long cache hint: %+v", got["7"])
	}
	if text(got["8"]) != cli || failed(got["8"]) {
		t.Errorf("a 2026-07-28 tool call must return what the command line prints: %+v", got["8"])
	}
	if want := filepath.Join(e.store, "assets", "dirs", "home", "Projects", "proj2", "api", "1800000000-m", "mcp.txt"); !strings.Contains(text(got["9"]), want) || failed(got["9"]) {
		t.Errorf("new over MCP copies its assets: %+v", got["9"])
	}
}

// TestProbe replays recorded queries against a real base: SMOOTH_PROBE_BASE is its directory,
// SMOOTH_PROBE a file of "query<TAB>path<TAB>start of the heading" lines.
func TestProbe(t *testing.T) {
	base, file := os.Getenv("SMOOTH_PROBE_BASE"), os.Getenv("SMOOTH_PROBE")
	if base == "" || file == "" {
		t.Skip("set SMOOTH_PROBE_BASE and SMOOTH_PROBE to run")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	facts, _, err := load([]memory{{label: "base", dir: base}})
	if err != nil {
		t.Fatal(err)
	}
	top := 0
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, line := range lines {
		col := strings.Split(line, "\t")
		if len(col) < 3 {
			t.Fatalf("bad probe line %q", line)
		}
		hits, _ := rank(facts, strings.Fields(col[0]))
		at := 0
		for i, h := range hits {
			if h.f.rel == col[1] && strings.HasPrefix(h.f.heading, col[2]) {
				at = i + 1
				break
			}
		}
		if at >= 1 && at <= 8 {
			top++
		}
		t.Logf("rank %3d of %4d  %s", at, len(hits), col[0])
	}
	t.Logf("%d of %d in the top 8, over %d facts", top, len(lines), len(facts))
	if top*5 < len(lines)*4 {
		t.Errorf("want at least four in five in the top 8, got %d of %d", top, len(lines))
	}
}
