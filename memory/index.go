package memory

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	ts_kotlin "github.com/tree-sitter-grammars/tree-sitter-kotlin/bindings/go"
	ts_lua "github.com/tree-sitter-grammars/tree-sitter-lua/bindings/go"
	sitter "github.com/tree-sitter/go-tree-sitter"
	ts_bash "github.com/tree-sitter/tree-sitter-bash/bindings/go"
	ts_c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	ts_go "github.com/tree-sitter/tree-sitter-go/bindings/go"
	ts_java "github.com/tree-sitter/tree-sitter-java/bindings/go"
	ts_js "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	ts_python "github.com/tree-sitter/tree-sitter-python/bindings/go"
	ts_rust "github.com/tree-sitter/tree-sitter-rust/bindings/go"
	ts_ts "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

type Chunk struct {
	Kind string
	Name string
	// What declares it without its body, like `static int cp_width(unsigned cp)`
	Signature string
	StartLine int
	EndLine   int
	Content   string

	// Where it is in the file, to find the code no chunk has
	startByte, endByte uint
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

// A Lua `local f = function () end` or `M.f = function () end`
func isLuaFunc(n *sitter.Node) bool {
	if n.Kind() == "variable_declaration" && n.NamedChildCount() == 1 {
		n = n.NamedChild(0)
	}
	if n.Kind() != "assignment_statement" {
		return false
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		list := n.NamedChild(i)
		if list.Kind() != "expression_list" {
			continue
		}
		for j := uint(0); j < list.NamedChildCount(); j++ {
			if list.NamedChild(j).Kind() == "function_definition" {
				return true
			}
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
	tsFuncs = set("function_declaration", "generator_function_declaration", "method_definition")
	tsTypes = set("class_declaration", "abstract_class_declaration", "interface_declaration",
		"enum_declaration", "type_alias_declaration")
	grammarTS   = &Grammar{ts_ts.LanguageTypescript, tsFuncs, tsTypes, isFuncVar}
	grammarTSX  = &Grammar{ts_ts.LanguageTSX, tsFuncs, tsTypes, isFuncVar}
	grammarRust = &Grammar{ts_rust.Language,
		set("function_item", "macro_definition"),
		set("struct_item", "enum_item", "union_item", "trait_item", "impl_item", "type_item"), nil}
	grammarLua = &Grammar{ts_lua.Language,
		set("function_declaration"),
		set(), isLuaFunc}
	grammarBash = &Grammar{ts_bash.Language,
		set("function_definition"),
		set(), nil}
)

// Top-level code that is not worth a chunk of its own
var boring = set("preproc_include", "import_declaration", "import_statement", "import_from_statement",
	"future_import_statement", "package_clause", "package_declaration", "package_header", "import_list",
	"import_header", "import", "package", "use_declaration", "extern_crate_declaration", "mod_item")

// Longest a chunk of top-level code gets before a new one starts
const topLevelLines = 60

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
	".ts":   grammarTS,
	".mts":  grammarTS,
	".cts":  grammarTS,
	".tsx":  grammarTSX,
	".rs":   grammarRust,
	".lua":  grammarLua,
	".sh":   grammarBash,
	".bash": grammarBash,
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

// Where indexing says what it does
var Out io.Writer = os.Stdout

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

// Reports whether the file at path changed since it was indexed, or never was
func changed(db *sql.DB, path string, info os.FileInfo) bool {
	var mtime, size int64
	err := db.QueryRow("SELECT mtime, size FROM files WHERE path = ?", path).Scan(&mtime, &size)
	return err != nil || mtime != info.ModTime().UnixNano() || size != info.Size()
}

/*
Indexes the files under root that changed since they were indexed, and forgets the ones that are gone.
In a git repo only the files git would track are indexed, so dependencies and build output are left out.
*/
func IndexRecursive(db *sql.DB, root string) {
	seen := make(map[string]bool)
	index := func(path string) {
		if !Supported(path) || seen[path] {
			return
		}
		// git still lists a tracked file you deleted until the deletion is committed
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		seen[path] = true
		if changed(db, path, info) {
			fmt.Fprintf(Out, "  -> Processing %s\n", path)
			IndexFile(db, path)
		}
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
		fmt.Fprintf(Out, "Walk error: %v\n", err)
		return
	}
	if err := RemoveMissing(db, root, seen); err != nil {
		fmt.Fprintf(Out, "Remove error: %v\n", err)
	}
}

// Replaces the chunks of the file at path with ones from what it holds now
func IndexFile(db *sql.DB, path string) {
	grammar := CodeExtensions[strings.ToLower(filepath.Ext(path))]
	if grammar == nil {
		return
	}

	// Before reading, so a change made while it is read is seen next time
	info, err := os.Stat(path)
	if err != nil {
		fmt.Fprintf(Out, "Error reading %s: %v\n", path, err)
		return
	}
	code, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(Out, "Error reading %s: %v\n", path, err)
		return
	}

	var chunks []Chunk
	if lines := bytes.Count(code, []byte("\n")); lines > maxLines {
		// Still go on, to forget the chunks it had when it was shorter
		fmt.Fprintf(Out, "Skipping %s: %d lines is likely vendored or generated\n", path, lines)
	} else {
		chunks = scan(grammar, code)
		fmt.Fprintf(Out, "Indexing %d chunks from %s...\n", len(chunks), path)
	}

	// One transaction per file: much faster than one per chunk, and a search never sees half a file
	tx, err := db.Begin()
	if err != nil {
		fmt.Fprintf(Out, "Save error: %v\n", err)
		return
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM chunks WHERE path = ?", path); err != nil {
		fmt.Fprintf(Out, "Save error: %v\n", err)
		return
	}
	for _, c := range chunks {
		if err := SaveChunk(tx, path, c); err != nil {
			fmt.Fprintf(Out, "Save error: %v\n", err)
			return
		}
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO files (path, mtime, size) VALUES (?, ?, ?)",
		path, info.ModTime().UnixNano(), info.Size()); err != nil {
		fmt.Fprintf(Out, "Save error: %v\n", err)
		return
	}
	if err := tx.Commit(); err != nil {
		fmt.Fprintf(Out, "Save error: %v\n", err)
	}
}

// Reports whether path is a root or inside one, so a search keeps it up to date
// The chunks of the file at path as it is now, without saving them
func ChunkFile(path string) ([]Chunk, error) {
	grammar := CodeExtensions[strings.ToLower(filepath.Ext(path))]
	if grammar == nil {
		return nil, fmt.Errorf("%s: not a language mai knows", path)
	}
	code, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if lines := bytes.Count(code, []byte("\n")); lines > maxLines {
		return nil, fmt.Errorf("%s: %d lines is likely vendored or generated", path, lines)
	}
	return scan(grammar, code), nil
}

func UnderRoot(db *sql.DB, path string) bool {
	var n int
	db.QueryRow("SELECT count(*) FROM roots WHERE path = ? OR substr(?, 1, length(path) + 1) = path || '/'", path, path).Scan(&n)
	return n > 0
}

// Indexes the file at path again if it changed since it was, or never was
func IndexIfChanged(db *sql.DB, path string) {
	if info, err := os.Stat(path); err == nil && changed(db, path, info) {
		IndexFile(db, path)
	}
}

/*
Remembers root, so a search indexes again what changed under it.
A root inside another one is left out, and roots inside this one are replaced by it.
*/
func AddRoot(db *sql.DB, root string) error {
	prefix := strings.TrimSuffix(root, "/") + "/"
	var outer int
	if err := db.QueryRow("SELECT count(*) FROM roots WHERE path = ? OR substr(?, 1, length(path) + 1) = path || '/'",
		root, root).Scan(&outer); err != nil || outer > 0 {
		return err
	}
	if _, err := db.Exec("DELETE FROM roots WHERE substr(path, 1, length(?)) = ?", prefix, prefix); err != nil {
		return err
	}
	_, err := db.Exec("INSERT INTO roots (path) VALUES (?)", root)
	return err
}

// The folders given to mai index, or outlined
func Roots(db *sql.DB) ([]string, error) {
	rows, err := db.Query("SELECT path FROM roots ORDER BY path")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var roots []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err == nil {
			roots = append(roots, r)
		}
	}
	return roots, rows.Err()
}

/*
Indexes again what changed under every root since the last time, so a search never finds old code
or line numbers that moved. Only files whose time or size changed are read, so this is quick.
A root that is gone, like on a disk that isn't mounted, keeps its index.
*/
func Refresh(db *sql.DB) error {
	roots, err := Roots(db)
	if err != nil {
		return err
	}
	for _, r := range roots {
		if info, err := os.Stat(r); err == nil && info.IsDir() {
			IndexRecursive(db, r)
		}
	}
	return nil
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
It is in a name field (Go, Python, JS, Java, Lua's M.setup), at the end of a chain of declarators (C),
or in the first child that has one (Go type_spec, JS variable_declarator).
*/
func symbolName(n *sitter.Node, code []byte) string {
	for depth := 0; n != nil && depth < 8; depth++ {
		if strings.HasSuffix(n.Kind(), "identifier") {
			return string(code[n.StartByte():n.EndByte()])
		}
		if c := n.ChildByFieldName("name"); c != nil {
			// Not always an identifier: M.setup in Lua, Foo::bar in Rust
			if text := string(code[c.StartByte():c.EndByte()]); len(text) <= 80 && !strings.Contains(text, "\n") {
				return text
			}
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

// Longest a signature gets before it is cut
const signatureLength = 160

// Puts text on one line and cuts it at signatureLength
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > signatureLength {
		text = strings.TrimRightFunc(text[:signatureLength], func(r rune) bool { return r > 127 }) + "…"
	}
	return text
}

/*
Finds what declares n: everything before its body, like `void replace_home(char *str)` or `class Foo(Base):`,
or else its first line, like `const draw = (ctx) => {`.
*/
func signature(n *sitter.Node, code []byte) string {
	text := string(code[n.StartByte():n.EndByte()])
	if body := n.ChildByFieldName("body"); body != nil && body.StartByte() > n.StartByte() {
		text = string(code[n.StartByte():body.StartByte()])
	} else if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	return oneLine(text)
}

// The last line of n. A C #define ends with its newline, which tree-sitter counts as the start of the next line
func endLine(n *sitter.Node) int {
	end := n.EndPosition()
	if end.Column == 0 && end.Row > n.StartPosition().Row {
		return int(end.Row)
	}
	return int(end.Row) + 1
}

// The first line of text that has something on it
func firstLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) != "" {
			return oneLine(l)
		}
	}
	return ""
}

/*
Finds where the chunk of n starts: at the decorators or export around it,
and at the comments and Rust attributes like #[test] right above it, so their words can be searched too.
*/
func chunkStart(n *sitter.Node) *sitter.Node {
	start := n
	for p := n.Parent(); p != nil && (p.Kind() == "decorated_definition" || p.Kind() == "export_statement"); p = p.Parent() {
		start = p
	}
	for prev := start.PrevSibling(); prev != nil && (strings.Contains(prev.Kind(), "comment") || prev.Kind() == "attribute_item"); prev = prev.PrevSibling() {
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
		name, sig := symbolName(n, code), signature(n, code)
		// `typedef struct {` says nothing until its name, which comes after the body
		if strings.HasSuffix(sig, "{") && name != "" && !strings.Contains(sig, name) {
			sig += " … } " + name
		} else {
			sig = strings.TrimSpace(strings.TrimSuffix(sig, "{"))
		}
		*out = append(*out, Chunk{
			Kind:      n.Kind(),
			Name:      name,
			Signature: sig,
			StartLine: int(start.StartPosition().Row) + 1,
			EndLine:   endLine(n),
			Content:   string(code[start.StartByte():n.EndByte()]),
			startByte: start.StartByte(),
			endByte:   n.EndByte(),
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
		fmt.Fprintf(Out, "Language error: %v\n", err)
		return nil
	}
	tree := parser.Parse(code, nil)
	defer tree.Close()

	var results []Chunk
	root := tree.RootNode()
	collect(g, root, code, &results)
	return append(results, topLevel(root, code, results)...)
}

/*
Groups the top-level code that no chunk has, like the commands of a shell script or the body of a Python script,
into chunks of up to about topLevelLines lines. Imports, comments and one-liners alone are left out.
*/
func topLevel(root *sitter.Node, code []byte, chunks []Chunk) []Chunk {
	covered := func(n *sitter.Node) bool {
		for _, c := range chunks {
			if c.startByte < n.EndByte() && n.StartByte() < c.endByte {
				return true
			}
		}
		return false
	}

	var out []Chunk
	var run []*sitter.Node
	flush := func() {
		// The first code that isn't an import or a comment, to say what the chunk has
		var interesting *sitter.Node
		for _, n := range run {
			if !boring[n.Kind()] && !strings.Contains(n.Kind(), "comment") {
				interesting = n
				break
			}
		}
		first, last := run[0], run[len(run)-1]
		// Not a lone `return M` either
		if interesting != nil && len(bytes.TrimSpace(code[first.StartByte():last.EndByte()])) >= 30 {
			out = append(out, Chunk{
				Kind:      "top_level",
				Signature: firstLine(string(code[interesting.StartByte():interesting.EndByte()])),
				StartLine: int(first.StartPosition().Row) + 1,
				EndLine:   endLine(last),
				Content:   string(code[first.StartByte():last.EndByte()]),
				startByte: first.StartByte(),
				endByte:   last.EndByte(),
			})
		}
		run = nil
	}

	for i := uint(0); i < root.NamedChildCount(); i++ {
		n := root.NamedChild(i)
		if covered(n) {
			if len(run) > 0 {
				flush()
			}
			continue
		}
		if len(run) > 0 && n.EndPosition().Row-run[0].StartPosition().Row >= topLevelLines {
			flush()
		}
		run = append(run, n)
	}
	if len(run) > 0 {
		flush()
	}
	return out
}
