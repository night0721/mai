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
    signature TEXT,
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

-- Every file that was indexed, to tell which ones changed since
CREATE TABLE IF NOT EXISTS files (
    path TEXT PRIMARY KEY,
    mtime INTEGER,
    size INTEGER
);

-- The folders given to mai index, indexed again before each search
CREATE TABLE IF NOT EXISTS roots (
    path TEXT PRIMARY KEY
);

-- What the hook told an agent about in a session, to tell it once
CREATE TABLE IF NOT EXISTS told (
    session TEXT,
    path TEXT,
    name TEXT,
    at INTEGER DEFAULT (unixepoch()),
    PRIMARY KEY (session, path, name)
);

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

	// An index made before signatures were kept gets them by reading every file again on the next search
	var n int
	if err := db.QueryRow("SELECT count(*) FROM pragma_table_info('chunks') WHERE name = 'signature'").Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		if _, err := db.Exec("ALTER TABLE chunks ADD COLUMN signature TEXT; DELETE FROM files;"); err != nil {
			return nil, err
		}
	}
	return db, nil
}

func SaveChunk(tx *sql.Tx, path string, c Chunk) error {
	_, err := tx.Exec("INSERT INTO chunks (path, kind, name, signature, start_line, end_line, content) VALUES (?, ?, ?, ?, ?, ?, ?)",
		path, c.Kind, c.Name, c.Signature, c.StartLine, c.EndLine, c.Content)
	return err
}

// Forgets the file at path and every chunk of it
func RemoveFile(db *sql.DB, path string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM chunks WHERE path = ?", path); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM files WHERE path = ?", path); err != nil {
		return err
	}
	return tx.Commit()
}

// Forgets the files under root that are indexed but not in seen
func RemoveMissing(db *sql.DB, root string, seen map[string]bool) error {
	prefix := strings.TrimSuffix(root, "/") + "/"
	rows, err := db.Query("SELECT path FROM files WHERE substr(path, 1, length(?)) = ?", prefix, prefix)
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
		fmt.Fprintf(Out, "  -> Removing %s\n", p)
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
