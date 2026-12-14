package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientRetryOn503AndRateLimit(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if n == 2 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(RepoInfo{
			FullName:      "acme/demo",
			DefaultBranch: "main",
			Stars:         42,
			HTMLURL:       "https://github.com/acme/demo",
		})
	}))
	defer srv.Close()

	client := NewClient(Options{
		Token:      "test-token",
		APIBase:    srv.URL,
		RawBase:    srv.URL,
		Timeout:    5 * time.Second,
		MaxRetries: 3,
	})

	info, err := client.GetRepo(context.Background(), "acme/demo")
	if err != nil {
		t.Fatalf("GetRepo failed: %v", err)
	}
	if info.FullName != "acme/demo" || info.Stars != 42 {
		t.Errorf("unexpected repo info: %+v", info)
	}
	if got := attempts.Load(); got != 3 {
		t.Errorf("attempts = %d, want 3", got)
	}
}

func TestFetchFileBase64AndRawFallback(t *testing.T) {
	rawBody := "large-file-content-from-raw"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/demo/contents/small.txt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":     "file",
				"sha":      "abcdef1234567890",
				"size":     5,
				"encoding": "base64",
				"content":  base64.StdEncoding.EncodeToString([]byte("hello")),
			})
		case "/repos/acme/demo/contents/big.bin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":     "file",
				"sha":      "9999991234567890",
				"size":     len(rawBody),
				"encoding": "none",
				"content":  "",
			})
		case "/acme/demo/HEAD/big.bin":
			_, _ = w.Write([]byte(rawBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Options{APIBase: srv.URL, RawBase: srv.URL, Timeout: 5 * time.Second, MaxRetries: 1})

	small, err := client.FetchFile(context.Background(), "acme/demo", "small.txt", "", 1024, "")
	if err != nil {
		t.Fatalf("FetchFile small failed: %v", err)
	}
	if string(small.Data) != "hello" {
		t.Errorf("small data = %q, want hello", string(small.Data))
	}

	big, err := client.FetchFile(context.Background(), "acme/demo", "big.bin", "", 1024, "")
	if err != nil {
		t.Fatalf("FetchFile big failed: %v", err)
	}
	if string(big.Data) != rawBody {
		t.Errorf("big data = %q, want %q", string(big.Data), rawBody)
	}

	// Verify maxBytes enforcement
	_, err = client.FetchFile(context.Background(), "acme/demo", "big.bin", "", 10, "use download")
	var tooLarge *FileTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("expected FileTooLargeError, got %v", err)
	}
}

func TestArchivedNoticeIncludesAllClues(t *testing.T) {
	readmeB64 := base64.StdEncoding.EncodeToString([]byte("Moved to https://github.com/acme/demo-v2 for active development."))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/demo":
			_ = json.NewEncoder(w).Encode(RepoInfo{
				FullName:      "acme/demo",
				DefaultBranch: "main",
				Archived:      true,
				Description:   "Legacy library",
				PushedAt:      "2023-05-01T00:00:00Z",
			})
		case "/repos/acme/demo/readme":
			_ = json.NewEncoder(w).Encode(map[string]any{"content": readmeB64})
		case "/search/repositories":
			q := r.URL.Query().Get("q")
			if strings.Contains(q, "org:acme") {
				_ = json.NewEncoder(w).Encode(RepoSearchResult{
					Items: []RepoSummary{{FullName: "acme/demo-next"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(RepoSearchResult{
				Items: []RepoSummary{{FullName: "other/demo"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Options{APIBase: srv.URL, RawBase: srv.URL, Timeout: 5 * time.Second, MaxRetries: 1})
	notice := client.ArchivedNotice(context.Background(), "acme/demo", nil, true)
	for _, want := range []string{"已归档", "2023-05-01", "acme/demo-next", "other/demo", "acme/demo-v2"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice missing %q:\n%s", want, notice)
		}
	}
}
