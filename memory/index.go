package memory

import (
	"database/sql"
	"fmt"
	"os"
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

var (
	grammarC = &Grammar{ts_c.Language,
		set("function_definition"),
		set("struct_specifier", "union_specifier", "enum_specifier", "type_definition"), nil}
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

// Reports whether mai knows how to split the file at path into chunks
func Supported(path string) bool {
	return CodeExtensions[strings.ToLower(filepath.Ext(path))] != nil
}

// Indexes every file under root again, and forgets the ones that are gone
func IndexRecursive(db *sql.DB, root string) {
	seen := make(map[string]bool)
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if IgnoredDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		if !Supported(path) {
			return nil
		}

		seen[path] = true
		fmt.Printf("  -> Processing %s\n", path)
		IndexFile(db, path)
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

	chunks := scan(grammar, code)
	fmt.Printf("Indexing %d chunks from %s...\n", len(chunks), path)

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

func collect(g *Grammar, n *sitter.Node, code []byte, out *[]Chunk) {
	if isChunk(g, n) {
		*out = append(*out, Chunk{
			Kind:      n.Kind(),
			StartLine: int(n.StartPosition().Row) + 1,
			EndLine:   int(n.EndPosition().Row) + 1,
			Content:   string(code[n.StartByte():n.EndByte()]),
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
