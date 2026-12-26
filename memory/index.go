package memory

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	ts_kotlin "github.com/tree-sitter-grammars/tree-sitter-kotlin/bindings/go"
	sitter "github.com/tree-sitter/go-tree-sitter"
	ts_c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	ts_go "github.com/tree-sitter/tree-sitter-go/bindings/go"
	ts_java "github.com/tree-sitter/tree-sitter-java/bindings/go"
	ts_js "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	ts_python "github.com/tree-sitter/tree-sitter-python/bindings/go"
)

type Chunk struct {
	Kind      string
	Name      string
	StartLine int
	EndLine   int
	Content   string
}

/*
How a language is split into chunks.
funcs are always a chunk of their own, also inside a class, and nothing in them is split further.
types are a chunk only when no funcs are in them, else their funcs are, so code is never stored twice.
extra picks out other nodes that are funcs, like a JavaScript `const f = () => {}`.
*/
type Grammar struct {
	language func() unsafe.Pointer
	funcs    map[string]bool
	types    map[string]bool
	extra    func(n *sitter.Node) bool
}

func set(kinds ...string) map[string]bool {
	m := make(map[string]bool)
	for _, k := range kinds {
		m[k] = true
	}
	return m
}

// A JavaScript `const f = () => {}` or `var f = function () {}`
func isFuncVar(n *sitter.Node) bool {
	if n.Kind() != "lexical_declaration" && n.Kind() != "variable_declaration" {
		return false
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		v := n.NamedChild(i).ChildByFieldName("value")
		if v != nil && (v.Kind() == "arrow_function" || v.Kind() == "function_expression") {
			return true
		}
	}
	return false
}

// A C global with a `{ ... }` initializer, like a listener struct or the keys[] of a config.h
func isCInit(n *sitter.Node) bool {
	if n.Kind() != "declaration" || n.Parent() == nil || n.Parent().Kind() != "translation_unit" {
		return false
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		v := n.NamedChild(i).ChildByFieldName("value")
		if v != nil && v.Kind() == "initializer_list" {
			return true
		}
	}
	return false
}

var (
	grammarC = &Grammar{ts_c.Language,
		set("function_definition", "preproc_function_def"),
		set("struct_specifier", "union_specifier", "enum_specifier", "type_definition"),
		isCInit}
	grammarGo = &Grammar{ts_go.Language,
		set("function_declaration", "method_declaration"),
		set("type_declaration"), nil}
	grammarPython = &Grammar{ts_python.Language,
		set("function_definition"),
		set("class_definition"), nil}
	grammarJS = &Grammar{ts_js.Language,
		set("function_declaration", "generator_function_declaration", "method_definition"),
		set("class_declaration"),
		isFuncVar}
	grammarJava = &Grammar{ts_java.Language,
		set("method_declaration", "constructor_declaration"),
		set("class_declaration", "interface_declaration", "enum_declaration", "record_declaration"), nil}
	grammarKotlin = &Grammar{ts_kotlin.Language,
		set("function_declaration", "secondary_constructor"),
		set("class_declaration", "object_declaration"), nil}
)

var CodeExtensions = map[string]*Grammar{
	".c":    grammarC,
	".h":    grammarC,
	".cpp":  grammarC,
	".hpp":  grammarC,
	".go":   grammarGo,
	".py":   grammarPython,
	".js":   grammarJS,
	".jsx":  grammarJS,
	".mjs":  grammarJS,
	".cjs":  grammarJS,
	".java": grammarJava,
	".kt":   grammarKotlin,
	".kts":  grammarKotlin,
}

var IgnoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"build":        true,
	"dist":         true,
	"bin":          true,
	"obj":          true,
	"vendor":       true,
	"target":       true,
	".gradle":      true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
}

/*
Files longer than this are left out: they are nearly always vendored libraries like stb_image.h
or generated code like glad.c, and their hundreds of functions would crowd out yours.
*/
const maxLines = 5000

// Reports whether mai knows how to split the file at path into chunks
func Supported(path string) bool {
	return CodeExtensions[strings.ToLower(filepath.Ext(path))] != nil
}

/*
Lists the files git would track in the repo at or above dir, without the ones .gitignore leaves out.
ok is false when dir is not in a git repo, or git is not installed.
*/
func gitFiles(dir string) (files []string, ok bool) {
	out, err := exec.Command("git", "-C", dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, false
	}
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, filepath.Join(dir, f))
		}
	}
	return files, true
}

// Reports whether .gitignore, or IgnoredDirs outside of git, leaves out the file at path
func Ignored(path string) bool {
	err := exec.Command("git", "-C", filepath.Dir(path), "check-ignore", "-q", "--", path).Run()
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return false
	}
	if err == nil {
		return true
	}
	// Not in a git repo
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if IgnoredDirs[part] {
			return true
		}
	}
	return false
}

