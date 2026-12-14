package github

import (
	"fmt"
	"strings"
)

// APIError represents a non-2xx HTTP response from the GitHub API.
type APIError struct {
	StatusCode int
	Message    string
	Remaining  string
}

func (e *APIError) Error() string {
	switch e.StatusCode {
	case 401:
		return "GitHub 认证失败（401）：请检查 config.toml 中的 token 是否有效（代码搜索必须认证）"
	case 403:
		hint := ""
		if e.Remaining != "" {
			hint = fmt.Sprintf("（剩余额度: %s）", e.Remaining)
		}
		if e.Message != "" {
			return fmt.Sprintf("GitHub API 拒绝访问（403）: %s%s", e.Message, hint)
		}
		return fmt.Sprintf("GitHub API 限流或无权访问（403）%s", hint)
	case 404:
		return "未找到目标仓库、分支或路径（404），也可能是当前 token 无访问权限"
	default:
		if e.Message != "" {
			return fmt.Sprintf("GitHub API 错误（HTTP %d）: %s", e.StatusCode, e.Message)
		}
		return fmt.Sprintf("GitHub API 错误（HTTP %d）", e.StatusCode)
	}
}

// RepoNotFoundError indicates a repository does not exist, with optional similar candidates.
type RepoNotFoundError struct {
	Repo        string
	Suggestions []RepoSummary
}

func (e *RepoNotFoundError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "仓库不存在或无权访问：%s", e.Repo)
	if len(e.Suggestions) > 0 {
		b.WriteString("\n\n相似仓库候选：")
		for _, s := range e.Suggestions {
			lang := s.Language
			if lang == "" {
				lang = "N/A"
			}
			fmt.Fprintf(&b, "\n  - %s (★%d, %s)", s.FullName, s.Stars, lang)
		}
	}
	return b.String()
}

// FileTooLargeError indicates a file exceeds the configured size ceiling for an operation.
type FileTooLargeError struct {
	Path     string
	Size     int64
	MaxBytes int64
	Hint     string
}

func (e *FileTooLargeError) Error() string {
	msg := fmt.Sprintf("文件过大（%d B，上限 %d MiB）：%s", e.Size, e.MaxBytes/(1024*1024), e.Path)
	if e.Hint != "" {
		msg += "。" + e.Hint
	}
	return msg
}

// PathKindError indicates a path was expected to be a file or directory but had the opposite type.
type PathKindError struct {
	Path    string
	Message string
}

func (e *PathKindError) Error() string {
	return e.Message
}
