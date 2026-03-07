package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"mai/memory"
)

type AskRequest struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`
	Stream bool   `json:"stream"`
}

type AskResponse struct {
	Response string `json:"response"`
}

type RerankRequest struct {
	Model    string   `json:"model"`
	Query    string   `json:"query"`
	Documents []string `json:"documents"`
}

type RerankResponse struct {
	Results []struct {
		Index int     `json:"index"`
		Score float64 `json:"relevance_score"`
	} `json:"results"`
}

/*
Instructions:
Show actual code snippets from the relevant files
Identify which project each code comes from
Explain what the code does and why it's written that way
Point out differences between similar implementations across projects
Suggest which approach is better for the user's needs
If multiple files handle the same thing, compare them
*/
func AskMai(query string, results []memory.SearchResult) (string, error) {
	contextStr := `
	You are Mai, a local 400IQ senior systems engineer and an assistant helping analyze code repositories, helping someone to build their own tools by learning from existing codebases. Use the following code snippets to answer the user query.
1. Always check the FILE EXTENSION of the provided context. 
2. If the file is .c, use C logic. If .go, use Go logic. 
3. NEVER assume a project's language based on its name. 
4. If a user says "Project X", search for folders named "X" first.
	\n\n`
	for _, res := range results {
		contextStr += fmt.Sprintf("--- File: %s ---\n%s\n\n", res.Path, res.Content)
	}

	fullPrompt := fmt.Sprintf("%s\nUser Question: %s\n\nAssistant Response:", contextStr, query)

	reqBody := AskRequest{
		Model:  "gpt-oss:20b",
		Prompt: fullPrompt,
		Stream: false,
	}

	jsonData, _ := json.Marshal(reqBody)
	resp, err := http.Post("http://localhost:11434/api/generate", "application/json", bytes.NewBuffer(jsonData))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var res AskResponse
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", err
	}

	return res.Response, nil
}

func Rerank(query string, results []memory.SearchResult) []memory.SearchResult {
	if len(results) == 0 { return results }

	docs := make([]string, len(results))
	for i, r := range results {
		docs[i] = r.Content
	}

	reqBody, _ := json.Marshal(RerankRequest{
		Model:     "xitao/bge-reranker-v2-m3",
		Query:     query,
		Documents: docs,
	})

	resp, err := http.Post("http://localhost:11434/api/rerank", "application/json", bytes.NewBuffer(reqBody))
	if err != nil { return results }
	defer resp.Body.Close()

	var reranked RerankResponse
	json.NewDecoder(resp.Body).Decode(&reranked)

	// Sort results based on the new relevance scores
	sort.Slice(reranked.Results, func(i, j int) bool {
		return reranked.Results[i].Score > reranked.Results[j].Score
	})

	var final []memory.SearchResult
	for _, res := range reranked.Results {
		final = append(final, results[res.Index])
	}

	return final
}