/*
Indexes every file under root again, and forgets the ones that are gone.
In a git repo only the files git would track are indexed, so dependencies and build output are left out.
*/
func IndexRecursive(db *sql.DB, root string) {
	seen := make(map[string]bool)
	index := func(path string) {
		if !Supported(path) || seen[path] {
			return
		}
		// git still lists a tracked file you deleted until the deletion is committed
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return
		}
		seen[path] = true
		fmt.Printf("  -> Processing %s\n", path)
		IndexFile(db, path)
	}

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.IsDir() {
			index(path)
			return nil
		}
		if IgnoredDirs[d.Name()] {
			return filepath.SkipDir
		}
		// The root may be inside a repo, other folders only count when they are the top of one
		if _, err := os.Stat(filepath.Join(path, ".git")); err == nil || path == root {
			if files, ok := gitFiles(path); ok {
				for _, f := range files {
					index(f)
				}
				return filepath.SkipDir
			}
		}
		return nil
	})

	if err != nil {
		fmt.Printf("Walk error: %v\n", err)
		return
	}
	if err := RemoveMissing(db, root, seen); err != nil {
		fmt.Printf("Remove error: %v\n", err)
	}
}

// Replaces the chunks of the file at path with ones from what it holds now
func IndexFile(db *sql.DB, path string) {
	grammar := CodeExtensions[strings.ToLower(filepath.Ext(path))]
	if grammar == nil {
		return
	}

	code, err := os.ReadFile(path)
	if err != nil {
		fmt.Printf("Error reading %s: %v\n", path, err)
		return
	}

	var chunks []Chunk
	if lines := bytes.Count(code, []byte("\n")); lines > maxLines {
		// Still go on, to forget the chunks it had when it was shorter
		fmt.Printf("Skipping %s: %d lines is likely vendored or generated\n", path, lines)
	} else {
		chunks = scan(grammar, code)
		fmt.Printf("Indexing %d chunks from %s...\n", len(chunks), path)
	}

	// One transaction per file: much faster than one per chunk, and a search never sees half a file
	tx, err := db.Begin()
	if err != nil {
		fmt.Printf("Save error: %v\n", err)
		return
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM chunks WHERE path = ?", path); err != nil {
		fmt.Printf("Save error: %v\n", err)
		return
	}
	for _, c := range chunks {
		if err := SaveChunk(tx, path, c); err != nil {
			fmt.Printf("Save error: %v\n", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fmt.Printf("Save error: %v\n", err)
	}
}

// Reports whether a func is anywhere under n
func hasFunc(g *Grammar, n *sitter.Node) bool {
	for i := uint(0); i < n.ChildCount(); i++ {
		c := n.Child(i)
		if g.funcs[c.Kind()] || hasFunc(g, c) {
			return true
		}
	}
	return false
}

func isChunk(g *Grammar, n *sitter.Node) bool {
	kind := n.Kind()
	if g.funcs[kind] || (g.extra != nil && g.extra(n)) {
		return true
	}
	if !g.types[kind] || hasFunc(g, n) {
		return false
	}
	// In C, `struct foo *p` is a struct_specifier too: only keep the ones that define a body
	if strings.HasSuffix(kind, "_specifier") && n.ChildByFieldName("body") == nil {
		return false
	}
	return true
}

/*
Finds the name of what n defines.
It is in a name field (Go, Python, JS, Java), at the end of a chain of declarators (C),
or in the first child that has one (Go type_spec, JS variable_declarator).
*/
func symbolName(n *sitter.Node, code []byte) string {
	for depth := 0; n != nil && depth < 8; depth++ {
		if strings.HasSuffix(n.Kind(), "identifier") {
			return string(code[n.StartByte():n.EndByte()])
		}
		if c := n.ChildByFieldName("name"); c != nil {
			n = c
			continue
		}
		if c := n.ChildByFieldName("declarator"); c != nil {
			n = c
			continue
		}
		var next *sitter.Node
		for i := uint(0); i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if strings.HasSuffix(c.Kind(), "identifier") || c.ChildByFieldName("name") != nil || c.ChildByFieldName("declarator") != nil {
				next = c
				break
			}
		}
		n = next
	}
	return ""
}

/*
Finds where the chunk of n starts: at the decorators or export around it,
and at the comments right above it, so their words can be searched too.
*/
func chunkStart(n *sitter.Node) *sitter.Node {
	start := n
	for p := n.Parent(); p != nil && (p.Kind() == "decorated_definition" || p.Kind() == "export_statement"); p = p.Parent() {
		start = p
	}
	for prev := start.PrevSibling(); prev != nil && strings.Contains(prev.Kind(), "comment"); prev = prev.PrevSibling() {
		// A blank line between them means the comment is about something else
		if start.StartPosition().Row-prev.EndPosition().Row > 1 {
			break
		}
		start = prev
	}
	return start
}

func collect(g *Grammar, n *sitter.Node, code []byte, out *[]Chunk) {
	if isChunk(g, n) {
		start := chunkStart(n)
		*out = append(*out, Chunk{
			Kind:      n.Kind(),
			Name:      symbolName(n, code),
			StartLine: int(start.StartPosition().Row) + 1,
			EndLine:   int(n.EndPosition().Row) + 1,
			Content:   string(code[start.StartByte():n.EndByte()]),
		})
		return
	}
	for i := uint(0); i < n.ChildCount(); i++ {
		collect(g, n.Child(i), code, out)
	}
}

func scan(g *Grammar, code []byte) []Chunk {
	parser := sitter.NewParser()
	defer parser.Close()

	if err := parser.SetLanguage(sitter.NewLanguage(g.language())); err != nil {
		fmt.Printf("Language error: %v\n", err)
		return nil
	}
	tree := parser.Parse(code, nil)
	defer tree.Close()

	var results []Chunk
	collect(g, tree.RootNode(), code, &results)
	return results
}
