package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// FileContent represents a fetched repository file.
type FileContent struct {
	Data []byte
	SHA  string
	Size int64
}

// TreeEntry represents a single node inside a repository file tree.
type TreeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"` // "blob", "tree", "commit"
	SHA  string `json:"sha"`
	Size *int64 `json:"size,omitempty"`
}

// TreeResult holds the resolved tree listing.
type TreeResult struct {
	ResolvedRef string
	Entries     []TreeEntry
	Truncated   bool
}

// FetchFile retrieves raw file bytes via the Contents API, falling back to raw.githubusercontent.com
// when the file exceeds the Contents API inline limit (~1 MiB).
// If maxBytes > 0, files larger than maxBytes are rejected with *FileTooLargeError.
func (c *Client) FetchFile(ctx context.Context, repo, filePath, ref string, maxBytes int64, sizeHintMsg string) (*FileContent, error) {
	owner, name, err := ValidateRepo(repo)
	if err != nil {
		return nil, err
	}
	cleanPath := strings.TrimPrefix(strings.TrimSpace(filePath), "/")
	if cleanPath == "" {
		return nil, &PathKindError{Path: filePath, Message: "文件路径不能为空"}
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/contents/%s",
		c.apiBase, url.PathEscape(owner), url.PathEscape(name), escapePathSegments(cleanPath))

	query := url.Values{}
	if ref != "" {
		query.Set("ref", ref)
	}

	resp, err := c.doGET(ctx, endpoint, query, requestOpts{})
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusNotFound {
		info, repoErr := c.GetRepo(ctx, owner+"/"+name)
		if repoErr != nil {
			return nil, repoErr
		}
		// Retry with explicit default branch when ref was omitted.
		if ref == "" && info.DefaultBranch != "" {
			query.Set("ref", info.DefaultBranch)
			resp, err = c.doGET(ctx, endpoint, query, requestOpts{})
			if err != nil {
				return nil, err
			}
		}
	}

	if resp.StatusCode != http.StatusOK {
		return nil, c.toAPIError(resp)
	}

	// Contents API returns a JSON array for directories.
	trimmed := strings.TrimSpace(string(resp.Body))
	if strings.HasPrefix(trimmed, "[") {
		return nil, &PathKindError{
			Path:    cleanPath,
			Message: fmt.Sprintf("'%s' 是目录而非文件，请改用 list_tree 查看目录结构", cleanPath),
		}
	}

	var meta struct {
		Type     string `json:"type"`
		SHA      string `json:"sha"`
		Size     int64  `json:"size"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := json.Unmarshal(resp.Body, &meta); err != nil {
		return nil, fmt.Errorf("解析文件元数据失败: %w", err)
	}

	if maxBytes > 0 && meta.Size > maxBytes {
		return nil, &FileTooLargeError{
			Path:     cleanPath,
			Size:     meta.Size,
			MaxBytes: maxBytes,
			Hint:     sizeHintMsg,
		}
	}

	if meta.Encoding == "base64" {
		cleaned := strings.ReplaceAll(meta.Content, "\n", "")
		data, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, fmt.Errorf("Base64 解码文件内容失败: %w", err)
		}
		if maxBytes > 0 && int64(len(data)) > maxBytes {
			return nil, &FileTooLargeError{
				Path:     cleanPath,
				Size:     int64(len(data)),
				MaxBytes: maxBytes,
				Hint:     sizeHintMsg,
			}
		}
		size := meta.Size
		if size <= 0 {
			size = int64(len(data))
		}
		return &FileContent{Data: data, SHA: meta.SHA, Size: size}, nil
	}

	// Large file fallback: fetch from raw.githubusercontent.com with extended timeout.
	rawRef := "HEAD"
	if ref != "" {
		rawRef = escapePathSegments(ref)
	}
	rawURL := fmt.Sprintf("%s/%s/%s/%s/%s",
		c.rawBase, url.PathEscape(owner), url.PathEscape(name), rawRef, escapePathSegments(cleanPath))

	rawTimeout := c.timeout * 3
	if rawTimeout < 60*time.Second {
		rawTimeout = 60 * time.Second
	}

	rawResp, err := c.doGET(ctx, rawURL, nil, requestOpts{
		timeout:  rawTimeout,
		maxBytes: maxBytes,
	})
	if err != nil {
		return nil, err
	}
	if rawResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("从 raw 端点获取文件失败（HTTP %d）", rawResp.StatusCode)
	}
	if rawResp.Truncated && maxBytes > 0 {
		return nil, &FileTooLargeError{
			Path:     cleanPath,
			Size:     maxBytes + 1,
			MaxBytes: maxBytes,
			Hint:     sizeHintMsg,
		}
	}

	return &FileContent{
		Data: rawResp.Body,
		SHA:  meta.SHA,
		Size: int64(len(rawResp.Body)),
	}, nil
}

// ListTree retrieves the file tree for a repository (optionally scoped to a subdirectory and depth).
func (c *Client) ListTree(ctx context.Context, repo, ref, subPath string, depth int) (*TreeResult, error) {
	owner, name, err := ValidateRepo(repo)
	if err != nil {
		return nil, err
	}
	canonical := owner + "/" + name
	cleanSub := strings.Trim(strings.TrimSpace(subPath), "/")

	resolvedRef := strings.TrimSpace(ref)
	if resolvedRef == "" {
		info, err := c.GetRepo(ctx, canonical)
		if err != nil {
			return nil, err
		}
		resolvedRef = info.DefaultBranch
	}

	treeSHA, err := c.resolveSubtreeSHA(ctx, owner, name, resolvedRef, cleanSub)
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	if depth != 1 {
		query.Set("recursive", "1")
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s",
		c.apiBase, url.PathEscape(owner), url.PathEscape(name), url.PathEscape(treeSHA))
	resp, err := c.doGET(ctx, endpoint, query, requestOpts{})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("未找到分支或引用：%s@%s", canonical, resolvedRef)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, c.toAPIError(resp)
	}

	var payload struct {
		Truncated bool        `json:"truncated"`
		Tree      []TreeEntry `json:"tree"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("解析文件树失败: %w", err)
	}

	return &TreeResult{
		ResolvedRef: resolvedRef,
		Entries:     payload.Tree,
		Truncated:   payload.Truncated,
	}, nil
}

