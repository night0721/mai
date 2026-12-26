package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mai/memory"
)

// Longest a chunk gets in a result; the agent can read the file for the rest
const maxLines = 80

// Longest an outline of a folder gets; a smaller folder or one file has the rest
const maxOutline = 400

type OutlineArgs struct {
	Path string `json:"path" jsonschema:"A file, or a folder like the absolute path of a project"`
}

/*
Lists the chunks of a file with their lines, or of every file in a folder without its top-level code.
A file or folder that isn't indexed yet is indexed first, and a folder stays indexed for searches.
*/
func outline(db *sql.DB, args OutlineArgs) (string, error) {
	if strings.TrimSpace(args.Path) == "" {
		return "", fmt.Errorf("path is empty")
	}
	path, err := filepath.Abs(args.Path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}

	if err := memory.Refresh(db); err != nil {
		return "", err
	}
	if info.IsDir() {
		if !memory.UnderRoot(db, path) {
			memory.IndexRecursive(db, path)
			if err := memory.AddRoot(db, path); err != nil {
				return "", err
			}
		}
	} else {
		if !memory.Supported(path) {
			return "", fmt.Errorf("mai can't split %s files into functions", filepath.Ext(path))
		}
		memory.IndexIfChanged(db, path)
	}

	chunks, err := memory.Outline(db, path)
	if err != nil {
		return "", err
	}
	if len(chunks) == 0 {
		return "No functions or types in " + path, nil
	}

	var b strings.Builder
	if !info.IsDir() {
		fmt.Fprintf(&b, "%s\n", path)
		for _, c := range chunks {
			if c.Kind == "top_level" {
				fmt.Fprintf(&b, "%d-%d top-level code: %s\n", c.StartLine, c.EndLine, c.Signature)
			} else {
				fmt.Fprintf(&b, "%d-%d %s\n", c.StartLine, c.EndLine, c.Signature)
			}
		}
		return b.String(), nil
	}

	lines, file := 0, ""
	for i, c := range chunks {
		if c.Kind == "top_level" {
			continue
		}
		if lines >= maxOutline {
			fmt.Fprintf(&b, "… and %d more. Outline a smaller folder or one file for the rest\n", len(chunks)-i)
			break
		}
		if c.Path != file {
			file = c.Path
			fmt.Fprintf(&b, "%s\n", strings.TrimPrefix(file, path+"/"))
		}
		fmt.Fprintf(&b, "  %d-%d %s\n", c.StartLine, c.EndLine, c.Signature)
		lines++
	}
	return path + "\n" + b.String(), nil
}

type SearchArgs struct {
	Query string `json:"query" jsonschema:"Words likely to be in the code, like names of functions, types, variables or files. Any of them can match, and more matches rank higher"`
	Path  string `json:"path,omitempty" jsonschema:"Only search code under this directory, like the absolute path of one project. Leave it out to search every project"`
	Limit int    `json:"limit,omitempty" jsonschema:"How many results to return, 10 by default"`
	Full  bool   `json:"full,omitempty" jsonschema:"Give the code of every result, not only of the best 3"`
}

// How many of the best results come with their code; the others are one line each
const codeResults = 3

/*
Writes the best codeResults results with their code, or all of them when full,
and the others as `path:start-end signature`, for the agent to read if it needs them.
*/
func formatResults(results []memory.SearchResult, full bool) string {
	if len(results) == 0 {
		return "No results. The code may not be indexed yet: run `mai index <path>` on it."
	}

	var b strings.Builder
	for i, r := range results {
		if !full && i >= codeResults {
			if i == codeResults {
				b.WriteString("More results, read their lines if you need the code:\n")
			}
			if r.Kind == "top_level" {
				fmt.Fprintf(&b, "%s:%d-%d top-level code: %s\n", r.Path, r.StartLine, r.EndLine, r.Signature)
			} else {
				fmt.Fprintf(&b, "%s:%d-%d %s\n", r.Path, r.StartLine, r.EndLine, r.Signature)
			}
			continue
		}
		lines := strings.Split(r.Content, "\n")
		fmt.Fprintf(&b, "--- %s:%d-%d %s", r.Path, r.StartLine, r.EndLine, r.Kind)
		if r.Name != "" {
			fmt.Fprintf(&b, " %s", r.Name)
		}
		b.WriteString(" ---\n")
		if len(lines) > maxLines {
			b.WriteString(strings.Join(lines[:maxLines], "\n"))
			fmt.Fprintf(&b, "\n… %d more lines\n\n", len(lines)-maxLines)
		} else {
			b.WriteString(r.Content)
			b.WriteString("\n\n")
		}
	}
	return b.String()
}

