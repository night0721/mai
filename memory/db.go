package memory

import (
	"database/sql"
	"fmt"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

const Schema = `
-- Metadata storage
CREATE TABLE IF NOT EXISTS chunks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    path TEXT,
    kind TEXT,
    name TEXT,
    start_line INTEGER,
    end_line INTEGER,
    content TEXT
);

CREATE INDEX IF NOT EXISTS chunks_path ON chunks(path);

-- trigram matches any part of a word, so "battery" finds getBattery
CREATE VIRTUAL TABLE IF NOT EXISTS fts_chunks USING fts5(
    name,
    path,
    content,
    content='chunks',
    content_rowid='id',
    tokenize='trigram'
);

CREATE TRIGGER IF NOT EXISTS chunks_ai AFTER INSERT ON chunks BEGIN
  INSERT INTO fts_chunks(rowid, name, path, content) VALUES (new.id, new.name, new.path, new.content);
END;

CREATE TRIGGER IF NOT EXISTS chunks_ad AFTER DELETE ON chunks BEGIN
  INSERT INTO fts_chunks(fts_chunks, rowid, name, path, content) VALUES ('delete', old.id, old.name, old.path, old.content);
END;

-- A match in a name counts 10 times one in the code, and one in the path 3 times
INSERT INTO fts_chunks(fts_chunks, rank) VALUES ('rank', 'bm25(10.0, 3.0, 1.0)');

CREATE TABLE IF NOT EXISTS conversations(
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
	query TEXT,
	response TEXT,
	tags TEXT
);

CREATE TABLE IF NOT EXISTS edits(
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
	file TEXT,
	diff TEXT,
	accepted BOOLEAN
);

CREATE TABLE IF NOT EXISTS preferences(
	key TEXT PRIMARY KEY,
	value TEXT
);
`

func InitDB(dbPath string) (*sql.DB, error) {
	// WAL and a busy timeout let `mai serve` read while `mai watch` writes
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?_busy_timeout=5000&_journal_mode=WAL")
	if err != nil {
		return nil, err
	}

	if _, err := db.Exec(Schema); err != nil {
		return nil, err
	}
	return db, nil
}

func SaveChunk(tx *sql.Tx, path string, c Chunk) error {
	_, err := tx.Exec("INSERT INTO chunks (path, kind, name, start_line, end_line, content) VALUES (?, ?, ?, ?, ?, ?)",
		path, c.Kind, c.Name, c.StartLine, c.EndLine, c.Content)
	return err
}

// Forgets every chunk of the file at path
func RemoveFile(db *sql.DB, path string) error {
	_, err := db.Exec("DELETE FROM chunks WHERE path = ?", path)
	return err
}

// Forgets the files under root that are indexed but not in seen
func RemoveMissing(db *sql.DB, root string, seen map[string]bool) error {
	prefix := strings.TrimSuffix(root, "/") + "/"
	rows, err := db.Query("SELECT DISTINCT path FROM chunks WHERE substr(path, 1, length(?)) = ?", prefix, prefix)
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err == nil && !seen[p] {
			gone = append(gone, p)
		}
	}
	rows.Close()

	for _, p := range gone {
		fmt.Printf("  -> Removing %s\n", p)
		if err := RemoveFile(db, p); err != nil {
			return err
		}
	}
	return nil
}

func CheckSync(db *sql.DB) error {
	var chunksCount, ftsCount int

	db.QueryRow("SELECT count(*) FROM chunks").Scan(&chunksCount)
	db.QueryRow("SELECT count(*) FROM fts_chunks").Scan(&ftsCount)

	fmt.Printf("--- Mai System Status ---\n")
	fmt.Printf("Source Chunks: %d\n", chunksCount)
	fmt.Printf("FTS5 Index:   %d\n", ftsCount)

	if chunksCount != ftsCount {
		fmt.Println("\nWARNING: Indices are out of sync!")
		fmt.Println("Run './mai index .' to repair.")
		return fmt.Errorf("out of sync")
	}

	fmt.Println("✅ All systems nominal.")
	return nil
}
