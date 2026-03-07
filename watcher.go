package main

import (
	"log"
	"path/filepath"
	"strings"
	"os"

	"mai/memory"

	"github.com/fsnotify/fsnotify"
)

func StartWatcher(dbPath string, projectRoot string) {
	watcher, _ := fsnotify.NewWatcher()
	defer watcher.Close()

	db, _ := memory.InitDB(dbPath)

	println("%s\n", projectRoot)
	filepath.Walk(projectRoot, func(path string, info os.FileInfo, err error) error {
		if info.IsDir() && !memory.IgnoredDirs[info.Name()] {
				return watcher.Add(path)
		}
		return nil
	})

	log.Printf("Mai is watching for changes in: %s", projectRoot)

	for {
		select {
		case event, ok := <-watcher.Events:
			if !ok { return }
			if event.Has(fsnotify.Write) {
				ext := filepath.Ext(event.Name)
				// Only re-index code files
				if memory.CodeExtensions[strings.ToLower(ext)] {
					log.Printf("File modified: %s. Re-indexing...", event.Name)
					memory.IndexFile(db, event.Name)
				}
			}
		case err, ok := <-watcher.Errors:
			if !ok { return }
			log.Println("Watcher error:", err)
		}
	}
}
