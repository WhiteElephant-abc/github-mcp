package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultAPIBase      = "https://api.github.com"
	DefaultRawBase      = "https://raw.githubusercontent.com"
	defaultAPIVersion   = "2022-11-28"
	defaultUserAgent    = "github-mcp"
	defaultRateMaxWait  = 120 * time.Second
	defaultRepoCacheTTL = 10 * time.Minute
)

// Options configures a GitHub API Client.
type Options struct {
	Token           string
	APIBase         string
	RawBase         string
	Timeout         time.Duration
	MaxRetries      int
	RateLimitMaxCap time.Duration
	Logger          *slog.Logger
	HTTPClient      *http.Client
}

// Client is a concurrency-safe GitHub REST & raw content client with retry and rate-limit coordination.
type Client struct {
	token      string
	apiBase    string
	rawBase    string
	timeout    time.Duration
	maxRetries int
	maxWait    time.Duration
	httpClient *http.Client
	logger     *slog.Logger

	rateMu      sync.Mutex
	nextAllowed time.Time

	repoCache    *ttlCache[*RepoInfo]
	archiveCache *ttlCache[string]
}

// NewClient creates a configured GitHub client.
func NewClient(opts Options) *Client {
	if opts.APIBase == "" {
		opts.APIBase = DefaultAPIBase
	}
	if opts.RawBase == "" {
		opts.RawBase = DefaultRawBase
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 20 * time.Second
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = 3
	}
	if opts.RateLimitMaxCap <= 0 {
		opts.RateLimitMaxCap = defaultRateMaxWait
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		transport := &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConns:          50,
			MaxIdleConnsPerHost:   20,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: opts.Timeout,
		}
		httpClient = &http.Client{
			Transport: transport,
		}
	}

	return &Client{
		token:        opts.Token,
		apiBase:      strings.TrimRight(opts.APIBase, "/"),
		rawBase:      strings.TrimRight(opts.RawBase, "/"),
		timeout:      opts.Timeout,
		maxRetries:   opts.MaxRetries,
		maxWait:      opts.RateLimitMaxCap,
		httpClient:   httpClient,
		logger:       opts.Logger,
		repoCache:    newTTLCache[*RepoInfo](defaultRepoCacheTTL),
		archiveCache: newTTLCache[string](defaultRepoCacheTTL),
	}
}

type requestOpts struct {
	textMatch bool
	timeout   time.Duration
	maxBytes  int64 // 0 means unlimited
}

type response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	Truncated  bool
}

// ValidateRepo checks that repo has the form "owner/name" with safe path segments.
func ValidateRepo(repo string) (string, string, error) {
	parts := strings.Split(strings.TrimSpace(repo), "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("仓库格式无效（%q），应为 owner/name", repo)
	}
	owner, name := parts[0], parts[1]
	if owner == "" || name == "" || owner == "." || owner == ".." || name == "." || name == ".." {
		return "", "", fmt.Errorf("仓库格式无效（%q），应为 owner/name", repo)
	}
	return owner, name, nil
}

func (c *Client) buildHeaders(textMatch bool) http.Header {
	h := make(http.Header)
	if textMatch {
		h.Set("Accept", "application/vnd.github.text-match+json")
	} else {
		h.Set("Accept", "application/vnd.github+json")
	}
	h.Set("X-GitHub-Api-Version", defaultAPIVersion)
	h.Set("User-Agent", defaultUserAgent)
	if c.token != "" {
		h.Set("Authorization", "Bearer "+c.token)
	}
	return h
}

func (c *Client) waitForRateWindow(ctx context.Context) error {
	c.rateMu.Lock()
	until := c.nextAllowed
	c.rateMu.Unlock()

	wait := time.Until(until)
	if wait <= 0 {
		return nil
	}
	if wait > c.maxWait {
		wait = c.maxWait
	}
	c.logger.Info("waiting for shared GitHub rate-limit window", "wait", wait.Round(time.Second))
	return sleepContext(ctx, wait)
}

func (c *Client) extendRateWindow(wait time.Duration) {
	target := time.Now().Add(wait)
	c.rateMu.Lock()
	if target.After(c.nextAllowed) {
		c.nextAllowed = target
	}
	c.rateMu.Unlock()
}

