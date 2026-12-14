package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type getRepoInput struct {
	Repo string `json:"repo" jsonschema:"仓库全名（owner/name），例如 'Kotlin/kotlinx-io'"`
}

type listTreeInput struct {
	Repo  string `json:"repo" jsonschema:"仓库全名（owner/name），例如 'Kotlin/kotlinx-io'"`
	Ref   string `json:"ref,omitempty" jsonschema:"分支名、标签或 commit SHA；省略则使用默认分支"`
	Path  string `json:"path,omitempty" jsonschema:"限定子目录路径，例如 'internal/server'；省略则列出仓库根目录"`
	Depth int    `json:"depth,omitempty" jsonschema:"目录遍历最大深度：1 仅列直接子项，2 列两层，0 或省略不限深度"`
	Limit int    `json:"limit,omitempty" jsonschema:"最大返回条目数，默认 200，范围 1-1000"`
}

func (h *HandlerSet) registerRepoTools(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_repo",
		Title:       "获取仓库元信息",
		Description: "查询指定 GitHub 仓库的元信息（可见性、默认分支、星标数、语言、归档状态、时间戳等），同时可用于验证仓库是否存在。",
		Annotations: readOnlyAnnotations("获取仓库元信息"),
	}, h.handleGetRepo)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_tree",
		Title:       "浏览仓库目录树",
		Description: "获取 GitHub 仓库的目录与文件树，支持按子目录（path）、深度（depth）和条目数（limit）过滤。",
		Annotations: readOnlyAnnotations("浏览仓库目录树"),
	}, h.handleListTree)
}

func (h *HandlerSet) handleGetRepo(ctx context.Context, _ *mcp.CallToolRequest, in getRepoInput) (*mcp.CallToolResult, any, error) {
	info, err := h.gh.GetRepo(ctx, in.Repo)
	if err != nil {
		return nil, nil, fmt.Errorf("查询仓库失败: %w", err)
	}

	vis := "public"
	if info.Private {
		vis = "private"
	}
	lang := info.Language
	if lang == "" {
		lang = "N/A"
	}
	archivedText := "否"
	if info.Archived {
		archivedText = "是"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", info.FullName)
	fmt.Fprintf(&b, "可见性: %s | 默认分支: %s | ★%d | 语言: %s | 已归档: %s\n",
		vis, info.DefaultBranch, info.Stars, lang, archivedText)
	fmt.Fprintf(&b, "URL: %s\n", info.HTMLURL)
	if desc := strings.TrimSpace(info.Description); desc != "" {
		fmt.Fprintf(&b, "描述: %s\n", truncateRunes(desc, 200))
	}
	if info.Fork {
		parent := "未知"
		if info.Parent != nil && info.Parent.FullName != "" {
			parent = info.Parent.FullName
		}
		fmt.Fprintf(&b, "来源: fork 自 %s\n", parent)
	}
	fmt.Fprintf(&b, "创建时间: %s\n", info.CreatedAt)
	fmt.Fprintf(&b, "最近推送: %s\n", info.PushedAt)
	fmt.Fprintf(&b, "最近更新: %s", info.UpdatedAt)

	if info.Archived {
		if notice := h.gh.ArchivedNotice(ctx, info.FullName, info, false); notice != "" {
			b.WriteString("\n")
			b.WriteString(notice)
		}
	}

	return textResult(b.String()), nil, nil
}

func (h *HandlerSet) handleListTree(ctx context.Context, _ *mcp.CallToolRequest, in listTreeInput) (*mcp.CallToolResult, any, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 200
	}
	limit = clamp(limit, 1, 1000)

	depth := in.Depth
	if depth < 0 {
		depth = 0
	}

	prefix := strings.Trim(strings.TrimSpace(in.Path), "/")
	notice := h.gh.ArchivedNotice(ctx, in.Repo, nil, true)

	tree, err := h.gh.ListTree(ctx, in.Repo, in.Ref, prefix, depth)
	if err != nil {
		return nil, nil, fmt.Errorf("获取文件树失败: %w", err)
	}

	base := ""
	if prefix != "" {
		base = prefix + "/"
	}

	var formatted []string
	for _, entry := range tree.Entries {
		if depth > 0 && entry.Path != "" {
			level := strings.Count(entry.Path, "/") + 1
			if level > depth {
				continue
			}
		}
		full := base + entry.Path
		if entry.Type == "tree" {
			formatted = append(formatted, full+"/")
		} else if entry.Size != nil {
			formatted = append(formatted, fmt.Sprintf("%s (%d B)", full, *entry.Size))
		} else {
			formatted = append(formatted, full)
		}
	}

	if len(formatted) == 0 {
		target := "/"
		if prefix != "" {
			target = prefix
		}
		return textResult(fmt.Sprintf("目录 '%s' 为空（ref=%s）。%s", target, tree.ResolvedRef, notice)), nil, nil
	}

	shown := formatted
	if len(shown) > limit {
		shown = formatted[:limit]
	}

	var b strings.Builder
	truncNote := ""
	if tree.Truncated {
		truncNote = "，GitHub 返回结果已截断"
	}
	fmt.Fprintf(&b, "# %s 文件树（ref=%s，共 %d 项，展示 %d 条%s）\n\n",
		in.Repo, tree.ResolvedRef, len(formatted), len(shown), truncNote)
	for _, line := range shown {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if len(formatted) > limit {
		fmt.Fprintf(&b, "\n... 其余 %d 项未展开，可用 path 或 depth 参数缩小范围", len(formatted)-limit)
	}
	if notice != "" {
		b.WriteString(notice)
	}
	return textResult(strings.TrimRight(b.String(), "\n")), nil, nil
}
