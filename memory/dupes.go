package memory

import (
	"database/sql"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Copy struct {
	Path      string
	Name      string
	Signature string
	StartLine int
	EndLine   int
	Project   string
	// When its lines last changed, by git blame, or else when its file did
	Changed time.Time
	// How alike it is to the code it was found for, from 0 to 1
	Alike float64
}

// Code that is in more than one place, the same or nearly
type DupeGroup struct {
	Copies []Copy
	// How alike its copies are, from 0 to 1, the least and the most alike pair
	Min, Max float64
	// Lines that would go if it were in one place
	Lines int
}

// Functions shorter than this many tokens, like getters, are alike without being copies
const minTokens = 20

/*
How many tokens in a row make one fingerprint of a function. Two, so a copy that was edited here and there
still shares most of them: four would miss a fixed copy of replace_home, which keeps only a third of them.
*/
const shingle = 2

/*
How much less alike two functions with the same name can be and still count as copies.
A copy usually keeps its name, while different functions with one name, like read_file, are under 40% alike.
*/
const sameNameSlack = 0.15

var (
	tokenRe       = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*|[0-9][0-9A-Za-z_.]*|[^\s\w]`)
	slashComments = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	hashComments  = regexp.MustCompile(`(?m)(^|\s)#[^\n]*`)
	luaComments   = regexp.MustCompile(`(?s)--\[\[.*?\]\]|--[^\n]*`)
)

// Takes out comments, so two copies are compared by their code and not by what was written about it
func stripComments(path, code string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".py", ".sh", ".bash":
		return hashComments.ReplaceAllString(code, "$1")
	case ".lua":
		return luaComments.ReplaceAllString(code, "")
	}
	return slashComments.ReplaceAllString(code, "")
}

// The fingerprints of code: a hash of every shingle tokens in a row, sorted, each once
func fingerprints(path, code string) []uint64 {
	tokens := tokenRe.FindAllString(stripComments(path, code), -1)
	if len(tokens) < minTokens {
		return nil
	}
	seen := make(map[uint64]bool)
	h := fnv.New64a()
	for i := 0; i+shingle <= len(tokens); i++ {
		h.Reset()
		for _, t := range tokens[i : i+shingle] {
			h.Write([]byte(t))
			h.Write([]byte{0})
		}
		seen[h.Sum64()] = true
	}
	prints := make([]uint64, 0, len(seen))
	for p := range seen {
		prints = append(prints, p)
	}
	sort.Slice(prints, func(i, j int) bool { return prints[i] < prints[j] })
	return prints
}

// How many fingerprints a and b share out of all they have, from 0 to 1
func jaccard(a, b []uint64) float64 {
	shared, i, j := 0, 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			shared++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return float64(shared) / float64(len(a)+len(b)-shared)
}

// The project of path: the longest project folder it is in
func projectOf(projects []Project, path string) string {
	best := ""
	for _, p := range projects {
		if strings.HasPrefix(path, p.Path+"/") && len(p.Path) > len(best) {
			best = p.Path
		}
	}
	return best
}

type pair struct {
	a, b int
	sim  float64
}

// Every function and type that is long enough to compare, with its fingerprints
func loadPrints(db *sql.DB) (copies []Copy, prints [][]uint64, projects []Project, err error) {
	projects, err = Projects(db)
	if err != nil {
		return nil, nil, nil, err
	}
	rows, err := db.Query(`
		SELECT path, name, COALESCE(signature, ''), start_line, end_line, content
		FROM chunks WHERE kind != 'top_level'`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Copy
		var content string
		if err := rows.Scan(&c.Path, &c.Name, &c.Signature, &c.StartLine, &c.EndLine, &content); err != nil {
			return nil, nil, nil, err
		}
		if p := fingerprints(c.Path, content); p != nil {
			c.Project = projectOf(projects, c.Path)
			copies = append(copies, c)
			prints = append(prints, p)
		}
	}
	return copies, prints, projects, rows.Err()
}

// Reports whether a and b are alike enough to be copies: minSim alike, or less when they have one name
func copiesOf(a, b *Copy, sim, minSim float64) bool {
	if minSim >= 1 {
		return sim >= 1
	}
	return sim >= minSim || (a.Name != "" && a.Name == b.Name && sim >= minSim-sameNameSlack)
}

// What a function or type was found to look like
type Similar struct {
	Copy
	Matches []Copy
}

