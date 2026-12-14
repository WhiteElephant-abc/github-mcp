package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/WhiteElephant-abc/github-mcp/internal/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type searchCodeInput struct {
	Query    string `json:"query" jsonschema:"GitHub 代码搜索关键词，支持标准限定符（如 in:file）。空格为多词 AND，双引号为精确短语，连字符前缀为排除词"`
	Repo     string `json:"repo,omitempty" jsonschema:"限定仓库（owner/name），例如 'JetBrains/kotlin'；省略则全站搜索"`
	Language string `json:"language,omitempty" jsonschema:"按编程语言过滤，例如 'go'、'kotlin'"`
	Filename string `json:"filename,omitempty" jsonschema:"按文件名过滤（精确匹配，不支持 glob 通配符），例如 'main.go'"`
	Path     string `json:"path,omitempty" jsonschema:"按文件路径前缀或片段过滤，例如 'internal/server'"`
	Limit    int    `json:"limit,omitempty" jsonschema:"最大返回条数，默认 10，范围 1-50"`
}

type searchRepoInput struct {
	Query string `json:"query" jsonschema:"仓库搜索关键词或限定符，例如 'kotlinx-io'、'mcp language:go'"`
	Limit int    `json:"limit,omitempty" jsonschema:"最大返回条数，默认 5，范围 1-50"`
}

func (h *HandlerSet) registerSearchTools(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search_code",
		Title:       "搜索 GitHub 代码",
		Description: "在 GitHub 上搜索任意公开或有权限的仓库代码（仅索引默认分支且不含归档仓库）。返回仓库、文件路径、链接及匹配代码片段。",
		Annotations: readOnlyAnnotations("搜索 GitHub 代码"),
	}, h.handleSearchCode)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search_repo",
		Title:       "搜索 GitHub 仓库",
		Description: "按名称或关键词搜索 GitHub 仓库，返回全名（owner/name）、星标数、语言、归档状态与简介，适合定位或核对仓库名。",
		Annotations: readOnlyAnnotations("搜索 GitHub 仓库"),
	}, h.handleSearchRepo)
}

func (h *HandlerSet) handleSearchCode(ctx context.Context, _ *mcp.CallToolRequest, in searchCodeInput) (*mcp.CallToolResult, any, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 10
	}
	limit = clamp(limit, 1, 50)

	var notice string
	if repo := strings.TrimSpace(in.Repo); repo != "" {
		notice = h.gh.ArchivedNotice(ctx, repo, nil, true)
	}

	res, err := h.gh.SearchCode(ctx, github.CodeSearchParams{
		Query:    in.Query,
		Repo:     in.Repo,
		Language: in.Language,
		Filename: in.Filename,
		Path:     in.Path,
		Limit:    limit,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("搜索代码失败: %w", err)
	}

	if res.ServiceOutage {
		return nil, nil, fmt.Errorf("GitHub 代码搜索服务当前疑似异常（健康探针未返回结果），请稍后重试或检查 GitHub Status")
	}

	if len(res.Items) == 0 {
		return textResult(fmt.Sprintf("未找到匹配 '%s' 的代码。%s", res.EffectiveQuery, notice)), nil, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "搜索 `%s` 共匹配 %d 处（展示前 %d 条）：\n\n", res.EffectiveQuery, res.TotalCount, len(res.Items))
	for i, item := range res.Items {
		fmt.Fprintf(&b, "%d. **%s** — `%s`\n", i+1, item.Repository.FullName, item.Path)
		fmt.Fprintf(&b, "   %s\n", item.HTMLURL)
		for _, m := range item.TextMatches {
			frag := strings.TrimSpace(m.Fragment)
			if frag == "" {
				continue
			}
			fragLines := splitLines(frag)
			if len(fragLines) > 5 {
				fragLines = fragLines[:5]
			}
			for _, fl := range fragLines {
				fmt.Fprintf(&b, "   > %s\n", fl)
			}
		}
		b.WriteString("\n")
	}
	if notice != "" {
		b.WriteString(strings.TrimPrefix(notice, "\n"))
	}
	return textResult(strings.TrimRight(b.String(), "\n")), nil, nil
}

func (h *HandlerSet) handleSearchRepo(ctx context.Context, _ *mcp.CallToolRequest, in searchRepoInput) (*mcp.CallToolResult, any, error) {
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return nil, nil, fmt.Errorf("搜索关键词不能为空")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 5
	}
	limit = clamp(limit, 1, 50)

	res, err := h.gh.SearchRepos(ctx, query, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("搜索仓库失败: %w", err)
	}
	if len(res.Items) == 0 {
		return textResult(fmt.Sprintf("未找到匹配 '%s' 的仓库。", query)), nil, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "搜索仓库 `%s` 共匹配 %d 个（展示前 %d 条）：\n\n", query, res.TotalCount, len(res.Items))
	hasArchived := false
	for i, r := range res.Items {
		lang := r.Language
		if lang == "" {
			lang = "N/A"
		}
		badge := ""
		if r.Archived {
			hasArchived = true
			badge = " [已归档]"
		}
		fmt.Fprintf(&b, "%d. **%s** ★%d (%s)%s\n", i+1, r.FullName, r.Stars, lang, badge)
		fmt.Fprintf(&b, "   %s\n", r.HTMLURL)
		if desc := strings.TrimSpace(r.Description); desc != "" {
			fmt.Fprintf(&b, "   %s\n", truncateRunes(desc, 140))
		}
		b.WriteString("\n")
	}
	if hasArchived {
		b.WriteString("⚠ 结果中包含已归档仓库（已停止更新）。")
	}
	return textResult(strings.TrimRight(b.String(), "\n")), nil, nil
}
