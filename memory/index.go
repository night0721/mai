package memory

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
	ts_c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	ts_go "github.com/tree-sitter/tree-sitter-go/bindings/go"
)

type Chunk struct {
	Kind    string
	Content string
}

var IgnoredDirs = map[string]bool{
	".git": true,
	"node_modules": true,
	"build": true,
	"dist": true,
	"bin": true,
	"obj": true,
	"vendor": true,
}

var CodeExtensions = map[string]bool{
	".c": true,
	".cpp": true,
	".h": true,
	".hpp": true,
	".go": true,
	".py": true,
	".java": true,
	".kt": true,
	".kts": true,
	".js": true,
	".ts": true,
	".tsx": true,
	".jsx": true,
	".rs": true,
	".cs": true,
	".css": true,
	".scss": true,
	".html": true,
	".lua": true,
	".sh": true,
	".md": true,
	".json": true,
	".yaml": true,
	".yml": true,
}

func IndexRecursive(db *sql.DB, root string) {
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

		ext := strings.ToLower(filepath.Ext(path))
		if !CodeExtensions[ext] {
			return nil
		}

		fmt.Printf("  -> Processing %s\n", path)
		IndexFile(db, path)
		return nil
	})

	if err != nil {
		fmt.Printf("Walk error: %v\n", err)
	}
}

func IndexFile(db *sql.DB, path string) {
	code, err := os.ReadFile(path)
	if err != nil {
		fmt.Printf("Error reading %s: %v\n", path, err)
		return
	}

	ext := "c"
	if strings.HasSuffix(path, ".go") {
		ext = "go"
	}

	chunks := scan(ext, code)
	fmt.Printf("Ingesting %d chunks from %s...\n", len(chunks), path)
	for _, c := range chunks {
		vec64, err := GetEmbedding(c.Content)
		if err != nil {
			fmt.Printf("Embedding error: %v\n", err)
			continue
		}

		vec32 := make([]float32, len(vec64))
		for i, v := range vec64 {
			vec32[i] = float32(v)
		}

		err = SaveChunk(db, path, c.Kind, c.Content, vec32)
		if err != nil {
			fmt.Printf("Save error: %v\n", err)
		}

	}
}

func getLanguage(ext string) *sitter.Language {
	switch ext {
	case "go":
		return sitter.NewLanguage(ts_go.Language())
	default:
		return sitter.NewLanguage(ts_c.Language())
	}
}

func scan(ext string, code []byte) []Chunk {
	var results []Chunk
	parser := sitter.NewParser()
	defer parser.Close()

	var lang *sitter.Language
	if ext == "go" {
		lang = sitter.NewLanguage(ts_go.Language())
	} else {
		lang = sitter.NewLanguage(ts_c.Language())
	}

	parser.SetLanguage(lang)
	tree := parser.Parse(code, nil)
	defer tree.Close()

	root := tree.RootNode()

	var queries = map[string]string{
		"c":  `[(function_definition) (struct_specifier)] @item`,
		"go": `[(function_declaration) (method_declaration) (type_declaration)] @item`,
	}

	queryStr, ok := queries[ext]
	if !ok {
		fmt.Printf("Unsupported extension: %s\n", ext)
		return nil
	}

	q, qErr := sitter.NewQuery(lang, queryStr)
	if q == nil {
		fmt.Printf("Query error: %v\n", qErr)
		return nil
	}
	defer q.Close()

	cursor := sitter.NewQueryCursor()
	defer cursor.Close()

	matches := cursor.Matches(q, root, code)

	found := false
	for {
		match := matches.Next()
		if match == nil {
			break
		}
		found = true
		for _, cap := range match.Captures {
			start := cap.Node.StartByte()
			end := cap.Node.EndByte()
			results = append(results, Chunk{Kind: cap.Node.Kind(), Content: string(code[start:end])})
		}
	}

	if !found {
		fmt.Println("No matches. Root Kind:", root.Kind())
		sexp := root.ToSexp()
		if len(sexp) > 100 {
			sexp = sexp[:100]
		}
		fmt.Println("First 100 chars of tree S-exp:", sexp)
	}

	return results
}
