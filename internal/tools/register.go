package tools

import (
	"log/slog"

	"github.com/WhiteElephant-abc/github-mcp/internal/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const serverInstructions = `GitHub 只读代码检索与文件浏览服务。

使用建议：
1. 定位未知仓库名时先调用 search_repo 或 get_repo；浏览仓库目录结构用 list_tree。
2. search_code 依赖 GitHub 默认分支索引，且不索引已归档仓库；读取指定分支、标签、commit 或归档仓库请使用 list_tree / read_code / grep / download。
3. 大文件（>1 MiB）会自动回退至 raw.githubusercontent.com。read_code 上限 20 MiB，grep 上限 10 MiB，超大文件或二进制文件请使用 download 保存到本地查看。`

// HandlerSet bundles dependencies shared across MCP tool handlers.
type HandlerSet struct {
	gh           *github.Client
	downloadRoot string
	logger       *slog.Logger
}

// NewServer creates and configures the MCP server with all GitHub tools registered.
func NewServer(gh *github.Client, downloadRoot, version string, logger *slog.Logger) *mcp.Server {
	if version == "" {
		version = "dev"
	}
	if logger == nil {
		logger = slog.Default()
	}

	srv := mcp.NewServer(
		&mcp.Implementation{
			Name:    "github-mcp",
			Title:   "GitHub Code Search",
			Version: version,
		},
		&mcp.ServerOptions{
			Instructions: serverInstructions,
			Logger:       logger,
		},
	)

	h := &HandlerSet{
		gh:           gh,
		downloadRoot: downloadRoot,
		logger:       logger,
	}

	h.registerSearchTools(srv)
	h.registerRepoTools(srv)
	h.registerFileTools(srv)

	return srv
}

func boolPtr(v bool) *bool { return &v }

func readOnlyAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:          title,
		ReadOnlyHint:   true,
		IdempotentHint: true,
		OpenWorldHint:  boolPtr(true),
	}
}
