package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"mai/memory"
)

const version = "0.1.0"

func usage() {
	fmt.Fprintln(os.Stderr, `Usage: mai index <path>
       mai watch <path>
       mai search <query>
       mai outline <path>
       mai dupes [path]
       mai status
       mai projects
       mai serve
       mai hook`)
	os.Exit(1)
}

// $MAI_DB, or $XDG_DATA_HOME/mai/mai.db, so every project shares one index wherever mai runs
func dbPath() (string, error) {
	if p := os.Getenv("MAI_DB"); p != "" {
		return p, nil
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		data = filepath.Join(home, ".local", "share")
	}
	dir := filepath.Join(data, "mai")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	return filepath.Join(dir, "mai.db"), nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	mode := os.Args[1]
	target := ""
	switch mode {
	case "index", "watch", "search", "outline":
		if len(os.Args) < 3 {
			usage()
		}
		target = os.Args[2]
	case "dupes":
		if len(os.Args) > 2 {
			target = os.Args[2]
		}
	case "status", "serve", "projects", "hook":
	default:
		usage()
	}

	path, err := dbPath()
	// A hook that fails would show an error for every edit, so it says nothing instead
	if mode == "hook" {
		if db, err := memory.InitDB(path); err == nil {
			hook(db, os.Stdin, os.Stdout)
			db.Close()
		}
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "DB Error: %v\n", err)
		os.Exit(1)
	}
	db, err := memory.InitDB(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "DB Error: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()

	// Store absolute paths, so results point at the file from any directory
	if mode == "index" || mode == "watch" {
		if target, err = filepath.Abs(target); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	}

	switch mode {
	case "index":
		info, err := os.Stat(target)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			return
		}

		if info.IsDir() {
			fmt.Printf("Indexing directory: %s\n", target)
			memory.IndexRecursive(db, target)
			if err := memory.AddRoot(db, target); err != nil {
				fmt.Printf("Error: %v\n", err)
			}
		} else {
			memory.IndexFile(db, target)
		}
	case "search":
		memory.Out = io.Discard
		out, err := search(db, SearchArgs{Query: target})
		if err != nil {
			fmt.Printf("Search error: %v\n", err)
			return
		}
		fmt.Print(out)
	case "outline":
		memory.Out = io.Discard
		out, err := outline(db, OutlineArgs{Path: target})
		if err != nil {
			fmt.Printf("Outline error: %v\n", err)
			return
		}
		fmt.Print(out)
	case "dupes":
		memory.Out = io.Discard
		out, err := dupes(db, DupesArgs{Path: target, Limit: 50})
		if err != nil {
			fmt.Printf("Dupes error: %v\n", err)
			return
		}
		fmt.Print(out)
	case "watch":
		StartWatcher(db, target)
	case "status":
		memory.CheckSync(db)
	case "projects":
		memory.Out = io.Discard
		memory.Refresh(db)
		fmt.Print(instructions(db))
	case "serve":
		// stdout is for the protocol
		memory.Out = os.Stderr
		if err := Serve(db); err != nil {
			fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
			os.Exit(1)
		}
	}
}
