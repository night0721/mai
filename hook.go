package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mai/memory"
)

// The parts of what Claude Code sends a PostToolUse hook on stdin that mai needs
type hookInput struct {
	SessionID string `json:"session_id"`
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		FilePath  string `json:"file_path"`
		NewString string `json:"new_string"`
		Edits     []struct {
			NewString string `json:"new_string"`
		} `json:"edits"`
	} `json:"tool_input"`
}

/*
The first and last line of where text is in code. Nothing when it is in more than one place,
like a line "return 0;", as it can't tell which of them was edited.
*/
func linesOf(code, text string) [][2]int {
	if strings.TrimSpace(text) == "" || strings.Count(code, text) != 1 {
		return nil
	}
	first := strings.Count(code[:strings.Index(code, text)], "\n") + 1
	return [][2]int{{first, first + strings.Count(text, "\n")}}
}

/*
Runs after Claude Code writes or edits a file: finds the functions it touched that look like code
in the user's other projects, and tells Claude about them, each once a session.
It says nothing when it finds nothing or anything goes wrong, so an edit is never held up by it.
*/
func hook(db *sql.DB, in io.Reader, out io.Writer) {
	var h hookInput
	if err := json.NewDecoder(in).Decode(&h); err != nil {
		return
	}
	path, err := filepath.Abs(h.ToolInput.FilePath)
	if err != nil || h.ToolInput.FilePath == "" || !memory.Supported(path) {
		return
	}
	memory.Out = io.Discard
	// Kept up to date when it is in an indexed folder; anywhere else, like /tmp, it is only compared
	if memory.UnderRoot(db, path) {
		memory.IndexIfChanged(db, path)
	}
	chunks, err := memory.ChunkFile(path)
	if err != nil || len(chunks) == 0 {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	code := string(data)
	var lines [][2]int
	switch h.ToolName {
	case "Write":
		lines = [][2]int{{1, strings.Count(code, "\n") + 1}}
	default:
		lines = linesOf(code, h.ToolInput.NewString)
		for _, e := range h.ToolInput.Edits {
			lines = append(lines, linesOf(code, e.NewString)...)
		}
	}
	if len(lines) == 0 {
		return
	}

	found, err := memory.SimilarTo(db, path, chunks, lines, 0.6, 3)
	if err != nil || len(found) == 0 {
		return
	}
	// A session is over long before a week is
	db.Exec("DELETE FROM told WHERE at < unixepoch() - 7*24*3600")

	var b strings.Builder
	told := 0
	for _, s := range found {
		// Once a session, else every small edit of it would say it again
		res, err := db.Exec("INSERT OR IGNORE INTO told (session, path, name) VALUES (?, ?, ?)", h.SessionID, s.Path, s.Signature)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if told == 0 {
			b.WriteString("mai: the user already has code like what you just wrote, in their other projects.\n")
		}
		told++
		fmt.Fprintf(&b, "- %s (%s:%d-%d) is like:\n", s.Signature, tilde(s.Path), s.StartLine, s.EndLine)
		for _, m := range s.Matches {
			m.FindChanged()
			fmt.Fprintf(&b, "  %s:%d-%d %s, %.0f%% alike, changed %s\n",
				tilde(m.Path), m.StartLine, m.EndLine, m.Signature, m.Alike*100, m.Changed.Format("2006-01-02"))
		}
	}
	if told == 0 {
		return
	}
	b.WriteString("Read the ones that matter. If one is better or newer, match it or tell the user; " +
		"if yours fixes something the others still have, tell the user that too. " +
		"mai tells you about each function once a session.")

	json.NewEncoder(out).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "PostToolUse",
			"additionalContext": b.String(),
		},
	})
}