/*
Finds the code in other projects that looks like the chunks of the file at path that are on any of lines,
each a first and last line. The chunks are given, so a file that isn't indexed can be compared too.
Most alike first, at most limit for each.
*/
func SimilarTo(db *sql.DB, path string, chunks []Chunk, lines [][2]int, minSim float64, limit int) ([]Similar, error) {
	copies, prints, projects, err := loadPrints(db)
	if err != nil {
		return nil, err
	}
	project := projectOf(projects, path)
	var found []Similar
	for _, ch := range chunks {
		touched := false
		for _, l := range lines {
			if ch.StartLine <= l[1] && ch.EndLine >= l[0] {
				touched = true
			}
		}
		mine := fingerprints(path, ch.Content)
		if !touched || ch.Kind == "top_level" || mine == nil {
			continue
		}
		t := &Copy{Path: path, Name: ch.Name, Signature: ch.Signature,
			StartLine: ch.StartLine, EndLine: ch.EndLine, Project: project}
		s := Similar{Copy: *t}
		for j := range copies {
			c := &copies[j]
			// Copies inside its own project are on purpose more often than not
			if c.Path == path || (project != "" && c.Project == project) {
				continue
			}
			if sim := jaccard(mine, prints[j]); copiesOf(t, c, sim, minSim) {
				m := *c
				m.Alike = sim
				s.Matches = append(s.Matches, m)
			}
		}
		if len(s.Matches) > 0 {
			sort.Slice(s.Matches, func(a, b int) bool { return s.Matches[a].Alike > s.Matches[b].Alike })
			if len(s.Matches) > limit {
				s.Matches = s.Matches[:limit]
			}
			found = append(found, s)
		}
	}
	return found, nil
}

/*
Finds the functions and types that are in more than one place, at least minSim alike, or minSim-sameNameSlack
when they have the same name, in different projects unless sameProject. With a scope, only the groups with a copy under it.
Biggest first, by the lines that would go if each were in one place.
*/
func Dupes(db *sql.DB, scope string, minSim float64, sameProject bool) ([]DupeGroup, error) {
	copies, prints, _, err := loadPrints(db)
	if err != nil {
		return nil, err
	}

	// Smallest first: a pair can't be lowest alike when one has less than lowest of the fingerprints of the other
	lowest := minSim - sameNameSlack
	// Asking for exact copies means exact
	if minSim >= 1 {
		lowest = 1
	}
	order := make([]int, len(copies))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return len(prints[order[i]]) < len(prints[order[j]]) })

	var mu sync.Mutex
	var pairs []pair
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < runtime.NumCPU(); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var found []pair
			for x := range next {
				a := order[x]
				for _, b := range order[x+1:] {
					if float64(len(prints[a])) < lowest*float64(len(prints[b])) {
						break
					}
					if copies[a].Path == copies[b].Path && copies[a].StartLine == copies[b].StartLine {
						continue
					}
					if !sameProject && copies[a].Project == copies[b].Project {
						continue
					}
					if s := jaccard(prints[a], prints[b]); copiesOf(&copies[a], &copies[b], s, minSim) {
						found = append(found, pair{a, b, s})
					}
				}
			}
			mu.Lock()
			pairs = append(pairs, found...)
			mu.Unlock()
		}()
	}
	for x := range order {
		next <- x
	}
	close(next)
	wg.Wait()

	// Alike pairs that share a copy are one group
	parent := make([]int, len(copies))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	for _, p := range pairs {
		parent[find(p.a)] = find(p.b)
	}
	byRoot := make(map[int]*DupeGroup)
	members := make(map[int][]int)
	for _, p := range pairs {
		r := find(p.a)
		g := byRoot[r]
		if g == nil {
			g = &DupeGroup{Min: 1}
			byRoot[r] = g
		}
		g.Min = min(g.Min, p.sim)
		g.Max = max(g.Max, p.sim)
	}
	for i := range copies {
		if r := find(i); byRoot[r] != nil {
			members[r] = append(members[r], i)
		}
	}

	var groups []DupeGroup
	for r, g := range byRoot {
		in, longest := scope == "", 0
		for _, i := range members[r] {
			c := copies[i]
			g.Copies = append(g.Copies, c)
			lines := c.EndLine - c.StartLine + 1
			g.Lines += lines
			longest = max(longest, lines)
			if scope != "" && strings.HasPrefix(c.Path, scope) {
				in = true
			}
		}
		g.Lines -= longest
		sort.Slice(g.Copies, func(i, j int) bool { return g.Copies[i].Path < g.Copies[j].Path })
		if in {
			groups = append(groups, *g)
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Lines != groups[j].Lines {
			return groups[i].Lines > groups[j].Lines
		}
		return groups[i].Copies[0].Path < groups[j].Copies[0].Path
	})
	return groups, nil
}

var committerTime = regexp.MustCompile(`(?m)^committer-time (\d+)$`)

// Finds when the lines of c last changed: by git blame, or else when its file did
func (c *Copy) FindChanged() {
	out, err := exec.Command("git", "-C", filepath.Dir(c.Path), "blame", "--porcelain",
		"-L", strconv.Itoa(c.StartLine)+","+strconv.Itoa(c.EndLine), "--", filepath.Base(c.Path)).Output()
	if err == nil {
		for _, m := range committerTime.FindAllStringSubmatch(string(out), -1) {
			if t, err := strconv.ParseInt(m[1], 10, 64); err == nil && time.Unix(t, 0).After(c.Changed) {
				c.Changed = time.Unix(t, 0)
			}
		}
	}
	if c.Changed.IsZero() {
		if info, err := os.Stat(c.Path); err == nil {
			c.Changed = info.ModTime()
		}
	}
}

// Finds when the lines of every copy last changed, newest first, to tell which copy is the latest
func (g *DupeGroup) FindChanged() {
	for i := range g.Copies {
		g.Copies[i].FindChanged()
	}
	sort.SliceStable(g.Copies, func(i, j int) bool { return g.Copies[i].Changed.After(g.Copies[j].Changed) })
}
