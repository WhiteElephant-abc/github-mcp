package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/WhiteElephant-abc/github-mcp/internal/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	readMaxBytes  int64 = 20 * 1024 * 1024
	readMaxLines        = 2000
	grepMaxBytes  int64 = 10 * 1024 * 1024
	grepMaxLimit        = 200
	grepTimeout         = 10 * time.Second
)

type readCodeInput struct {
	Repo      string `json:"repo" jsonschema:"仓库全名（owner/name），例如 'JetBrains/kotlin'"`
	Path      string `json:"path" jsonschema:"仓库内文件路径，例如 'README.md'"`
	Ref       string `json:"ref,omitempty" jsonschema:"分支、标签或 commit SHA；省略则使用默认分支"`
	StartLine int    `json:"start_line,omitempty" jsonschema:"起始行号（从 1 开始），默认 1"`
	MaxLines  int    `json:"max_lines,omitempty" jsonschema:"返回的最大行数，默认 500，范围 1-2000"`
}

type downloadInput struct {
	Repo string `json:"repo" jsonschema:"仓库全名（owner/name），例如 'JetBrains/kotlin'"`
	Path string `json:"path" jsonschema:"仓库内文件路径"`
	Ref  string `json:"ref,omitempty" jsonschema:"分支、标签或 commit SHA；省略则使用默认分支"`
}

type grepInput struct {
	Repo         string `json:"repo" jsonschema:"仓库全名（owner/name）"`
	Path         string `json:"path" jsonschema:"仓库内单文件路径"`
	Pattern      string `json:"pattern" jsonschema:"RE2 正则表达式，例如 'func\\s+NewClient'"`
	Ref          string `json:"ref,omitempty" jsonschema:"分支、标签或 commit SHA；省略则使用默认分支"`
	IgnoreCase   bool   `json:"ignore_case,omitempty" jsonschema:"是否忽略大小写，默认 false"`
	Limit        int    `json:"limit,omitempty" jsonschema:"最多返回的匹配行数，默认 50，范围 1-200"`
	ContextLines int    `json:"context_lines,omitempty" jsonschema:"每个匹配行前后附带的上下文行数，默认 0，范围 0-5"`
}

func (h *HandlerSet) registerFileTools(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "read_code",
		Title:       "读取仓库文件",
		Description: "读取 GitHub 仓库中指定文件的文本内容，支持分支/标签/commit 及行号范围（start_line / max_lines），返回带行号的源码与元信息。文件上限 20 MiB。",
		Annotations: readOnlyAnnotations("读取仓库文件"),
	}, h.handleReadCode)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "download",
		Title:       "下载仓库文件到本地",
		Description: "按原始字节下载 GitHub 仓库中的任意文件（含二进制与大文件）到本地下载目录（<download_root>/<owner>/<repo>/<path>），返回保存路径与文件大小。",
		Annotations: &mcp.ToolAnnotations{
			Title:           "下载仓库文件到本地",
			ReadOnlyHint:    false,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(true),
		},
	}, h.handleDownload)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "grep",
		Title:       "单文件正则搜索",
		Description: "在 GitHub 仓库的单个文本文件内按正则逐行搜索，返回匹配行号（可直接用于 read_code 的 start_line）与内容，可选上下文行。文件上限 10 MiB。",
		Annotations: readOnlyAnnotations("单文件正则搜索"),
	}, h.handleGrep)
}

