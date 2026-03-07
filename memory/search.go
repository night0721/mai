package memory

import (
	"database/sql"
	"fmt"
	"sort"
	"regexp"
	"strings"

	sqlite_vec "github.com/asg017/sqlite-vec-go-bindings/cgo"
)

type SearchResult struct {
	Content  string
	Path     string
	Distance float64
	Score    float64
}

/*
Searches the memory database using a hybrid approach that combines vector similarity and keyword matching.
1. Vector Search: Retrieves candidates based on cosine similarity of embeddings.
2. Keyword Search: Retrieves candidates based on exact keyword matches using FTS5.
3. Reciprocal Rank Fusion (RRF): Combines the two sets of results into a single ranked list.
*/

func SearchMemory(db *sql.DB, queryText string, topK int) ([]SearchResult, error) {
	queryVec, err := GetEmbedding(queryText)
	if err != nil {
		return nil, fmt.Errorf("embedding failed: %w", err)
	}

	// Convert float64 to float32
	vec32 := make([]float32, len(queryVec))
	for i, v := range queryVec {
		vec32[i] = float32(v)
	}

	queryBlob, err := sqlite_vec.SerializeFloat32(vec32)
	if err != nil {
		return nil, err
	}

	rows, err := db.Query(`
		SELECT 
			c.content, 
			c.path, 
			v.distance 
		FROM vec_chunks v
		JOIN chunks c ON v.chunk_id = c.id
		WHERE v.embedding MATCH ? AND k = ?
		ORDER BY v.distance ASC`, 
		queryBlob, topK)
	
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var res SearchResult
		if err := rows.Scan(&res.Content, &res.Path, &res.Distance); err != nil {
			return nil, err
		}
		results = append(results, res)
	}

	return results, nil
}

func HybridSearch(db *sql.DB, query string, topK int) ([]SearchResult, error) {
	re := regexp.MustCompile(`([a-zA-Z0-9_-]+\.[a-z]+)`)
    pathMatch := re.FindString(query)
	vecResults, err := SearchMemory(db, query, topK*10)

	if err != nil {
		return nil, err
	}

	rows, err := db.Query(`
		SELECT c.content, c.path
		FROM fts_chunks f
		JOIN chunks c ON f.rowid = c.id
		WHERE fts_chunks MATCH ? 
		LIMIT ?`, query, topK*2)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ftsResults []SearchResult
	for rows.Next() {
		var res SearchResult
		if err := rows.Scan(&res.Content, &res.Path); err != nil {
			continue
		}
		ftsResults = append(ftsResults, res)
	}

	// Reciprocal Rank Fusion (RRF)
	// k=60 "smoothing" constant
	k := 60.0
	scores := make(map[string]*SearchResult)
	
	applyBoost := func(res *SearchResult, rank int) float64 {
        score := 1.0 / (k + float64(rank+1))
        if pathMatch != "" && strings.Contains(res.Path, pathMatch) {
            score *= 10.0 
        }
        return score
    }

    for i, res := range vecResults {
        if _, ok := scores[res.Content]; !ok {
            scores[res.Content] = &res
        }
        scores[res.Content].Score += applyBoost(scores[res.Content], i)
    }

    for i, res := range ftsResults {
        if _, ok := scores[res.Content]; !ok {
            scores[res.Content] = &res
        }
        scores[res.Content].Score += applyBoost(scores[res.Content], i)
    }

	var fused []SearchResult
	for _, res := range scores {
		fused = append(fused, *res)
	}

	sort.Slice(fused, func(i, j int) bool {
		return fused[i].Score > fused[j].Score
	})

	fmt.Printf("\n--- Debug: Fused Top %d ---\n", topK)
	limit := len(fused)
	if limit > 5 { limit = 5 }
	for i := 0; i < limit; i++ {
		fmt.Printf("[Score: %.4f] [%s]\n", fused[i].Score, fused[i].Path)
	}
	if len(fused) > topK {
		return fused[:topK], nil
	}

	return fused, nil
}
