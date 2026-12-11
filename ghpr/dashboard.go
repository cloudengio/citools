// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"cloudeng.io/sync/ctxsync"
	"cloudeng.io/sync/errgroup"
	"cloudeng.io/webapp"
)

//go:embed dashboard.html
var dashboardHTML []byte

const (
	defaultDashboardAddr         = "127.0.0.1:0"
	defaultDashboardPollInterval = 30 * time.Second
	defaultGitHubAPIURL          = "https://api.github.com"
	// dashboardPollConcurrency bounds how many repositories are queried at once.
	dashboardPollConcurrency = 4
	// dashboardPageHeader is sent by the dashboard page on its POSTs; a
	// cross-origin form cannot set it.
	dashboardPageHeader = "X-Ghpr"
)

// DashboardPR is the summary of an active pull request shown on the dashboard.
type DashboardPR struct {
	Number         int           `json:"number"`
	Title          string        `json:"title"`
	URL            string        `json:"url"`
	IsDraft        bool          `json:"is_draft"`
	Mergeable      string        `json:"mergeable"`
	ReviewDecision string        `json:"review_decision"`
	HeadRefName    string        `json:"head_ref_name"`
	Author         string        `json:"author"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
	ChecksState    string        `json:"checks_state"`
	PendingChecks  []CheckDetail `json:"pending_checks,omitempty"`
	FailedChecks   []CheckDetail `json:"failed_checks,omitempty"`
	// ChecksTruncated is set when only the first page of checks was read.
	ChecksTruncated bool `json:"checks_truncated,omitempty"`
}

// RepoPRStatus holds the latest polled pull requests (or error) for one repo.
type RepoPRStatus struct {
	Repo         string        `json:"repo"`
	PullRequests []DashboardPR `json:"pull_requests"`
	// Truncated is set when the repository has more open PRs than were read.
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
}

// DashboardSnapshot is the JSON payload served by /api/prs and /api/refresh.
type DashboardSnapshot struct {
	Repos               []RepoPRStatus `json:"repos"`
	LastUpdated         time.Time      `json:"last_updated"`
	PollIntervalSeconds int            `json:"poll_interval_seconds"`
}

// GitHubAPIClient queries the GitHub GraphQL API for open pull requests and
// their check/review status.
type GitHubAPIClient struct {
	baseURL    string
	httpClient *http.Client
	tokenFn    func(context.Context) (string, error)

	mu    sync.Mutex
	token string // cached until GitHub rejects it
}

// NewGitHubAPIClient returns a GitHubAPIClient using baseURL (defaulting to
// https://api.github.com) and standard token discovery (GITHUB_TOKEN, GH_TOKEN,
// or `gh auth token`).
func NewGitHubAPIClient(baseURL string, httpClient *http.Client) *GitHubAPIClient {
	if baseURL == "" {
		baseURL = defaultGitHubAPIURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &GitHubAPIClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: httpClient,
		tokenFn:    defaultGitHubToken,
	}
}

func defaultGitHubToken(ctx context.Context) (string, error) {
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		return tok, nil
	}
	if tok := strings.TrimSpace(os.Getenv("GH_TOKEN")); tok != "" {
		return tok, nil
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return "", fmt.Errorf("no GITHUB_TOKEN/GH_TOKEN set and `gh auth token` failed: %w", err)
	}
	tok := strings.TrimSpace(string(out))
	if tok == "" {
		return "", fmt.Errorf("no GitHub token available")
	}
	return tok, nil
}

// cachedToken returns the cached token, looking it up on first use.
func (c *GitHubAPIClient) cachedToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	tok, err := c.tokenFn(ctx)
	if err != nil {
		return "", err
	}
	c.token = tok
	return tok, nil
}

func (c *GitHubAPIClient) forgetToken() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

const openPRsGraphQLQuery = `
query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, first: 50, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage }
      nodes {
        number
        title
        url
        isDraft
        mergeable
        reviewDecision
        createdAt
        updatedAt
        headRefName
        author { login }
        commits(last: 1) {
          nodes {
            commit {
              statusCheckRollup {
                state
                contexts(first: 50) {
                  pageInfo { hasNextPage }
                  nodes {
                    __typename
                    ... on CheckRun {
                      name
                      status
                      conclusion
                      detailsUrl
                    }
                    ... on StatusContext {
                      context
                      state
                      targetUrl
                    }
                  }
                }
              }
            }
          }
        }
      }
    }
  }
}`

type graphQLResponse struct {
	Data struct {
		Repository *struct {
			PullRequests struct {
				PageInfo graphQLPageInfo `json:"pageInfo"`
				Nodes    []graphQLPRNode `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type graphQLPageInfo struct {
	HasNextPage bool `json:"hasNextPage"`
}