// resolveSubtreeSHA walks non-recursive git trees one segment at a time to locate a subdirectory SHA.
func (c *Client) resolveSubtreeSHA(ctx context.Context, owner, name, ref, subPath string) (string, error) {
	current := ref
	if subPath == "" {
		return current, nil
	}

	for _, part := range strings.Split(subPath, "/") {
		endpoint := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s",
			c.apiBase, url.PathEscape(owner), url.PathEscape(name), url.PathEscape(current))
		resp, err := c.doGET(ctx, endpoint, nil, requestOpts{})
		if err != nil {
			return "", err
		}
		if resp.StatusCode != http.StatusOK {
			return "", c.toAPIError(resp)
		}

		var payload struct {
			Tree []TreeEntry `json:"tree"`
		}
		if err := json.Unmarshal(resp.Body, &payload); err != nil {
			return "", fmt.Errorf("解析目录树失败: %w", err)
		}

		var found *TreeEntry
		for i := range payload.Tree {
			if payload.Tree[i].Path == part {
				found = &payload.Tree[i]
				break
			}
		}
		if found == nil {
			return "", fmt.Errorf("路径不存在：'%s'（ref=%s）", subPath, ref)
		}
		if found.Type != "tree" {
			return "", &PathKindError{
				Path:    subPath,
				Message: fmt.Sprintf("'%s' 是文件而非目录，请改用 read_code 或 grep", subPath),
			}
		}
		current = found.SHA
	}
	return current, nil
}
