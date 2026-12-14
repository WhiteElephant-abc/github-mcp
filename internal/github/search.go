package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// CodeSearchParams defines filters for GitHub code search.
type CodeSearchParams struct {
	Query    string
	Repo     string
	Language string
	Filename string
	Path     string
	Limit    int
}

// TextMatch represents a highlighted code fragment returned by GitHub text-match search.
type TextMatch struct {
	Fragment string `json:"fragment"`
}

// CodeMatch represents a single code search result item.
type CodeMatch struct {
	Path       string `json:"path"`
	HTMLURL    string `json:"html_url"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	TextMatches []TextMatch `json:"text_matches"`
}

// CodeSearchResult represents the response from SearchCode.
type CodeSearchResult struct {
	EffectiveQuery string
	TotalCount     int
	Items          []CodeMatch
	ServiceOutage  bool
}

// BuildQuery constructs the GitHub code search query string from structured filters.
func (p CodeSearchParams) BuildQuery() string {
	var parts []string
	if q := strings.TrimSpace(p.Query); q != "" {
		parts = append(parts, q)
	}
	if r := strings.TrimSpace(p.Repo); r != "" {
		parts = append(parts, "repo:"+r)
	}
	if l := strings.TrimSpace(p.Language); l != "" {
		parts = append(parts, "language:"+l)
	}
	if f := strings.TrimSpace(p.Filename); f != "" {
		parts = append(parts, "filename:"+f)
	}
	if path := strings.TrimSpace(p.Path); path != "" {
		parts = append(parts, "path:"+path)
	}
	return strings.Join(parts, " ")
}

// SearchCode searches code across GitHub with text-match fragments.
// When zero items are returned, it verifies repository existence (if scoped) and probes search health.
func (c *Client) SearchCode(ctx context.Context, params CodeSearchParams) (*CodeSearchResult, error) {
	effectiveQuery := params.BuildQuery()
	if effectiveQuery == "" {
		return nil, fmt.Errorf("搜索关键词不能为空")
	}

	limit := params.Limit
	if limit < 1 {
		limit = 10
	} else if limit > 50 {
		limit = 50
	}

	q := url.Values{}
	q.Set("q", effectiveQuery)
	q.Set("per_page", strconv.Itoa(limit))

	resp, err := c.doGET(ctx, c.apiBase+"/search/code", q, requestOpts{textMatch: true})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, c.toAPIError(resp)
	}

	var raw struct {
		TotalCount int         `json:"total_count"`
		Items      []CodeMatch `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &raw); err != nil {
		return nil, fmt.Errorf("解析代码搜索结果失败: %w", err)
	}

	res := &CodeSearchResult{
		EffectiveQuery: effectiveQuery,
		TotalCount:     raw.TotalCount,
		Items:          raw.Items,
	}

	if len(raw.Items) == 0 {
		if repo := strings.TrimSpace(params.Repo); repo != "" {
			// GitHub code search silently returns 0 items for non-existent repos.
			if _, err := c.GetRepo(ctx, repo); err != nil {
				return nil, err
			}
		}
		if !c.isCodeSearchHealthy(ctx) {
			res.ServiceOutage = true
		}
	}

	return res, nil
}

// isCodeSearchHealthy probes a guaranteed hit in github/docs to detect GitHub search outages.
func (c *Client) isCodeSearchHealthy(ctx context.Context) bool {
	q := url.Values{}
	q.Set("q", "GitHub repo:github/docs")
	q.Set("per_page", "1")

	resp, err := c.doGET(ctx, c.apiBase+"/search/code", q, requestOpts{})
	if err != nil || resp.StatusCode != http.StatusOK {
		return false
	}
	var payload struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return false
	}
	return len(payload.Items) > 0
}
