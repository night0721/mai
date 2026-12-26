package main

import (
	"database/sql"
	"log"
	"os"
	"path/filepath"

	"mai/memory"

	"github.com/fsnotify/fsnotify"
)

func StartWatcher(db *sql.DB, projectRoot string) {
	watcher, _ := fsnotify.NewWatcher()
	defer watcher.Close()

	println("%s\n", projectRoot)
	filepath.Walk(projectRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil || !info.IsDir() {
			return err
		}
		if memory.IgnoredDirs[info.Name()] {
			return filepath.SkipDir
		}
		return watcher.Add(path)
	})

	log.Printf("Mai is watching for changes in: %s", projectRoot)

	for {
		select {
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			// Only re-index code files
			if !memory.Supported(event.Name) || memory.Ignored(event.Name) {
				break
			}
			// Many editors save by writing a new file and renaming it over the old one
			if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) {
				log.Printf("File modified: %s. Re-indexing...", event.Name)
				memory.IndexFile(db, event.Name)
			} else if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
				log.Printf("File removed: %s. Forgetting it...", event.Name)
				memory.RemoveFile(db, event.Name)
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			log.Println("Watcher error:", err)
		}
	}
}
