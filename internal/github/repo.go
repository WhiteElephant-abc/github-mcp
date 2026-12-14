package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// RepoSummary holds compact repository information returned in search results and suggestions.
type RepoSummary struct {
	FullName    string `json:"full_name"`
	HTMLURL     string `json:"html_url"`
	Description string `json:"description"`
	Language    string `json:"language"`
	Stars       int    `json:"stargazers_count"`
	Archived    bool   `json:"archived"`
}

// RepoInfo holds full repository metadata from /repos/{owner}/{repo}.
type RepoInfo struct {
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	Stars         int    `json:"stargazers_count"`
	Language      string `json:"language"`
	Archived      bool   `json:"archived"`
	HTMLURL       string `json:"html_url"`
	Description   string `json:"description"`
	Fork          bool   `json:"fork"`
	Parent        *struct {
		FullName string `json:"full_name"`
	} `json:"parent"`
	CreatedAt string `json:"created_at"`
	PushedAt  string `json:"pushed_at"`
	UpdatedAt string `json:"updated_at"`
}

// RepoSearchResult represents the result of searching repositories.
type RepoSearchResult struct {
	TotalCount int           `json:"total_count"`
	Items      []RepoSummary `json:"items"`
}

var githubLinkRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])github\.com/([A-Za-z0-9_.-]+)(?:/([A-Za-z0-9_.-]+))?`)

var reservedGitHubPaths = map[string]struct{}{
	"orgs": {}, "users": {}, "topics": {}, "sponsors": {},
	"marketplace": {}, "login": {}, "settings": {},
}

// GetRepo retrieves repository metadata. On 404 it returns *RepoNotFoundError with similar suggestions.
func (c *Client) GetRepo(ctx context.Context, repo string) (*RepoInfo, error) {
	owner, name, err := ValidateRepo(repo)
	if err != nil {
		return nil, err
	}
	canonical := owner + "/" + name
	key := strings.ToLower(canonical)

	if cached, ok := c.repoCache.Get(key); ok {
		return cached, nil
	}

	resp, err := c.doGET(ctx, fmt.Sprintf("%s/repos/%s/%s", c.apiBase, url.PathEscape(owner), url.PathEscape(name)), nil, requestOpts{})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		suggestions := c.SuggestRepos(ctx, canonical, 3)
		return nil, &RepoNotFoundError{Repo: canonical, Suggestions: suggestions}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, c.toAPIError(resp)
	}

	var info RepoInfo
	if err := json.Unmarshal(resp.Body, &info); err != nil {
		return nil, fmt.Errorf("解析仓库元数据失败: %w", err)
	}
	c.repoCache.Set(key, &info)
	return &info, nil
}

// SearchRepos searches GitHub repositories matching query.
func (c *Client) SearchRepos(ctx context.Context, query string, limit int) (*RepoSearchResult, error) {
	if limit < 1 {
		limit = 5
	} else if limit > 50 {
		limit = 50
	}
	q := url.Values{}
	q.Set("q", query)
	q.Set("per_page", strconv.Itoa(limit))

	resp, err := c.doGET(ctx, c.apiBase+"/search/repositories", q, requestOpts{})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, c.toAPIError(resp)
	}

	var result RepoSearchResult
	if err := json.Unmarshal(resp.Body, &result); err != nil {
		return nil, fmt.Errorf("解析仓库搜索结果失败: %w", err)
	}
	return &result, nil
}

// SuggestRepos finds up to limit similar repositories based on the trailing name segment.
func (c *Client) SuggestRepos(ctx context.Context, repo string, limit int) []RepoSummary {
	parts := strings.Split(strings.TrimSpace(repo), "/")
	name := parts[len(parts)-1]
	if name == "" {
		return nil
	}
	res, err := c.SearchRepos(ctx, name, limit)
	if err != nil {
		c.logger.Debug("repository suggestion lookup failed", "repo", repo, "error", err)
		return nil
	}
	if len(res.Items) > limit {
		return res.Items[:limit]
	}
	return res.Items
}

// ArchivedNotice returns a formatted warning block if the repository is archived,
// including active repos from the same owner, non-archived name matches, and GitHub links from its README.
// Returns an empty string if the repository is active or metadata cannot be fetched.
func (c *Client) ArchivedNotice(ctx context.Context, repo string, prefetched *RepoInfo, includeDescription bool) string {
	meta := prefetched
	if meta == nil {
		var err error
		meta, err = c.GetRepo(ctx, repo)
		if err != nil || meta == nil {
			return ""
		}
	}
	if !meta.Archived {
		return ""
	}

	cacheKey := fmt.Sprintf("%s|%t", strings.ToLower(repo), includeDescription)
	if cached, ok := c.archiveCache.Get(cacheKey); ok {
		return cached
	}

	owner, name, err := ValidateRepo(repo)
	if err != nil {
		return ""
	}

	var (
		wg            sync.WaitGroup
		sameOwner     []string
		sameOwnerOK   bool
		siteMatches   []string
		siteMatchesOK bool
		readmeLinks   []string
		readmeOK      bool
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		sameOwner, sameOwnerOK = c.activeOwnerRepos(ctx, owner, 5)
	}()
	go func() {
		defer wg.Done()
		siteMatches, siteMatchesOK = c.activeNameMatches(ctx, name, repo, 5)
	}()
	go func() {
		defer wg.Done()
		readmeLinks, readmeOK = c.extractReadmeGitHubLinks(ctx, owner, name, repo, 5)
	}()
	wg.Wait()

	pushed := "未知"
	if len(meta.PushedAt) >= 10 {
		pushed = meta.PushedAt[:10]
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("\n⚠ 注意：%s 已归档并停止维护（最后推送：%s）。", repo, pushed))
	if includeDescription {
		if desc := strings.TrimSpace(meta.Description); desc != "" {
			lines = append(lines, "仓库描述："+truncateRunes(desc, 300))
		}
	}
	if len(sameOwner) > 0 {
		lines = append(lines, "同 owner 下的活跃仓库："+strings.Join(sameOwner, "、"))
	}
	if len(siteMatches) > 0 {
		lines = append(lines, "同名活跃仓库候选："+strings.Join(siteMatches, "、"))
	}
	if len(readmeLinks) > 0 {
		lines = append(lines, "README 中提及的 GitHub 链接："+strings.Join(readmeLinks, "、"))
	}

	notice := strings.Join(lines, "\n")
	if sameOwnerOK && siteMatchesOK && readmeOK {
		c.archiveCache.Set(cacheKey, notice)
	}
	return notice
}

func (c *Client) activeOwnerRepos(ctx context.Context, owner string, limit int) ([]string, bool) {
	anyFailed := false
	for _, qualifier := range []string{"org", "user"} {
		q := url.Values{}
		q.Set("q", fmt.Sprintf("%s:%s archived:false", qualifier, owner))
		q.Set("sort", "updated")
		q.Set("order", "desc")
		q.Set("per_page", strconv.Itoa(limit))

		resp, err := c.doGET(ctx, c.apiBase+"/search/repositories", q, requestOpts{})
		if err != nil || resp.StatusCode != http.StatusOK {
			anyFailed = true
			continue
		}
		var res RepoSearchResult
		if err := json.Unmarshal(resp.Body, &res); err != nil {
			anyFailed = true
			continue
		}
		var names []string
		for _, item := range res.Items {
			if item.FullName != "" {
				names = append(names, item.FullName)
			}
		}
		if len(names) > 0 {
			return names, true
		}
	}
	return nil, !anyFailed
}

func (c *Client) activeNameMatches(ctx context.Context, name, excludeRepo string, limit int) ([]string, bool) {
	q := url.Values{}
	q.Set("q", fmt.Sprintf("%s archived:false", name))
	q.Set("per_page", strconv.Itoa(limit))

	resp, err := c.doGET(ctx, c.apiBase+"/search/repositories", q, requestOpts{})
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var res RepoSearchResult
	if err := json.Unmarshal(resp.Body, &res); err != nil {
		return nil, false
	}
	var matches []string
	for _, item := range res.Items {
		if item.FullName != "" && !strings.EqualFold(item.FullName, excludeRepo) {
			matches = append(matches, item.FullName)
		}
	}
	return matches, true
}

func (c *Client) extractReadmeGitHubLinks(ctx context.Context, owner, name, excludeRepo string, limit int) ([]string, bool) {
	resp, err := c.doGET(ctx, fmt.Sprintf("%s/repos/%s/%s/readme", c.apiBase, url.PathEscape(owner), url.PathEscape(name)), nil, requestOpts{})
	if err != nil {
		return nil, false
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, true
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}

	var payload struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil || payload.Content == "" {
		return nil, true
	}

	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(payload.Content, "\n", ""))
	if err != nil {
		return nil, true
	}
	if len(decoded) > 64*1024 {
		decoded = decoded[:64*1024]
	}

	text := string(decoded)
	seen := make(map[string]struct{})
	var links []string
	for _, m := range githubLinkRe.FindAllStringSubmatch(text, -1) {
		org := strings.TrimRight(m[1], ".,);]")
		ref := strings.TrimRight(m[2], ".,);]")
		if _, isReserved := reservedGitHubPaths[strings.ToLower(org)]; isReserved {
			continue
		}
		found := org
		if ref != "" {
			found = org + "/" + ref
		}
		lower := strings.ToLower(found)
		if lower == strings.ToLower(excludeRepo) {
			continue
		}
		if _, exists := seen[lower]; exists {
			continue
		}
		seen[lower] = struct{}{}
		links = append(links, found)
		if len(links) >= limit {
			break
		}
	}
	return links, true
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}
