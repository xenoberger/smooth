// Command smooth is memory by directory for coding agents: plain markdown facts, scanned on
// every call. It only ever creates files; nothing is rewritten, renamed or deleted.
package main

import (
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
)

const version = "0.1.0"

// leaf is the folder under a directory's key that holds its entries.
const leaf = "_memory"

// env is where smooth runs: the store, the home that keys are relative to, the start directory.
type env struct {
	home, store, cwd string
	now              func() time.Time
}

// miss is "nothing found": exit 1 on the command line, a plain answer over MCP.
type miss string

func (m miss) Error() string { return string(m) }

func main() {
	e, err := realEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "smooth:", err)
		os.Exit(2)
	}
	os.Exit(run(e, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func realEnv() (env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return env{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return env{}, err
	}
	store := os.Getenv("SMOOTH_HOME")
	if store == "" {
		data := os.Getenv("XDG_DATA_HOME")
		if data == "" {
			data = filepath.Join(home, ".local", "share")
		}
		store = filepath.Join(data, "smooth")
	}
	return env{home: home, store: store, cwd: cwd, now: time.Now}, nil
}

func run(e env, args []string, in io.Reader, out, errw io.Writer) int {
	var dir, project string
	var n int
	var global bool
	var assets []string
	// cmd makes a command that prints what its operation returns.
	cmd := func(use, short string, op func([]string) (string, error)) *cobra.Command {
		return &cobra.Command{Use: use, Short: short, RunE: func(_ *cobra.Command, a []string) error {
			text, err := op(a)
			fmt.Fprint(out, text)
			return err
		}}
	}
	find := cmd("find term...", "ranked facts, one line each", func(a []string) (string, error) { return e.find(dir, project, n, a) })
	show := cmd("show id...", "one whole fact", func(a []string) (string, error) { return e.show(dir, a) })
	notes := cmd("notes [project [file]]", "standing notes", func(a []string) (string, error) { return e.notes(dir, a) })
	create := cmd("new topic task [-]", `start an entry; "-" reads it from stdin`, func(a []string) (string, error) {
		return e.newEntry(dir, global, project, a, in, assets)
	})
	for _, c := range []*cobra.Command{find, show, notes, create} {
		c.Flags().StringVarP(&dir, "dir", "C", "", "read from this directory's point of view")
	}
	for _, c := range []*cobra.Command{find, create} {
		c.Flags().StringVarP(&project, "project", "p", "", "project, or several separated by commas")
	}
	find.Flags().IntVarP(&n, "limit", "n", 8, "how many facts to print")
	create.Flags().BoolVarP(&global, "global", "g", false, "the global memory")
	create.Flags().StringArrayVarP(&assets, "asset", "a", nil, "a file or folder to copy beside the entry; repeatable")
	root := &cobra.Command{
		Use:           "smooth",
		Short:         "memory by directory. A directory reads its own, its ancestors' and the global one.",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.AddCommand(find, show, notes, create,
		cmd("dirs", "every directory that has a memory", func([]string) (string, error) { return e.dirs() }),
		cmd("mcp", "the same five as MCP tools on stdio", func([]string) (string, error) { return "", serve(e, in, out) }),
		cmd("print-system-prompt", "what to add to ~/.claude/CLAUDE.md to use smooth everywhere", func([]string) (string, error) { return systemPrompt, nil }))
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(errw)
	var m miss
	switch err := root.Execute(); {
	case errors.As(err, &m):
		fmt.Fprintln(errw, m)
		return 1
	case err != nil:
		fmt.Fprintln(errw, "smooth:", err)
		return 2
	}
	return 0
}

// ---- where memories live

// abs resolves a -C or dir argument; empty means the start directory.
func (e env) abs(dir string) string {
	switch {
	case dir == "":
		return e.cwd
	case dir == "~":
		return e.home
	case strings.HasPrefix(dir, "~/"):
		return filepath.Join(e.home, dir[2:])
	case !filepath.IsAbs(dir):
		return filepath.Join(e.cwd, dir)
	}
	return filepath.Clean(dir)
}

func (e env) tilde(path string) string {
	if rest, ok := strings.CutPrefix(path, e.home); ok && (rest == "" || rest[0] == filepath.Separator) {
		return "~" + rest
	}
	return path
}

// key is a directory's folder under dirs/, relative to home so one store serves several machines.
// ponytail: keyed by the path as typed; a directory reached through a symlink gets a second key.
func (e env) key(dir string) string {
	up := ".." + string(filepath.Separator)
	if rel, err := filepath.Rel(e.home, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, up) {
		return filepath.Join("home", rel)
	}
	return filepath.Join("root", dir)
}

func (e env) unkey(k string) string {
	if rest, ok := strings.CutPrefix(k, "home"); ok {
		return filepath.Join(e.home, rest)
	}
	return filepath.Join(string(filepath.Separator), strings.TrimPrefix(k, "root"))
}

type memory struct {
	label  string // "global", or the owning directory's base name
	owner  string // the directory it belongs to; empty for global
	dir    string // where its files are, symlinks resolved
	assets string // where its assets are, outside the memory
}

// assetRoot is where a directory memory keeps its assets, or the global one's for "".
func (e env) assetRoot(owner string) string {
	if owner == "" {
		return filepath.Join(e.store, "assets", "global")
	}
	return filepath.Join(e.store, "assets", "dirs", e.key(owner))
}

// scopes lists what a directory reads: its own memory, each ancestor's, then the global one.
func (e env) scopes(start string) ([]memory, error) {
	var out []memory
	for d := start; ; d = filepath.Dir(d) {
		p := filepath.Join(e.store, "dirs", e.key(d), leaf)
		if _, err := os.Lstat(p); err == nil {
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				return nil, fmt.Errorf("the memory of %s points nowhere: %v", e.tilde(d), err)
			}
			out = append(out, memory{filepath.Base(d), d, real, e.assetRoot(d)})
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if real, err := filepath.EvalSymlinks(filepath.Join(e.store, "global")); err == nil {
		out = append(out, memory{"global", "", real, e.assetRoot("")})
	}
	return out, nil
}

type owned struct{ owner, at string } // a directory, and its memory's place in the store

// owners lists every directory memory in the store.
func (e env) owners() ([]owned, error) {
	base := filepath.Join(e.store, "dirs")
	var out []owned
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == base && errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipAll
			}
			return err
		}
		if d.Name() != leaf {
			return nil
		}
		rel, _ := filepath.Rel(base, filepath.Dir(path))
		out = append(out, owned{e.unkey(rel), path})
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	return out, err
}

// orphanNote speaks up when the start directory has no memory while moved ones exist.
func (e env) orphanNote(mems []memory) string {
	for _, m := range mems {
		if m.owner != "" {
			return ""
		}
	}
	all, _ := e.owners()
	gone := 0
	for _, o := range all {
		if _, err := os.Stat(o.owner); err != nil {
			gone++
		}
	}
	if gone == 0 {
		return ""
	}
	return fmt.Sprintf("%d memories belong to directories that are gone: smooth dirs", gone)
}

// ---- facts

type fact struct {
	id, rel, project string // rel is the path inside its memory
	mem              int    // index into the scopes; 0 is the nearest
	about            []string
	when, start      time.Time // when its file was written, when its session began
	note             bool      // a standing note
	heading, body    string
}

var session = regexp.MustCompile(`^(\d{9,})-`)

// open loads everything the directory reads.
func (e env) open(dir string) ([]memory, []fact, []int, error) {
	start := e.abs(dir)
	mems, err := e.scopes(start)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(mems) == 0 {
		msg := fmt.Sprintf("no memory for %s or any directory above it, and no global one in %s", e.tilde(start), e.store)
		if note := e.orphanNote(mems); note != "" {
			msg += " · " + note
		}
		return nil, nil, nil, errors.New(msg)
	}
	facts, counts, err := load(mems)
	return mems, facts, counts, err
}

// load reads every entry: a .md whose parent directory is named <unix-ts>-<topic>.
func load(mems []memory) ([]fact, []int, error) {
	var facts []fact
	counts := make([]int, len(mems))
	for i, m := range mems {
		err := filepath.WalkDir(m.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "assets" {
					return filepath.SkipDir
				}
				return nil
			}
			stamp := session.FindStringSubmatch(filepath.Base(filepath.Dir(path)))
			if stamp == nil || !strings.HasSuffix(path, ".md") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(m.dir, path)
			// ponytail: dated by the file, since a session runs for days; a copy that drops file times
			// (a git checkout, plain cp) dates every fact at the copy, so read the session stamp then.
			got := parse(i, filepath.ToSlash(rel), stamp[1], info.ModTime(), string(data))
			counts[i] += len(got)
			facts = append(facts, got...)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return facts, counts, nil
}

// parse splits one entry into its facts: a fact starts at "## " outside a code fence.
func parse(mem int, rel, stamp string, when time.Time, text string) []fact {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	parts := strings.Split(rel, "/")
	secs, _ := strconv.ParseInt(stamp, 10, 64)
	base := fact{mem: mem, rel: rel, when: when, start: time.Unix(secs, 0)}
	base.note = strings.HasSuffix(parts[len(parts)-2], "-standing-notes")
	if len(parts) >= 3 {
		base.project = parts[0]
	}
	i := 0
	if lines[0] == "---" {
		for i = 1; i < len(lines) && lines[i] != "---"; i++ {
			if v, ok := strings.CutPrefix(lines[i], "about:"); ok {
				base.about = strings.FieldsFunc(v, func(r rune) bool {
					return unicode.IsSpace(r) || strings.ContainsRune(`[],"'`, r)
				})
			}
		}
	}
	var out []fact
	var body []string
	flush := func() {
		if len(out) > 0 {
			out[len(out)-1].body = strings.TrimSpace(strings.Join(body, "\n"))
		}
		body = body[:0]
	}
	fence := false
	for ; i < len(lines); i++ {
		l := lines[i]
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
		}
		if fence || !strings.HasPrefix(l, "## ") {
			body = append(body, l)
			continue
		}
		flush()
		f := base
		f.heading = strings.TrimSpace(l[3:])
		sum := sha1.Sum([]byte(rel + "\n" + f.heading))
		f.id = hex.EncodeToString(sum[:])[:8]
		out = append(out, f)
	}
	flush()
	return out
}

// only keeps the facts of the named projects: by folder, or by the about: list.
func only(facts []fact, project string) []fact {
	if project == "" {
		return facts
	}
	want := map[string]bool{}
	for _, p := range strings.Split(project, ",") {
		want[strings.TrimSpace(p)] = true
	}
	var out []fact
	for _, f := range facts {
		keep := want[f.project]
		for _, a := range f.about {
			keep = keep || want[a]
		}
		if keep {
			out = append(out, f)
		}
	}
	return out
}

// ---- matching and ranking

func alnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// words turns text into " w1 w2 … ": lowercase alphanumeric runs plus the parts of a camelCase
// run, so that a term matches at a word start when " "+term is a substring.
func words(s string) string {
	var b strings.Builder
	b.Grow(len(s) + len(s)/3 + 2)
	b.WriteByte(' ')
	emit := func(rs []rune) {
		for _, r := range rs {
			b.WriteRune(unicode.ToLower(r))
		}
		b.WriteByte(' ')
	}
	var run []rune
	end := func() {
		if len(run) == 0 {
			return
		}
		emit(run)
		cut := 0
		for k := 1; k < len(run); k++ {
			if unicode.IsUpper(run[k]) && !unicode.IsUpper(run[k-1]) {
				emit(run[cut:k])
				cut = k
			}
		}
		if cut > 0 {
			emit(run[cut:])
		}
		run = run[:0]
	}
	for _, r := range s {
		if alnum(r) {
			run = append(run, r)
		} else {
			end()
		}
	}
	end()
	return b.String()
}

var suffixes = []string{"ations", "ation", "ions", "ion", "ing", "ies", "ed", "es", "s", "e"}

// stem drops one suffix, keeping at least four characters, so migration finds migrate.
func stem(w string) string {
	for _, s := range suffixes {
		if strings.HasSuffix(w, s) && len(w)-len(s) >= 4 {
			return w[:len(w)-len(s)]
		}
	}
	return w
}

// terms are a query's lowercase alphanumeric runs, stemmed, without repeats.
func terms(args []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range args {
		for _, w := range strings.FieldsFunc(strings.ToLower(a), func(r rune) bool { return !alnum(r) }) {
			if w = stem(w); !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	return out
}

type hit struct {
	f     *fact
	got   int // distinct terms matched
	score float64
}

// rank orders the facts that have any term of a query: more distinct terms first, then BM25
// with a heading match counted three times, then newer.
// ponytail: tokenises every fact on every call, and knows no synonyms (login/auth); add an
// index past ~50 MB and a synonym list when retries start to cost more than they save.
func rank(facts []fact, args []string) (hits []hit, ts []string) {
	const k1, bLen = 1.2, 0.75
	ts = terms(args)
	if len(ts) == 0 {
		return nil, ts
	}
	var phrases []string // arguments of several words, such as IBLAI_ADMIN_TOKEN
	for _, a := range args {
		if len(terms([]string{a})) > 1 {
			phrases = append(phrases, strings.ToLower(a))
		}
	}
	type doc struct {
		h, b string
		n    float64
	}
	docs := make([]doc, len(facts))
	df := make([]float64, len(ts))
	total := 0.0
	for i := range facts {
		h, b := words(facts[i].heading), words(facts[i].body)
		docs[i] = doc{h, b, float64(strings.Count(h, " ") + strings.Count(b, " "))}
		total += docs[i].n
		for j, t := range ts {
			if strings.Contains(h, " "+t) || strings.Contains(b, " "+t) {
				df[j]++
			}
		}
	}
	n := float64(len(facts))
	avg := total / math.Max(n, 1)
	for i := range facts {
		d, x := docs[i], hit{f: &facts[i]}
		for j, t := range ts {
			tf := 3*float64(strings.Count(d.h, " "+t)) + float64(strings.Count(d.b, " "+t))
			if tf == 0 {
				continue
			}
			x.got++
			idf := math.Log(1 + (n-df[j]+0.5)/(df[j]+0.5))
			x.score += idf * tf * (k1 + 1) / (tf + k1*(1-bLen+bLen*d.n/avg))
		}
		if x.got == 0 {
			continue
		}
		if len(phrases) > 0 {
			low := strings.ToLower(facts[i].heading + "\n" + facts[i].body)
			for _, p := range phrases {
				if strings.Contains(low, p) {
					x.score *= 1.5
				}
			}
		}
		if facts[i].note {
			x.score *= 1.3
		}
		hits = append(hits, x)
	}
	sort.Slice(hits, func(a, b int) bool {
		x, y := hits[a], hits[b]
		switch {
		case x.got != y.got:
			return x.got > y.got
		case x.score != y.score:
			return x.score > y.score
		case !x.f.when.Equal(y.f.when):
			return x.f.when.After(y.f.when)
		}
		return x.f.id < y.f.id
	})
	return hits, ts
}

// ---- later facts that cite or correct an earlier one

var correction = regexp.MustCompile(`(?i)\bcorrect(ion|ions|s)\b|supersed`)

// laters are facts in the same memory, in another file, written after f's session began, that name
// f's file or id: the citation shows the order, and a cited file may grow after it.
func laters(facts []fact, f *fact) []*fact {
	path := strings.TrimSuffix(f.rel, ".md")
	var out []*fact
	for i := range facts {
		g := &facts[i]
		if g.mem != f.mem || g.rel == f.rel || !g.when.After(f.start) {
			continue
		}
		if strings.Contains(g.heading, path) || strings.Contains(g.body, path) ||
			strings.Contains(g.heading, f.id) || strings.Contains(g.body, f.id) {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].when.After(out[b].when) })
	return out
}

func corrected(facts []fact, f *fact) bool {
	for _, g := range laters(facts, f) {
		if correction.MatchString(g.heading) {
			return true
		}
	}
	return false
}

// ---- printing

func day(f *fact) string { return f.when.Format("2006-01-02") }

func describe(mems []memory, counts []int) string {
	parts := make([]string, len(mems))
	for i, m := range mems {
		parts[i] = fmt.Sprintf("%s %d", m.label, counts[i])
	}
	return strings.Join(parts, " + ") + " facts"
}

// where names a fact's project, and its memory when that is not the nearest one.
func where(mems []memory, f *fact) string {
	switch {
	case f.project == "":
		return mems[f.mem].label
	case f.mem == 0:
		return f.project
	}
	return mems[f.mem].label + ":" + f.project
}

// marks flags a line: ~ lacks a term, * standing note, ! a later fact corrects its file.
func marks(all []fact, f *fact, partial bool) string {
	m := ""
	if partial {
		m += "~"
	}
	if f.note {
		m += "*"
	}
	if corrected(all, f) {
		m += "!"
	}
	if m != "" {
		m += " "
	}
	return m
}

// clip cuts s to max runes; when a term first shows up past the cut it adds the words around it.
func clip(s string, max int, ts ...string) string {
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	out := string(rs[:max]) + "…"
	low := []rune(strings.ToLower(s))
	if len(low) != len(rs) {
		return out
	}
	for _, t := range ts {
		tr := []rune(t)
		at := -1
		for i := 0; i+len(tr) <= len(low); i++ {
			if (i == 0 || !alnum(low[i-1])) && string(low[i:i+len(tr)]) == t {
				at = i
				break
			}
		}
		if at < max {
			continue
		}
		a, b := at-12, at+len(tr)+28
		if a < max {
			a = max
		}
		if b >= len(rs) {
			return out + " " + string(rs[a:])
		}
		return out + " " + string(rs[a:b]) + "…"
	}
	return out
}

// ---- the five operations

func (e env) find(dir, project string, n int, args []string) (string, error) {
	if n <= 0 {
		n = 8
	}
	mems, all, counts, err := e.open(dir)
	if err != nil {
		return "", err
	}
	hits, ts := rank(only(all, project), args)
	if len(ts) == 0 {
		return "", errors.New("find needs a term")
	}
	full := 0 // facts that have every term; they sort first
	for full < len(hits) && hits[full].got == len(ts) {
		full++
	}
	asked := strings.Join(args, " ")
	searched := "searched " + describe(mems, counts)
	if project != "" {
		searched += ", project " + project
	}
	if note := e.orphanNote(mems); note != "" {
		searched += " · " + note
	}
	if len(hits) == 0 {
		return "", miss("no fact matches: " + asked + " · " + searched)
	}
	if n > len(hits) {
		n = len(hits)
	}
	var b strings.Builder
	switch {
	case full >= n:
		fmt.Fprintf(&b, "%d of %d · %s\n", n, full, searched)
	case full > 0:
		fmt.Fprintf(&b, "%d with every term, then %d of %d with some (~) · %s\n", full, n-full, len(hits)-full, searched)
	default:
		fmt.Fprintf(&b, "no fact has all of: %s · %d of %d with some · %s\n", asked, n, len(hits), searched)
	}
	for i, h := range hits[:n] {
		flags := marks(all, h.f, full > 0 && i >= full)
		fmt.Fprintf(&b, "%s  %s  %s  %s%s\n", h.f.id, where(mems, h.f), day(h.f), flags, clip(h.f.heading, 140, ts...))
	}
	return b.String(), nil
}

func (e env) show(dir string, ids []string) (string, error) {
	if len(ids) == 0 {
		return "", errors.New("show needs an id from find")
	}
	mems, all, _, err := e.open(dir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for k, id := range ids {
		if len(id) < 4 {
			return "", fmt.Errorf("%q is too short for an id", id)
		}
		var got []*fact
		for i := range all {
			if strings.HasPrefix(all[i].id, strings.ToLower(id)) {
				got = append(got, &all[i])
			}
		}
		if len(got) == 0 {
			return "", miss("no fact " + id + ": an id changes when its heading is reworded, run find again")
		}
		if len(got) > 1 {
			msg := []string{id + " is ambiguous:"}
			for _, f := range got {
				msg = append(msg, f.id+"  "+clip(f.heading, 80))
			}
			return "", miss(strings.Join(msg, "\n"))
		}
		f := got[0]
		if k > 0 {
			b.WriteString("\n")
		}
		place := f.rel
		if f.mem > 0 {
			place = mems[f.mem].label + ":" + place
		}
		fmt.Fprintf(&b, "%s · %s\n## %s\n\n%s\n", place, day(f), f.heading, f.body)
		at := filepath.Join(mems[f.mem].assets, filepath.Dir(f.rel))
		if items, err := os.ReadDir(at); err == nil && len(items) > 0 {
			names := make([]string, len(items))
			for i, it := range items {
				names[i] = it.Name()
				if it.IsDir() {
					names[i] += "/"
				}
			}
			fmt.Fprintf(&b, "assets: %s/  %s\n", e.tilde(at), strings.Join(names, " "))
		}
		for i, g := range laters(all, f) {
			if i == 6 {
				break
			}
			kind := ""
			if correction.MatchString(g.heading) {
				kind = "correction · "
			}
			fmt.Fprintf(&b, "later: %s %s %s%s\n", g.id, day(g), kind, clip(g.heading, 100))
		}
	}
	return b.String(), nil
}

// notes prints standing notes at three depths: projects, one project's files, one file's rules.
func (e env) notes(dir string, args []string) (string, error) {
	if len(args) > 2 {
		return "", errors.New("notes takes a project and a file at most")
	}
	_, all, _, err := e.open(dir)
	if err != nil {
		return "", err
	}
	want := map[string]bool{}
	if len(args) > 0 {
		for _, p := range strings.Split(args[0], ",") {
			want[p] = true
		}
	}
	rules := map[string]int{}            // per project
	files := map[string]map[string]int{} // per project: rules per file
	var picked []*fact
	for i := range all {
		f := &all[i]
		if !f.note {
			continue
		}
		p, name := f.project, strings.TrimSuffix(filepath.Base(f.rel), ".md")
		if p == "" {
			p = "."
		}
		rules[p]++
		if files[p] == nil {
			files[p] = map[string]int{}
		}
		files[p][name]++
		if len(args) == 2 && want[p] && name == strings.TrimSuffix(args[1], ".md") {
			picked = append(picked, f)
		}
	}
	var b strings.Builder
	switch len(args) {
	case 0:
		for _, p := range keys(rules) {
			fmt.Fprintf(&b, "%s  %d rules in %d files\n", p, rules[p], len(files[p]))
		}
		if b.Len() == 0 {
			return "", miss("no standing notes here")
		}
	case 1:
		for _, p := range keys(rules) {
			if want[p] {
				for _, name := range keys(files[p]) {
					fmt.Fprintf(&b, "%s  %d\n", name, files[p][name])
				}
			}
		}
		if b.Len() == 0 {
			return "", miss("no standing notes for " + args[0] + "; projects with notes: " + strings.Join(keys(rules), " "))
		}
	default:
		var later []*fact // corrections name a file, so they are listed once, under its rules
		seen := map[string]bool{}
		for _, f := range picked {
			fmt.Fprintf(&b, "%s  %s\n", f.id, f.heading)
			for _, g := range laters(all, f) {
				if correction.MatchString(g.heading) && !seen[g.id] {
					seen[g.id] = true
					later = append(later, g)
				}
			}
		}
		if b.Len() == 0 {
			return "", miss("no standing-note file " + args[1] + " in " + args[0])
		}
		for i, g := range later {
			if i == 6 {
				break
			}
			fmt.Fprintf(&b, "later: %s %s %s\n", g.id, day(g), clip(g.heading, 140))
		}
	}
	return b.String(), nil
}

func keys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// systemPrompt is what print-system-prompt prints for ~/.claude/CLAUDE.md.
//
//go:embed system-prompt.md
var systemPrompt string

var slug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

const template = `---
task: <what the task was, one line>
project: <the repo or area>
about: [<the systems these facts concern>]
date: YYYY-MM-DD
---

## <the fact, as one sentence that names its key identifier>

**Trap:** <what it looked like instead and what that cost, or "none">

**Evidence:** <repo@commit or version, the lines or the command with its output, and a recheck that works in a fresh clone>

**Apply:** <what to do differently next time>
`

func (e env) newEntry(dir string, global bool, project string, rest []string, in io.Reader, assets []string) (string, error) {
	if len(rest) < 2 || len(rest) > 3 || (len(rest) == 3 && rest[2] != "-") {
		return "", errors.New(`new takes a topic and a task, and "-" to read the entry from stdin`)
	}
	var body *string
	if len(rest) == 3 {
		data, err := io.ReadAll(in)
		if err != nil {
			return "", err
		}
		s := string(data)
		body = &s
	}
	return e.create(dir, global, project, rest[0], rest[1], body, assets)
}

// create starts an entry in the nearest directory memory, or the global one, making the
// directory's memory at the git root when the tree has none, and copies its assets beside it
// outside the memory. It never overwrites.
func (e env) create(dir string, global bool, project, topic, task string, body *string, assets []string) (string, error) {
	task = strings.TrimSuffix(task, ".md")
	names := []string{topic, task}
	if project != "" {
		names = append(names, project)
	}
	for _, s := range names {
		if !slug.MatchString(s) {
			return "", fmt.Errorf("%q is not a name: letters, digits, dots, dashes and underscores only", s)
		}
	}
	if body != nil && !strings.HasPrefix(*body, "## ") && !strings.Contains(*body, "\n## ") {
		return "", errors.New(`an entry needs at least one "## " fact`)
	}
	var srcs []string // checked before anything is written, so a refused save writes nothing
	seen := map[string]bool{}
	for _, a := range assets {
		src := e.abs(a)
		if a == "" || !exists(src) {
			return "", fmt.Errorf("no asset %q", a)
		}
		if seen[filepath.Base(src)] {
			return "", fmt.Errorf("two assets named %s", filepath.Base(src))
		}
		seen[filepath.Base(src)] = true
		srcs = append(srcs, src)
	}
	start := e.abs(dir)
	root, aroot, note := filepath.Join(e.store, "global"), e.assetRoot(""), ""
	if !global {
		mems, err := e.scopes(start)
		if err != nil {
			return "", err
		}
		root = ""
		for _, m := range mems {
			if m.owner != "" {
				root, aroot = m.dir, m.assets
				break
			}
		}
		if root == "" {
			owner := gitRoot(start)
			if strings.Contains(owner+string(filepath.Separator), string(filepath.Separator)+leaf+string(filepath.Separator)) {
				return "", fmt.Errorf("%s is a reserved name, so %s can have no memory", leaf, owner)
			}
			root, aroot = filepath.Join(e.store, "dirs", e.key(owner), leaf), e.assetRoot(owner)
			note = "created the memory of " + e.tilde(owner) + "\n"
			if gone := e.orphanNote(mems); gone != "" {
				note += gone + "\n"
			}
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	name := topic
	if !session.MatchString(topic) {
		name = fmt.Sprintf("%d-%s", e.now().Unix(), topic)
	} else if _, err := os.Stat(filepath.Join(root, project, topic)); err != nil {
		return "", fmt.Errorf("no session directory %s to add to", filepath.Join(project, topic))
	}
	var text string
	if body != nil {
		text = strings.TrimRight(*body, "\n") + "\n"
	} else {
		text = template
		if own, err := os.ReadFile(filepath.Join(root, "TEMPLATE.md")); err == nil {
			text = string(own)
		}
		text = fill(text, project, e.now())
	}
	path := filepath.Join(root, project, name, task+".md")
	at := filepath.Join(aroot, project, name)
	for _, src := range srcs {
		if dst := filepath.Join(at, filepath.Base(src)); exists(dst) {
			return "", fmt.Errorf("%s exists, and smooth never overwrites", dst)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("%s exists, and smooth never overwrites", path)
	}
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	out := note + path + "\n"
	for _, src := range srcs {
		dst := filepath.Join(at, filepath.Base(src))
		if err := copyAsset(src, dst); err != nil {
			return "", fmt.Errorf("wrote %s, then %w", path, err)
		}
		out += dst + "\n"
	}
	return out, nil
}

// copyAsset copies a file, keeping its mode, or a whole folder to dst, which must not exist.
func copyAsset(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.CopyFS(dst, os.DirFS(src))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, in); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// gitRoot is the nearest directory at or above dir that holds .git, else dir itself.
func gitRoot(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if d == filepath.Dir(d) {
			return dir
		}
	}
}

// fill stamps today's date, and the project when given, into a template's frontmatter.
func fill(tpl, project string, now time.Time) string {
	lines := strings.Split(tpl, "\n")
	if lines[0] != "---" {
		return tpl
	}
	for i := 1; i < len(lines) && lines[i] != "---"; i++ {
		switch {
		case strings.HasPrefix(lines[i], "date:"):
			lines[i] = "date: " + now.Format("2006-01-02")
		case strings.HasPrefix(lines[i], "project:") && project != "":
			lines[i] = "project: " + project
		}
	}
	return strings.Join(lines, "\n")
}

// dirs lists every memory in the store, and how to re-key one whose directory moved.
func (e env) dirs() (string, error) {
	all, err := e.owners()
	if err != nil {
		return "", err
	}
	sort.Slice(all, func(a, b int) bool { return all[a].owner < all[b].owner })
	var b strings.Builder
	count := func(at string) string {
		real, err := filepath.EvalSymlinks(at)
		if err != nil {
			return "points nowhere"
		}
		facts, _, err := load([]memory{{dir: real}})
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("%d facts", len(facts))
	}
	for _, o := range all {
		fmt.Fprintf(&b, "%s  %s", e.tilde(o.owner), count(o.at))
		if _, err := os.Stat(o.owner); err != nil {
			fmt.Fprintf(&b, "  directory gone; to re-key: mv %s %s", filepath.Dir(o.at), filepath.Join(e.store, "dirs", "home", "<its new path>"))
			if a := e.assetRoot(o.owner); exists(a) {
				fmt.Fprintf(&b, ", and mv %s %s", a, filepath.Join(e.store, "assets", "dirs", "home", "<its new path>"))
			}
		}
		b.WriteString("\n")
	}
	if g := filepath.Join(e.store, "global"); exists(g) {
		fmt.Fprintf(&b, "global  %s\n", count(g))
	}
	if b.Len() == 0 {
		return "", miss("no memories in " + e.store)
	}
	return b.String(), nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