func (h *HandlerSet) handleReadCode(ctx context.Context, _ *mcp.CallToolRequest, in readCodeInput) (*mcp.CallToolResult, any, error) {
	startLine := in.StartLine
	if startLine < 1 {
		startLine = 1
	}
	maxLines := in.MaxLines
	if maxLines <= 0 {
		maxLines = 500
	}
	maxLines = clamp(maxLines, 1, readMaxLines)

	notice := h.gh.ArchivedNotice(ctx, in.Repo, nil, true)
	fc, err := h.gh.FetchFile(ctx, in.Repo, in.Path, in.Ref, readMaxBytes, "请改用 download 下载后本地查看")
	if err != nil {
		return nil, nil, fmt.Errorf("读取文件失败: %w", err)
	}
	if isBinary(fc.Data) {
		return nil, nil, fmt.Errorf("'%s' 为二进制文件（%s），请使用 download 下载后查看", in.Path, formatBytes(fc.Size))
	}

	lines := splitLines(string(fc.Data))
	total := len(lines)
	header := fmt.Sprintf("# %s — %s\nref=%s | 共 %d 行 | sha=%s | size=%s",
		in.Repo, in.Path, refLabel(in.Ref), total, shortSHA(fc.SHA), formatBytes(fc.Size))

	if total == 0 {
		return textResult(header + "\n\n（空文件）" + notice), nil, nil
	}
	if startLine > total {
		return textResult(fmt.Sprintf("%s\n\nstart_line=%d 超出文件总行数（共 %d 行）。%s", header, startLine, total, notice)), nil, nil
	}

	endLine := startLine - 1 + maxLines
	if endLine > total {
		endLine = total
	}
	selected := lines[startLine-1 : endLine]
	width := len(strconv.Itoa(endLine))

	var b strings.Builder
	fmt.Fprintf(&b, "# %s — %s\n", in.Repo, in.Path)
	fmt.Fprintf(&b, "ref=%s | 共 %d 行 | 显示 %d-%d | sha=%s | size=%s\n",
		refLabel(in.Ref), total, startLine, endLine, shortSHA(fc.SHA), formatBytes(fc.Size))
	for i, line := range selected {
		fmt.Fprintf(&b, "%*d | %s\n", width, startLine+i, line)
	}
	if endLine < total {
		fmt.Fprintf(&b, "\n... 后续还有 %d 行，可传 start_line=%d 继续读取", total-endLine, endLine+1)
	}
	if notice != "" {
		b.WriteString(notice)
	}
	return textResult(strings.TrimRight(b.String(), "\n")), nil, nil
}

func (h *HandlerSet) handleDownload(ctx context.Context, _ *mcp.CallToolRequest, in downloadInput) (*mcp.CallToolResult, any, error) {
	dest, err := ResolveDownloadPath(h.downloadRoot, in.Repo, in.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("下载失败: %w", err)
	}

	notice := h.gh.ArchivedNotice(ctx, in.Repo, nil, true)
	fc, err := h.gh.FetchFile(ctx, in.Repo, in.Path, in.Ref, 0, "")
	if err != nil {
		return nil, nil, fmt.Errorf("下载失败: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, nil, fmt.Errorf("下载失败: 创建目录出错: %w", err)
	}
	// Write with 0644 so shared download directories remain readable across users.
	if err := os.WriteFile(dest, fc.Data, 0o644); err != nil {
		return nil, nil, fmt.Errorf("下载失败: 写入文件出错: %w", err)
	}

	out := fmt.Sprintf("已下载 %s — %s\n保存到: %s\nref=%s | 大小: %s | sha=%s%s",
		in.Repo, in.Path, dest, refLabel(in.Ref), formatBytes(int64(len(fc.Data))), shortSHA(fc.SHA), notice)
	return textResult(out), nil, nil
}

func (h *HandlerSet) handleGrep(ctx context.Context, _ *mcp.CallToolRequest, in grepInput) (*mcp.CallToolResult, any, error) {
	if in.Pattern == "" {
		return nil, nil, fmt.Errorf("grep 失败: pattern 不能为空")
	}

	expr := in.Pattern
	if in.IgnoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, nil, fmt.Errorf("grep 失败: 无效的正则表达式（%w）", err)
	}

	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = clamp(limit, 1, grepMaxLimit)
	ctxLines := clamp(in.ContextLines, 0, 5)

	notice := h.gh.ArchivedNotice(ctx, in.Repo, nil, true)
	fc, err := h.gh.FetchFile(ctx, in.Repo, in.Path, in.Ref, grepMaxBytes, "请改用 download 下载后本地搜索")
	if err != nil {
		return nil, nil, fmt.Errorf("grep 失败: %w", err)
	}
	if isBinary(fc.Data) {
		return nil, nil, fmt.Errorf("grep 失败: '%s' 是二进制文件", in.Path)
	}

	lines := splitLines(string(fc.Data))
	matchCtx, cancel := context.WithTimeout(ctx, grepTimeout)
	defer cancel()

	var matchedIdx []int
	for i, line := range lines {
		// Periodically check cancellation/timeout on very large files.
		if i&255 == 0 && matchCtx.Err() != nil {
			return nil, nil, fmt.Errorf("grep 失败: 匹配超时或已取消，请简化正则表达式")
		}
		if re.MatchString(line) {
			matchedIdx = append(matchedIdx, i)
		}
	}

	if len(matchedIdx) == 0 {
		return textResult(fmt.Sprintf("在 %s — %s 中未找到匹配 `%s` 的行。%s", in.Repo, in.Path, in.Pattern, notice)), nil, nil
	}

	shownIdx := matchedIdx
	if len(shownIdx) > limit {
		shownIdx = matchedIdx[:limit]
	}

	maxLineNo := shownIdx[len(shownIdx)-1] + 1 + ctxLines
	if maxLineNo > len(lines) {
		maxLineNo = len(lines)
	}
	width := len(strconv.Itoa(maxLineNo))

	var b strings.Builder
	fmt.Fprintf(&b, "# %s — %s（匹配 %d 行，展示前 %d 条）\n", in.Repo, in.Path, len(matchedIdx), len(shownIdx))
	fmt.Fprintf(&b, "ref=%s | 共 %d 行 | sha=%s | size=%s\n\n",
		refLabel(in.Ref), len(lines), shortSHA(fc.SHA), formatBytes(fc.Size))

	if ctxLines == 0 {
		for _, idx := range shownIdx {
			fmt.Fprintf(&b, "%*d | %s\n", width, idx+1, lines[idx])
		}
	} else {
		matchSet := make(map[int]struct{}, len(shownIdx))
		for _, idx := range shownIdx {
			matchSet[idx] = struct{}{}
		}
		lastPrinted := -1
		for _, idx := range shownIdx {
			lo := idx - ctxLines
			if lo < 0 {
				lo = 0
			}
			hi := idx + ctxLines
			if hi >= len(lines) {
				hi = len(lines) - 1
			}
			if lastPrinted >= 0 && lo > lastPrinted+1 {
				b.WriteString("--\n")
			}
			if lo <= lastPrinted {
				lo = lastPrinted + 1
			}
			for j := lo; j <= hi; j++ {
				sep := "-"
				if _, isMatch := matchSet[j]; isMatch {
					sep = "|"
				}
				fmt.Fprintf(&b, "%*d %s %s\n", width, j+1, sep, lines[j])
				lastPrinted = j
			}
		}
	}

	if len(matchedIdx) > limit {
		fmt.Fprintf(&b, "\n... 还有 %d 处匹配，可调大 limit（最大 %d）", len(matchedIdx)-limit, grepMaxLimit)
	}
	if notice != "" {
		b.WriteString(notice)
	}
	return textResult(strings.TrimRight(b.String(), "\n")), nil, nil
}

