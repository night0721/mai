package memory

import (
	"database/sql"
	"fmt"

	_ "github.com/mattn/go-sqlite3"
)

const Schema = `
-- Metadata storage
CREATE TABLE IF NOT EXISTS chunks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    path TEXT,
    kind TEXT,
    start_line INTEGER,
    end_line INTEGER,
    content TEXT
);

-- trigram matches any part of a word, so "battery" finds getBattery
CREATE VIRTUAL TABLE IF NOT EXISTS fts_chunks USING fts5(
    content,
    path UNINDEXED,
    content='chunks',
    content_rowid='id',
    tokenize='trigram'
);

CREATE TRIGGER IF NOT EXISTS chunks_ai AFTER INSERT ON chunks BEGIN
  INSERT INTO fts_chunks(rowid, content, path) VALUES (new.id, new.content, new.path);
END;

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
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return nil, err
	}

	if _, err := db.Exec(Schema); err != nil {
		return nil, err
	}
	return db, nil
}

func SaveChunk(db *sql.DB, path string, c Chunk) error {
	_, err := db.Exec("INSERT INTO chunks (path, kind, start_line, end_line, content) VALUES (?, ?, ?, ?, ?)",
		path, c.Kind, c.StartLine, c.EndLine, c.Content)
	return err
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
