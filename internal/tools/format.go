package tools

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: text},
		},
	}
}

func clamp(val, minVal, maxVal int) int {
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func shortSHA(sha string) string {
	if sha == "" {
		return "N/A"
	}
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func refLabel(ref string) string {
	if strings.TrimSpace(ref) == "" {
		return "default"
	}
	return strings.TrimSpace(ref)
}

func formatBytes(n int64) string {
	const (
		kiB = 1024
		miB = 1024 * kiB
	)
	switch {
	case n >= miB:
		return fmt.Sprintf("%.2f MiB (%d B)", float64(n)/float64(miB), n)
	case n >= kiB:
		return fmt.Sprintf("%.1f KiB (%d B)", float64(n)/float64(kiB), n)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// splitLines splits text into lines handling both LF and CRLF, omitting a trailing empty line from a final newline.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSuffix(text, "\n")
	return strings.Split(text, "\n")
}

// isBinary checks the first 4 KiB of data for NUL bytes.
func isBinary(data []byte) bool {
	sample := data
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}