// ResolveDownloadPath validates repo & file path and ensures the resolved destination
// remains strictly inside <downloadRoot>/<owner>/<repo> (preventing path traversal and symlink escape).
func ResolveDownloadPath(downloadRoot, repo, repoPath string) (string, error) {
	owner, name, err := github.ValidateRepo(repo)
	if err != nil {
		return "", err
	}
	cleanRel := strings.TrimPrefix(strings.TrimSpace(repoPath), "/")
	if cleanRel == "" {
		return "", fmt.Errorf("文件路径不能为空")
	}

	absRoot, err := filepath.Abs(downloadRoot)
	if err != nil {
		return "", fmt.Errorf("无法解析下载根目录: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = resolved
	}
	absRoot = filepath.Clean(absRoot)
	if absRoot == string(filepath.Separator) {
		return "", fmt.Errorf("下载根目录不能是 /")
	}

	repoRoot := filepath.Join(absRoot, owner, name)
	dest := filepath.Clean(filepath.Join(repoRoot, filepath.FromSlash(cleanRel)))
	rel, err := filepath.Rel(repoRoot, dest)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("非法文件路径（%s），越出仓库下载目录", repoPath)
	}

	// Verify existing ancestor symlinks do not escape absRoot.
	cur := dest
	for cur != absRoot && cur != string(filepath.Separator) {
		if _, statErr := os.Lstat(cur); statErr == nil {
			if realCur, evalErr := filepath.EvalSymlinks(cur); evalErr == nil {
				r, relErr := filepath.Rel(absRoot, realCur)
				if relErr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
					return "", fmt.Errorf("非法文件路径（%s），符号链接越出下载目录", repoPath)
				}
			}
			break
		}
		cur = filepath.Dir(cur)
	}

	return dest, nil
}
