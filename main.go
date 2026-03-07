package main

import (
	"fmt"
	"os"

	"mai/memory"
)


func main() {
	if len(os.Args) < 3 {
		fmt.Println("Usage: ./mai <ingest|search> <path|query>")
		return
	}

	db, err := memory.InitDB("mai.db")
	if err != nil {
		fmt.Printf("DB Error: %v\n", err)
		return
	}
	defer db.Close()

	mode := os.Args[1]
	target := os.Args[2]

	switch mode {
	case "index":
		info, err := os.Stat(target)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			return
		}

		if info.IsDir() {
			fmt.Printf("Ingesting directory: %s\n", target)
			memory.IndexRecursive(db, target)
		} else {
			memory.IndexFile(db, target)
		}

	case "search":
		memory.CheckSync(db)
		results, err := memory.HybridSearch(db, target, 20)
		if err != nil {
			fmt.Printf("Search error: %v\n", err)
			return
		}

		fmt.Println("Thinking...")
		answer, err := AskMai(target, results)
		if err != nil {
			fmt.Printf("Reasoning error: %v\n", err)
			for _, r := range results {
				fmt.Printf("\n[From %s] (Dist: %.4f)\n%s\n", r.Path, r.Distance, r.Content)
			}
			return
		}

		fmt.Printf("\n--- Mai's Analysis ---\n%s\n", answer)
	case "watch":
		StartWatcher("mai.db", target)
	case "status":
		memory.CheckSync(db)
	}

}