func (c *Client) doGET(ctx context.Context, rawURL string, query url.Values, opts requestOpts) (*response, error) {
	fullURL := rawURL
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}

	reqTimeout := opts.timeout
	if reqTimeout <= 0 {
		reqTimeout = c.timeout
	}

	var lastErr error
	for attempt := 0; attempt < c.maxRetries; attempt++ {
		if err := c.waitForRateWindow(ctx); err != nil {
			return nil, err
		}

		reqCtx, cancel := context.WithTimeout(ctx, reqTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fullURL, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header = c.buildHeaders(opts.textMatch)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			cancel()
			if errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ctx.Err()
			}
			lastErr = err
			if attempt < c.maxRetries-1 {
				backoff := time.Duration(1<<attempt) * time.Second
				c.logger.Warn("HTTP request failed, retrying", "attempt", attempt+1, "backoff", backoff, "url", rawURL, "error", err)
				if sleepErr := sleepContext(ctx, backoff); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, fmt.Errorf("GitHub 网络请求失败: %w", lastErr)
		}

		// Handle retryable 503.
		if resp.StatusCode == http.StatusServiceUnavailable && attempt < c.maxRetries-1 {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			cancel()
			backoff := time.Duration(1<<attempt) * time.Second
			c.logger.Warn("GitHub returned 503, backing off", "backoff", backoff, "url", rawURL)
			if sleepErr := sleepContext(ctx, backoff); sleepErr != nil {
				return nil, sleepErr
			}
			continue
		}

		// Handle rate limiting (403/429) with Retry-After or X-RateLimit-Reset.
		if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) && attempt < c.maxRetries-1 {
			if wait, ok := c.parseRateLimitWait(resp.Header); ok {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				cancel()
				if wait > c.maxWait {
					wait = c.maxWait
				}
				c.extendRateWindow(wait)
				c.logger.Warn("GitHub rate limited, waiting before retry", "status", resp.StatusCode, "wait", wait.Round(time.Second), "url", rawURL)
				if sleepErr := sleepContext(ctx, wait); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
		}

		body, truncated, readErr := readBodyWithLimit(resp.Body, opts.maxBytes)
		resp.Body.Close()
		cancel()
		if readErr != nil {
			lastErr = readErr
			if attempt < c.maxRetries-1 {
				backoff := time.Duration(1<<attempt) * time.Second
				if sleepErr := sleepContext(ctx, backoff); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, fmt.Errorf("读取 GitHub 响应失败: %w", readErr)
		}

		return &response{
			StatusCode: resp.StatusCode,
			Header:     resp.Header.Clone(),
			Body:       body,
			Truncated:  truncated,
		}, nil
	}

	return nil, fmt.Errorf("GitHub 请求重试耗尽: %w", lastErr)
}

func (c *Client) parseRateLimitWait(h http.Header) (time.Duration, bool) {
	if ra := strings.TrimSpace(h.Get("Retry-After")); ra != "" {
		if secs, err := strconv.ParseFloat(ra, 64); err == nil {
			if secs < 1 {
				secs = 1
			}
			return time.Duration(secs * float64(time.Second)), true
		}
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if reset := strings.TrimSpace(h.Get("X-RateLimit-Reset")); reset != "" {
			if ts, err := strconv.ParseInt(reset, 10, 64); err == nil {
				wait := time.Until(time.Unix(ts, 0))
				if wait < time.Second {
					wait = time.Second
				}
				return wait, true
			}
		}
	}
	return 0, false
}

func (c *Client) toAPIError(resp *response) error {
	var payload struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(resp.Body, &payload)
	msg := strings.TrimSpace(payload.Message)
	if msg == "" && len(resp.Body) > 0 && len(resp.Body) < 512 {
		msg = strings.TrimSpace(string(resp.Body))
	}
	return &APIError{
		StatusCode: resp.StatusCode,
		Message:    msg,
		Remaining:  resp.Header.Get("X-RateLimit-Remaining"),
	}
}

func readBodyWithLimit(r io.Reader, maxBytes int64) ([]byte, bool, error) {
	if maxBytes <= 0 {
		b, err := io.ReadAll(r)
		return b, false, err
	}
	limited := io.LimitReader(r, maxBytes+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return nil, false, err
	}
	if int64(len(b)) > maxBytes {
		return b[:maxBytes], true, nil
	}
	return b, false, nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// escapePathSegments escapes each segment of a slash-separated path while preserving '/'.
func escapePathSegments(p string) string {
	clean := strings.TrimPrefix(p, "/")
	if clean == "" {
		return ""
	}
	segs := strings.Split(clean, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}