type graphQLPRNode struct {
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	URL            string    `json:"url"`
	IsDraft        bool      `json:"isDraft"`
	Mergeable      string    `json:"mergeable"`
	ReviewDecision string    `json:"reviewDecision"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	HeadRefName    string    `json:"headRefName"`
	Author         *struct {
		Login string `json:"login"`
	} `json:"author"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State    string `json:"state"`
					Contexts struct {
						PageInfo graphQLPageInfo `json:"pageInfo"`
						Nodes    []StatusCheck   `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// FetchOpenPRs fetches the 50 most recently updated open pull requests, and
// their status checks, for owner/repo via the GitHub GraphQL API. truncated
// reports whether there are more.
func (c *GitHubAPIClient) FetchOpenPRs(ctx context.Context, owner, repo string) (prs []DashboardPR, truncated bool, err error) {
	token, err := c.cachedToken(ctx)
	if err != nil {
		return nil, false, err
	}
	payload := struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}{
		Query: openPRsGraphQLQuery,
		Variables: map[string]any{
			"owner": owner,
			"name":  repo,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/graphql", bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ghpr-dashboard")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		c.forgetToken()
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("github api returned %s: %s", resp.Status, strings.TrimSpace(string(respBody)))
	}
	var gqlResp graphQLResponse
	if err := json.Unmarshal(respBody, &gqlResp); err != nil {
		return nil, false, fmt.Errorf("decoding github api response: %w", err)
	}
	if len(gqlResp.Errors) > 0 {
		return nil, false, fmt.Errorf("github api error: %s", gqlResp.Errors[0].Message)
	}
	if gqlResp.Data.Repository == nil {
		return nil, false, fmt.Errorf("repository %s/%s not found", owner, repo)
	}

	nodes := gqlResp.Data.Repository.PullRequests.Nodes
	prs = make([]DashboardPR, 0, len(nodes))
	for _, n := range nodes {
		author := ""
		if n.Author != nil {
			author = n.Author.Login
		}
		checksState := ""
		var pending, failed []CheckDetail
		checksTruncated := false
		if len(n.Commits.Nodes) > 0 && n.Commits.Nodes[0].Commit.StatusCheckRollup != nil {
			rollup := n.Commits.Nodes[0].Commit.StatusCheckRollup
			checksState = rollup.State
			prChecks := &PR{StatusCheckRollup: rollup.Contexts.Nodes}
			pending, failed = prChecks.PendingOrFailedCheckDetails()
			checksTruncated = rollup.Contexts.PageInfo.HasNextPage
		}
		prs = append(prs, DashboardPR{
			Number:         n.Number,
			Title:          n.Title,
			URL:            n.URL,
			IsDraft:        n.IsDraft,
			Mergeable:      n.Mergeable,
			ReviewDecision: n.ReviewDecision,
			HeadRefName:    n.HeadRefName,
			Author:         author,
			CreatedAt:      n.CreatedAt,
			UpdatedAt:      n.UpdatedAt,
			ChecksState:    checksState,
			PendingChecks:  pending,
			FailedChecks:   failed,

			ChecksTruncated: checksTruncated,
		})
	}
	slices.SortFunc(prs, func(a, b DashboardPR) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return b.Number - a.Number
	})
	return prs, gqlResp.Data.Repository.PullRequests.PageInfo.HasNextPage, nil
}

// PRDashboard polls GitHub for open PRs across configured repos and serves
// a web UI over HTTP.
type PRDashboard struct {
	repos        []string
	pollInterval time.Duration
	client       *GitHubAPIClient

	polls    *ctxsync.SingleFlight
	mu       sync.RWMutex
	snapshot DashboardSnapshot

	exitOnce sync.Once
	exitCh   chan struct{}
}

// NewPRDashboard constructs a PRDashboard for the given repos and poll interval.
func NewPRDashboard(repos []string, pollInterval time.Duration, client *GitHubAPIClient) *PRDashboard {
	if pollInterval <= 0 {
		pollInterval = defaultDashboardPollInterval
	}
	if client == nil {
		client = NewGitHubAPIClient("", nil)
	}
	return &PRDashboard{
		repos:        append([]string(nil), repos...),
		pollInterval: pollInterval,
		client:       client,
		polls:        ctxsync.New(),
		snapshot: DashboardSnapshot{
			PollIntervalSeconds: int(pollInterval.Seconds()),
		},
		exitCh: make(chan struct{}),
	}
}

// Exit returns a channel that is closed when /api/exit is called.
func (d *PRDashboard) Exit() <-chan struct{} {
	return d.exitCh
}

func (d *PRDashboard) requestExit() {
	d.exitOnce.Do(func() {
		close(d.exitCh)
	})
}

// PollOnce queries every configured repository and updates the stored
// snapshot. Concurrent calls share one poll, so a burst of refreshes costs one
// set of API calls and an older poll cannot overwrite a newer one.
func (d *PRDashboard) PollOnce(ctx context.Context) DashboardSnapshot {
	v, err, _ := d.polls.Do(ctx, "poll", func() (any, error) {
		snap := d.poll(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err // cancelled: keep the previous snapshot
		}
		d.mu.Lock()
		d.snapshot = snap
		d.mu.Unlock()
		return snap, nil
	})
	if err != nil {
		return d.Snapshot()
	}
	return v.(DashboardSnapshot)
}

func (d *PRDashboard) poll(ctx context.Context) DashboardSnapshot {
	results := make([]RepoPRStatus, len(d.repos))
	g := errgroup.WithConcurrency(&errgroup.T{}, dashboardPollConcurrency)
	for i, slug := range d.repos {
		g.Go(func() error {
			results[i] = d.pollRepo(ctx, slug)
			return nil
		})
	}
	_ = g.Wait() // pollRepo records errors in its result
	return DashboardSnapshot{
		Repos:               results,
		LastUpdated:         time.Now().UTC(),
		PollIntervalSeconds: int(d.pollInterval.Seconds()),
	}
}

func (d *PRDashboard) pollRepo(ctx context.Context, slug string) RepoPRStatus {
	owner, name, err := splitOwnerRepo(slug)
	if err != nil {
		return RepoPRStatus{Repo: slug, Error: err.Error()}
	}
	prs, truncated, err := d.client.FetchOpenPRs(ctx, owner, name)
	if err != nil {
		return RepoPRStatus{Repo: slug, Error: err.Error()}
	}
	return RepoPRStatus{Repo: slug, PullRequests: prs, Truncated: truncated}
}

// Snapshot returns the most recently polled DashboardSnapshot.
func (d *PRDashboard) Snapshot() DashboardSnapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.snapshot
}

// Run polls immediately and then every pollInterval until ctx is cancelled.
func (d *PRDashboard) Run(ctx context.Context) {
	d.PollOnce(ctx)
	ticker := time.NewTicker(d.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.PollOnce(ctx)
		}
	}
}

// Handler returns the HTTP handler for the PR dashboard web UI and JSON API.
// Requests must name the dashboard by IP address or localhost, which defeats
// DNS rebinding, and the POSTs must come from the dashboard's own page.
func (d *PRDashboard) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(dashboardHTML)
	})
	mux.HandleFunc("GET /api/prs", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, d.Snapshot())
	})
	mux.HandleFunc("POST /api/refresh", fromPage(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, d.PollOnce(r.Context()))
	}))
	mux.HandleFunc("POST /api/exit", fromPage(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "exiting"})
		d.requestExit()
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isIPOrLocalhost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// fromPage rejects requests that lack the dashboard page's header or that
// come from another origin.
func fromPage(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(dashboardPageHeader) != "1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func isIPOrLocalhost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.Trim(host, "[]")
	return strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, v)
}

var openDashboardBrowserFn = webapp.OpenLink

func servePRDashboard(ctx context.Context, cfg Config, fl *PRDashboardFlags) error {
	repos := cfg.PRDashboard.Repos
	if strings.TrimSpace(fl.Repos) != "" {
		repos = nil
		for r := range strings.SplitSeq(fl.Repos, ",") {
			r = strings.TrimSpace(r)
			if r != "" {
				if _, _, err := splitOwnerRepo(r); err != nil {
					return err
				}
				repos = append(repos, r)
			}
		}
	}
	pollInterval := cmp.Or(fl.PollInterval, cfg.PRDashboard.PollInterval, defaultDashboardPollInterval)
	listenAddr := cmp.Or(fl.ListenAddr, cfg.PRDashboard.ListenAddr, defaultDashboardAddr)

	client := NewGitHubAPIClient(cfg.PRDashboard.GitHubAPIURL, nil)
	dash := NewPRDashboard(repos, pollInterval, client)

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", listenAddr, err)
	}
	defer func() { _ = ln.Close() }()

	pollCtx, pollCancel := context.WithCancel(ctx)
	defer pollCancel()
	go dash.Run(pollCtx)

	srv := &http.Server{
		Handler:           dash.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	dashURL := "http://" + ln.Addr().String()
	fmt.Printf("PR Dashboard listening on %s (polling %d repo(s) every %s)\n", dashURL, len(repos), pollInterval)
	if fl.OpenBrowser {
		if err := openDashboardBrowserFn(dashURL); err != nil {
			fmt.Fprintf(os.Stderr, "could not open the browser: %v\n", err)
		}
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var result error
	select {
	case <-ctx.Done():
		result = ctx.Err()
	case <-dash.Exit():
	case err := <-errCh:
		return err
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	return result
}
