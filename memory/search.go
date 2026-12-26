package memory

import (
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type SearchResult struct {
	Chunk
	Path string
	// How many words of the query it has, each counted by how rare it is
	Words float64
	// BM25 score from FTS5, lower is better
	Rank float64
}

var wordRe = regexp.MustCompile(`[A-Za-z0-9_]+`)
var fileRe = regexp.MustCompile(`([a-zA-Z0-9_-]+\.[a-z]+)`)

var ErrNoWords = errors.New(`every word of the query is shorter than 3 characters or too common, like "the"`)

// How many of the best matches by BM25 are sorted again by how many words they have
const candidates = 200

/*
Words that say nothing about the code, in queries like "how do I read the battery with sysfs".
Not ones that start names, like canCraft, shouldRetry or isEmpty.
*/
var stopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "into": true, "that": true,
	"this": true, "how": true, "what": true, "where": true, "which": true, "when": true,
	"did": true, "are": true, "was": true, "about": true,
}

/*
Splits a query into its words, each with the forms of it to look for,
so "gitignored" also finds gitignore and "characters" finds character.
The trigram tokenizer can't match words shorter than 3 characters, so they are left out.
*/
func queryWords(query string) [][]string {
	var words [][]string
	seen := make(map[string]bool)
	for _, w := range wordRe.FindAllString(strings.ToLower(query), -1) {
		if len(w) < 3 || stopWords[w] {
			continue
		}
		forms := []string{w}
		for _, suffix := range []string{"ing", "ed", "es", "s"} {
			if stem := strings.TrimSuffix(w, suffix); stem != w && len(stem) >= 4 {
				forms = append(forms, stem)
				break
			}
		}
		// "notes" and "note" are one word, else matching it would count twice
		stem := forms[len(forms)-1]
		if seen[stem] {
			continue
		}
		seen[stem] = true
		words = append(words, forms)
	}
	return words
}

// Quotes every form so that dots, quotes and other FTS5 syntax in a query can't break it
func ftsQuery(words [][]string) string {
	var terms []string
	for _, forms := range words {
		for _, f := range forms {
			terms = append(terms, `"`+f+`"`)
		}
	}
	return strings.Join(terms, " OR ")
}

/*
How much finding each word says about a chunk: a lot for a rare word like "clipboard", little for "file".
It is the inverse document frequency that BM25 uses too, over names and code but not paths,
which have words like "home" in every chunk.
*/
func weighWords(db *sql.DB, words [][]string) ([]float64, error) {
	var total float64
	if err := db.QueryRow("SELECT count(*) FROM chunks").Scan(&total); err != nil {
		return nil, err
	}
	weights := make([]float64, len(words))
	for i, forms := range words {
		var n float64
		match := "{name content} : (" + ftsQuery([][]string{forms}) + ")"
		if err := db.QueryRow("SELECT count(*) FROM fts_chunks WHERE fts_chunks MATCH ?", match).Scan(&n); err != nil {
			return nil, err
		}
		weights[i] = math.Log((total-n+0.5)/(n+0.5) + 1)
	}
	return weights, nil
}

/*
Adds up the weights of the words of the query in the name, code and file name of a chunk,
twice for one in the name. Not in the rest of the path, for the same reason as in weighWords.
*/
func countWords(words [][]string, weights []float64, r *SearchResult) float64 {
	name := strings.ToLower(r.Name)
	text := strings.ToLower(filepath.Base(r.Path) + "\n" + r.Content)
	n := 0.0
	for i, forms := range words {
		for _, f := range forms {
			if strings.Contains(name, f) {
				n += 2 * weights[i]
				break
			}
			if strings.Contains(text, f) {
				n += weights[i]
				break
			}
		}
	}
	// A block of top-level code holds many unrelated words, so they say less about it than about a function
	if r.Kind == "top_level" {
		n *= 0.8
	}
	return n
}

/*
Searches the chunks by keyword with FTS5.
The chunks with the most words of the query come first, where rare words and words in the name count more,
then the best by BM25.
Chunks from a file named in the query, like bbb.c, come before all others.
A non-empty scope only keeps chunks whose path starts with it.
*/
func Search(db *sql.DB, query, scope string, topK int) ([]SearchResult, error) {
	words := queryWords(query)
	if len(words) == 0 {
		return nil, ErrNoWords
	}
	file := fileRe.FindString(query)
	weights, err := weighWords(db, words)
	if err != nil {
		return nil, err
	}

	rows, err := db.Query(`
		SELECT c.content, c.path, c.kind, c.name, COALESCE(c.signature, ''), c.start_line, c.end_line, f.rank
		FROM fts_chunks f
		JOIN chunks c ON f.rowid = c.id
		WHERE fts_chunks MATCH ? AND (? = '' OR substr(c.path, 1, length(?)) = ?)
		ORDER BY f.rank
		LIMIT ?`, ftsQuery(words), scope, scope, scope, max(topK, candidates))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var res SearchResult
		if err := rows.Scan(&res.Content, &res.Path, &res.Kind, &res.Name, &res.Signature, &res.StartLine, &res.EndLine, &res.Rank); err != nil {
			return nil, err
		}
		res.Words = countWords(words, weights, &res)
		results = append(results, res)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	inFile := func(r SearchResult) bool { return file != "" && strings.Contains(r.Path, file) }
	sort.SliceStable(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if inFile(a) != inFile(b) {
			return inFile(a)
		}
		if a.Words != b.Words {
			return a.Words > b.Words
		}
		return a.Rank < b.Rank
	})

	if len(results) > topK {
		results = results[:topK]
	}
	return results, nil
}

// Every chunk of the file at path, or of every file under it, in the order they are in the files
func Outline(db *sql.DB, path string) ([]SearchResult, error) {
	prefix := strings.TrimSuffix(path, "/") + "/"
	rows, err := db.Query(`
		SELECT path, kind, name, COALESCE(signature, ''), start_line, end_line
		FROM chunks
		WHERE path = ? OR substr(path, 1, length(?)) = ?
		ORDER BY path, start_line`, path, prefix, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var r SearchResult
		if err := rows.Scan(&r.Path, &r.Kind, &r.Name, &r.Signature, &r.StartLine, &r.EndLine); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}
