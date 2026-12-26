package memory

import (
	"database/sql"
	"regexp"
	"strings"
)

type SearchResult struct {
	Chunk
	Path string
}

var wordRe = regexp.MustCompile(`[A-Za-z0-9_]+`)
var fileRe = regexp.MustCompile(`([a-zA-Z0-9_-]+\.[a-z]+)`)

/*
Quotes every word so that dots, quotes and other FTS5 syntax in a query can't break it.
The trigram tokenizer can't match words shorter than 3 characters, so they are left out.
*/
func ftsQuery(query string) string {
	var words []string
	for _, w := range wordRe.FindAllString(query, -1) {
		if len(w) >= 3 {
			words = append(words, `"`+w+`"`)
		}
	}
	return strings.Join(words, " OR ")
}

/*
Searches the chunks by keyword with FTS5, best match first by BM25.
Chunks from a file named in the query, like bbb.c, come first.
A non-empty scope only keeps chunks whose path starts with it.
*/
func Search(db *sql.DB, query, scope string, topK int) ([]SearchResult, error) {
	match := ftsQuery(query)
	if match == "" {
		return nil, nil
	}
	file := fileRe.FindString(query)

	rows, err := db.Query(`
		SELECT c.content, c.path, c.kind, c.start_line, c.end_line
		FROM fts_chunks f
		JOIN chunks c ON f.rowid = c.id
		WHERE fts_chunks MATCH ? AND (? = '' OR substr(c.path, 1, length(?)) = ?)
		ORDER BY (? != '' AND instr(c.path, ?) > 0) DESC, f.rank
		LIMIT ?`, match, scope, scope, scope, file, file, topK)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var res SearchResult
		if err := rows.Scan(&res.Content, &res.Path, &res.Kind, &res.StartLine, &res.EndLine); err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	return results, rows.Err()
}
