package main

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mai/memory"
)

// Longest a chunk gets in a result; the agent can read the file for the rest
const maxLines = 80

type SearchArgs struct {
	Query string `json:"query" jsonschema:"Words likely to be in the code, like names of functions, types, variables or files. Any of them can match, and more matches rank higher"`
	Path  string `json:"path,omitempty" jsonschema:"Only search code under this directory, like the absolute path of one project. Leave it out to search every project"`
	Limit int    `json:"limit,omitempty" jsonschema:"How many results to return, 10 by default"`
}

func formatResults(results []memory.SearchResult) string {
	if len(results) == 0 {
		return "No results. The code may not be indexed yet: run `mai index <path>` on it."
	}

	var b strings.Builder
	for _, r := range results {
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
	return formatResults(results), nil
}

func Serve(db *sql.DB) error {
	server := mcp.NewServer(&mcp.Implementation{Name: "mai", Version: version}, nil)

	mcp.AddTool(server, &mcp.Tool{
		Name: "search",
		Description: "Search the user's own code across all of their indexed projects, not only the current one. " +
			"Use it to find how they already solved something in another repo, where they wrote a function before, " +
			"or to compare their implementations. Returns whole functions and types, with the comments above them, as path:start-end lines. " +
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

	return server.Run(context.Background(), &mcp.StdioTransport{})
}
