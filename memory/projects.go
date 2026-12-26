package memory

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Project struct {
	Path      string
	Languages []string
	// The first line of its README that says something
	About string
}

var languageNames = map[string]string{
	".c": "C", ".h": "C", ".cpp": "C++", ".hpp": "C++", ".go": "Go", ".py": "Python",
	".js": "JavaScript", ".jsx": "JavaScript", ".mjs": "JavaScript", ".cjs": "JavaScript",
	".ts": "TypeScript", ".tsx": "TypeScript", ".mts": "TypeScript", ".cts": "TypeScript",
	".java": "Java", ".kt": "Kotlin", ".kts": "Kotlin", ".rs": "Rust", ".lua": "Lua",
	".sh": "shell", ".bash": "shell",
}

// Longest the line about a project gets before it is cut
const aboutLength = 120

var linkRe = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)

// The first line of the README in dir that is not a heading, a badge, a picture, a table or code
func readmeLine(dir string) string {
	for _, name := range []string{"README.md", "README", "readme.md", "README.txt"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(data), "\n") {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "!") || strings.HasPrefix(l, "[!") ||
				strings.HasPrefix(l, "<") || strings.HasPrefix(l, "```") || strings.HasPrefix(l, "|") ||
				strings.HasPrefix(l, "---") || strings.HasPrefix(l, "===") {
				continue
			}
			l = strings.TrimSpace(strings.ReplaceAll(linkRe.ReplaceAllString(l, "$1"), "**", ""))
			if len(l) > aboutLength {
				cut := strings.LastIndexByte(l[:aboutLength], ' ')
				if cut < aboutLength/2 {
					cut = aboutLength
				}
				l = l[:cut] + "…"
			}
			return l
		}
		return ""
	}
	return ""
}

// Reports whether dir is in a git repo, which makes it one project
func inRepo(dir string) bool {
	return exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree").Run() == nil
}

/*
The projects under the roots: a root in a git repo is one,
else each folder in it with indexed code is, like every project in ~/.nky/git.
*/
func Projects(db *sql.DB) ([]Project, error) {
	roots, err := Roots(db)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query("SELECT path FROM files")
	if err != nil {
		return nil, err
	}
	var files []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err == nil {
			files = append(files, p)
		}
	}
	rows.Close()

	// How many files of each language every project has
	counts := make(map[string]map[string]int)
	for _, root := range roots {
		whole := inRepo(root)
		for _, f := range files {
			rel, ok := strings.CutPrefix(f, root+"/")
			if !ok {
				continue
			}
			dir := root
			if part, _, found := strings.Cut(rel, "/"); !whole && found {
				dir = filepath.Join(root, part)
			}
			if counts[dir] == nil {
				counts[dir] = make(map[string]int)
			}
			if lang := languageNames[strings.ToLower(filepath.Ext(f))]; lang != "" {
				counts[dir][lang]++
			}
		}
	}

	var projects []Project
	for dir, langs := range counts {
		p := Project{Path: dir, About: readmeLine(dir)}
		for l := range langs {
			p.Languages = append(p.Languages, l)
		}
		sort.Slice(p.Languages, func(i, j int) bool {
			a, b := p.Languages[i], p.Languages[j]
			return langs[a] > langs[b] || (langs[a] == langs[b] && a < b)
		})
		if len(p.Languages) > 3 {
			p.Languages = p.Languages[:3]
		}
		projects = append(projects, p)
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].Path < projects[j].Path })
	return projects, nil
}