func search(db *sql.DB, args SearchArgs) (string, error) {
	if strings.TrimSpace(args.Query) == "" {
		return "", fmt.Errorf("query is empty")
	}

	limit := args.Limit
	if limit <= 0 {
		limit = 10
	}

	scope := ""
	if args.Path != "" {
		abs, err := filepath.Abs(args.Path)
		if err != nil {
			return "", err
		}
		scope = strings.TrimSuffix(abs, "/") + "/"
	}

	if err := memory.Refresh(db); err != nil {
		return "", err
	}
	results, err := memory.Search(db, args.Query, scope, limit)
	if err != nil {
		return "", err
	}
	return formatResults(results, args.Full), nil
}

/*
Tells the agent what mai is for and which projects the user has, so it knows what to search
without being asked. Agents like Claude Code put this in their system prompt.
*/
func instructions(db *sql.DB) string {
	var b strings.Builder
	b.WriteString("mai searches and outlines the user's own code in all of their projects below, not only the one you are in. " +
		"Use search when they mention another project or something they wrote before, or to see how they already did something. " +
		"Use outline to see the functions of a file or project with their lines, instead of reading it whole.\n")

	projects, err := memory.Projects(db)
	if err != nil || len(projects) == 0 {
		b.WriteString("\nNo projects are indexed yet: the user can index them with `mai index <path>`.\n")
		return b.String()
	}
	home, _ := os.UserHomeDir()
	b.WriteString("\nTheir projects:\n")
	for _, p := range projects {
		path := p.Path
		if rel, ok := strings.CutPrefix(path, home+"/"); ok && home != "" {
			path = "~/" + rel
		}
		fmt.Fprintf(&b, "- %s", path)
		if len(p.Languages) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(p.Languages, ", "))
		}
		if p.About != "" {
			fmt.Fprintf(&b, ": %s", p.About)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func Serve(db *sql.DB) error {
	// Up to date before listing the projects
	memory.Refresh(db)
	server := mcp.NewServer(&mcp.Implementation{Name: "mai", Version: version}, &mcp.ServerOptions{Instructions: instructions(db)})

	mcp.AddTool(server, &mcp.Tool{
		Name: "search",
		Description: "Search the user's own code across all of their indexed projects, not only the current one. " +
			"Use it to find how they already solved something in another repo, where they wrote a function before, " +
			"or to compare their implementations. Returns the best 3 functions and types whole, with the comments above them, " +
			"and the others as path:start-end lines with their signature, to read if you need them. " +
			"It is a keyword search that also matches inside identifiers (\"battery\" finds getBattery and bat_read_battery), " +
			"so search for words the code would contain, not a question. Words shorter than 3 characters are ignored. " +
			"Matches in function and type names rank highest, then in the path, so a project or file name narrows it down.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args SearchArgs) (*mcp.CallToolResult, any, error) {
		out, err := search(db, args)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "outline",
		Description: "List every function, method, type and block of top-level code in a file, as `start-end signature` lines, " +
			"or in every file of a folder like a project. Much smaller than reading the file: use it to find your way in a file " +
			"or project before reading only the lines you need. Works in any project, also the one you are in, " +
			"for C, Go, Python, JavaScript, TypeScript, Java, Kotlin, Rust, Lua and shell.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args OutlineArgs) (*mcp.CallToolResult, any, error) {
		out, err := outline(db, args)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil, nil
	})

	return server.Run(context.Background(), &mcp.StdioTransport{})
}
