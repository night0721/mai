package memory

import (
    "database/sql"
	"fmt"

    _ "github.com/mattn/go-sqlite3"
    sqlite_vec "github.com/asg017/sqlite-vec-go-bindings/cgo"
)

const Schema = `
-- Metadata storage
CREATE TABLE IF NOT EXISTS chunks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    path TEXT,
    kind TEXT,
    content TEXT
);

-- Vector index (nomic-embed-text uses 768 dimensions)
CREATE VIRTUAL TABLE IF NOT EXISTS vec_chunks USING vec0(
    chunk_id INTEGER PRIMARY KEY,
    embedding float[768] distance_metric=cosine
);

CREATE VIRTUAL TABLE IF NOT EXISTS fts_chunks USING fts5(
    content,
    path UNINDEXED,
	content='chunks',
    content_rowid='id'
);

CREATE TRIGGER IF NOT EXISTS chunks_ai AFTER INSERT ON chunks BEGIN
  INSERT INTO fts_chunks(rowid, content, path) VALUES (new.id, new.content, new.path);
END;
`
func InitDB(dbPath string) (*sql.DB, error) {
    sqlite_vec.Auto()

    db, err := sql.Open("sqlite3", dbPath)
    if err != nil {
        return nil, err
    }

    if _, err := db.Exec(Schema); err != nil {
        return nil, err
    }
    return db, nil
}

func SaveChunk(db *sql.DB, path, kind, content string, embedding []float32) error {
    res, err := db.Exec("INSERT INTO chunks (path, kind, content) VALUES (?, ?, ?)", path, kind, content)
    if err != nil {
        return err
    }
    
    id, _ := res.LastInsertId()

    // sqlite-vec expects a BLOB, bindings handle serialization
    // nomic-embed-text gives float64, but sqlite-vec prefers float32 for speed
    vecBlob, _ := sqlite_vec.SerializeFloat32(embedding)
    
    _, err = db.Exec("INSERT INTO vec_chunks(chunk_id, embedding) VALUES (?, ?)", id, vecBlob)
    return err
}

func CheckSync(db *sql.DB) error {
	var chunksCount, vecCount, ftsCount int

	db.QueryRow("SELECT count(*) FROM chunks").Scan(&chunksCount)
	db.QueryRow("SELECT count(*) FROM vec_chunks").Scan(&vecCount)
	db.QueryRow("SELECT count(*) FROM fts_chunks").Scan(&ftsCount)

	fmt.Printf("--- Mai System Status ---\n")
	fmt.Printf("Source Chunks: %d\n", chunksCount)
	fmt.Printf("Vector Index: %d\n", vecCount)
	fmt.Printf("FTS5 Index:   %d\n", ftsCount)

	if chunksCount != vecCount || chunksCount != ftsCount {
		fmt.Println("\nWARNING: Indices are out of sync!")
		fmt.Println("Run './mai index .' to repair.")
		return fmt.Errorf("out of sync")
	}

	fmt.Println("✅ All systems nominal.")
	return nil
}
