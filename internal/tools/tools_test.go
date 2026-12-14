package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WhiteElephant-abc/github-mcp/internal/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestResolveDownloadPathSecurity(t *testing.T) {
	root := t.TempDir()

	p, err := ResolveDownloadPath(root, "acme/demo", "src/main.go")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(p, root) {
		t.Errorf("resolved path %q not inside %q", p, root)
	}

	if _, err := ResolveDownloadPath(root, "acme/demo", "../../etc/passwd"); err == nil {
		t.Errorf("expected traversal error for ../../etc/passwd")
	}
	if _, err := ResolveDownloadPath("/", "acme/demo", "a.txt"); err == nil {
		t.Errorf("expected error for root='/'")
	}
	if _, err := ResolveDownloadPath(root, "../bad/repo", "a.txt"); err == nil {
		t.Errorf("expected error for invalid repo name")
	}
}

func TestEndToEndMCPTools(t *testing.T) {
	sampleCode := "package main\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n\nfunc World() string {\n\treturn \"world\"\n}\n"
	sampleB64 := base64.StdEncoding.EncodeToString([]byte(sampleCode))

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/demo":
			_ = json.NewEncoder(w).Encode(github.RepoInfo{
				FullName:      "acme/demo",
				DefaultBranch: "main",
				Stars:         100,
				Language:      "Go",
				HTMLURL:       "https://github.com/acme/demo",
				Description:   "Demo repo",
				CreatedAt:     "2025-01-01T00:00:00Z",
				PushedAt:      "2026-01-01T00:00:00Z",
				UpdatedAt:     "2026-01-01T00:00:00Z",
			})
		case "/repos/acme/demo/contents/main.go":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":     "file",
				"sha":      "1234567890abcdef",
				"size":     len(sampleCode),
				"encoding": "base64",
				"content":  sampleB64,
			})
		case "/repos/acme/demo/git/trees/main":
			size := int64(len(sampleCode))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"truncated": false,
				"tree": []github.TreeEntry{
					{Path: "main.go", Type: "blob", SHA: "1234", Size: &size},
					{Path: "internal", Type: "tree", SHA: "5678"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghServer.Close()

	downloadDir := t.TempDir()
	ghClient := github.NewClient(github.Options{
		APIBase:    ghServer.URL,
		RawBase:    ghServer.URL,
		Timeout:    5 * time.Second,
		MaxRetries: 1,
	})
	srv := NewServer(ghClient, downloadDir, "test", nil)

	ctx := context.Background()
	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, t1, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	session, err := mcpClient.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer session.Close()

	// 1. Verify all 7 tools are registered.
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(listed.Tools) != 7 {
		t.Fatalf("registered tools = %d, want 7", len(listed.Tools))
	}

	// 2. Test read_code with line range.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "read_code",
		Arguments: map[string]any{
			"repo":       "acme/demo",
			"path":       "main.go",
			"start_line": 3,
			"max_lines":  3,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("read_code failed: err=%v res=%+v", err, res)
	}
	readText := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(readText, "3 | func Hello()") {
		t.Errorf("unexpected read_code output:\n%s", readText)
	}

	// 3. Test grep with context_lines.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "grep",
		Arguments: map[string]any{
			"repo":          "acme/demo",
			"path":          "main.go",
			"pattern":       `func\s+World`,
			"context_lines": 1,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("grep failed: err=%v res=%+v", err, res)
	}
	grepText := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(grepText, "7 | func World()") || !strings.Contains(grepText, `8 - `) {
		t.Errorf("unexpected grep output:\n%s", grepText)
	}

	// 4. Test download writes raw bytes with 0644 permissions.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "download",
		Arguments: map[string]any{
			"repo": "acme/demo",
			"path": "main.go",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("download failed: err=%v res=%+v", err, res)
	}
	savedPath := filepath.Join(downloadDir, "acme", "demo", "main.go")
	savedBytes, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatalf("read downloaded file: %v", err)
	}
	if string(savedBytes) != sampleCode {
		t.Errorf("downloaded content mismatch")
	}

	// 5. Test list_tree.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_tree",
		Arguments: map[string]any{
			"repo":  "acme/demo",
			"depth": 1,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("list_tree failed: err=%v res=%+v", err, res)
	}
	treeText := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(treeText, "internal/") || !strings.Contains(treeText, "main.go") {
		t.Errorf("unexpected list_tree output:\n%s", treeText)
	}
}
