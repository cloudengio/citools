// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestGitHubAPIClientFetchOpenPRs(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "test-token")

	client := NewGitHubAPIClient("https://api.github.example", &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://api.github.example/graphql" {
				t.Errorf("unexpected URL: %s", r.URL.String())
			}
			if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
				t.Errorf("unexpected Authorization header: %q", got)
			}
			return jsonHTTPResponse(http.StatusOK, `{
				"data": {
					"repository": {
						"pullRequests": {
							"pageInfo": {"hasNextPage": true},
							"nodes": [
								{
									"number": 42,
									"title": "feat: add dashboard",
									"url": "https://github.com/cloudengio/citools/pull/42",
									"isDraft": false,
									"mergeable": "MERGEABLE",
									"reviewDecision": "APPROVED",
									"createdAt": "2026-12-10T08:00:00Z",
									"updatedAt": "2026-12-10T10:00:00Z",
									"headRefName": "feat-dash",
									"author": {"login": "alice"},
									"commits": {
										"nodes": [{
											"commit": {
												"statusCheckRollup": {
													"state": "FAILURE",
													"contexts": {
														"pageInfo": {"hasNextPage": true},
														"nodes": [
															{"__typename": "CheckRun", "name": "test", "status": "COMPLETED", "conclusion": "FAILURE", "detailsUrl": "https://github.com/cloudengio/citools/actions/runs/1/job/10"},
															{"__typename": "CheckRun", "name": "lint", "status": "IN_PROGRESS", "conclusion": "", "detailsUrl": "https://github.com/cloudengio/citools/actions/runs/1/job/11"}
														]
													}
												}
											}
										}]
									}
								},
								{
									"number": 43,
									"title": "feat: newer pr",
									"url": "https://github.com/cloudengio/citools/pull/43",
									"isDraft": false,
									"mergeable": "MERGEABLE",
									"reviewDecision": "APPROVED",
									"createdAt": "2026-12-10T09:30:00Z",
									"updatedAt": "2026-12-10T09:30:00Z",
									"headRefName": "feat-newer",
									"author": {"login": "alice"},
									"commits": {"nodes": []}
								}
							]
						}
					}
				}
			}`), nil
		}),
	})

	prs, truncated, err := client.FetchOpenPRs(context.Background(), "cloudengio", "citools")
	if err != nil {
		t.Fatalf("FetchOpenPRs: %v", err)
	}
	if !truncated {
		t.Errorf("expected truncated to be reported")
	}
	if len(prs) != 2 {
		t.Fatalf("got %d PRs, want 2", len(prs))
	}
	if prs[0].Number != 43 || prs[1].Number != 42 {
		t.Fatalf("expected PRs sorted newest created_at first (#43 then #42), got %+v", prs)
	}
	pr := prs[1]
	if pr.Number != 42 || pr.Title != "feat: add dashboard" || pr.Author != "alice" {
		t.Errorf("unexpected PR fields: %+v", pr)
	}
	if pr.ChecksState != "FAILURE" || len(pr.FailedChecks) != 1 || len(pr.PendingChecks) != 1 {
		t.Errorf("unexpected checks: state=%s failed=%v pending=%v", pr.ChecksState, pr.FailedChecks, pr.PendingChecks)
	}
	if pr.FailedChecks[0].Name != "test (failure)" || pr.FailedChecks[0].URL != "https://github.com/cloudengio/citools/actions/runs/1/job/10" {
		t.Errorf("unexpected failed check detail: %+v", pr.FailedChecks[0])
	}
	if pr.PendingChecks[0].Name != "lint (in_progress)" || pr.PendingChecks[0].URL != "https://github.com/cloudengio/citools/actions/runs/1/job/11" {
		t.Errorf("unexpected pending check detail: %+v", pr.PendingChecks[0])
	}
	if !pr.ChecksTruncated {
		t.Errorf("expected ChecksTruncated")
	}
}

func TestGitHubAPIClientTokenCaching(t *testing.T) {
	status := http.StatusOK
	client := NewGitHubAPIClient("https://api.github.example", &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return jsonHTTPResponse(status, `{"data":{"repository":{"pullRequests":{"nodes":[]}}}}`), nil
		}),
	})
	lookups := 0
	client.tokenFn = func(context.Context) (string, error) {
		lookups++
		return "tok", nil
	}
	ctx := context.Background()
	for range 3 {
		if _, _, err := client.FetchOpenPRs(ctx, "o", "r"); err != nil {
			t.Fatal(err)
		}
	}
	if lookups != 1 {
		t.Errorf("token looked up %d times, want 1", lookups)
	}
	status = http.StatusUnauthorized
	if _, _, err := client.FetchOpenPRs(ctx, "o", "r"); err == nil {
		t.Fatal("expected an error for 401")
	}
	status = http.StatusOK
	if _, _, err := client.FetchOpenPRs(ctx, "o", "r"); err != nil {
		t.Fatal(err)
	}
	if lookups != 2 {
		t.Errorf("token looked up %d times after a 401, want 2", lookups)
	}
}

func TestPRDashboardRefreshCoalesced(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	client := NewGitHubAPIClient("https://api.github.example", &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			<-release
			return jsonHTTPResponse(http.StatusOK, `{"data":{"repository":{"pullRequests":{"nodes":[]}}}}`), nil
		}),
	})
	client.tokenFn = func(context.Context) (string, error) { return "tok", nil }
	dash := NewPRDashboard([]string{"a/one", "a/two", "a/three"}, time.Minute, client)

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { dash.PollOnce(context.Background()) })
	}
	for calls.Load() < 3 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // let any uncoalesced polls start
	close(release)
	wg.Wait()
	if got := calls.Load(); got != 3 {
		t.Errorf("5 concurrent polls of 3 repos made %d API calls, want 3", got)
	}
}

func TestPRDashboardRequestChecks(t *testing.T) {
	dash := NewPRDashboard(nil, time.Minute, nil)
	h := dash.Handler()
	for _, tc := range []struct {
		name, method, path, host, origin string
		header                           bool
		want                             int
	}{
		{"page", "GET", "/", "127.0.0.1:8742", "", false, http.StatusOK},
		{"localhost", "GET", "/api/prs", "localhost:8742", "", false, http.StatusOK},
		{"ipv6", "GET", "/api/prs", "[::1]:8742", "", false, http.StatusOK},
		{"unknown path", "GET", "/nope", "127.0.0.1:8742", "", false, http.StatusNotFound},
		{"rebinding host", "GET", "/api/prs", "evil.example:8742", "", false, http.StatusForbidden},
		{"no header", "POST", "/api/exit", "127.0.0.1:8742", "", false, http.StatusForbidden},
		{"cross origin", "POST", "/api/exit", "127.0.0.1:8742", "http://evil.example", true, http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Host = tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.header {
			req.Header.Set(dashboardPageHeader, "1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	select {
	case <-dash.Exit():
		t.Fatal("a rejected request stopped the dashboard")
	default:
	}
}

// pageRequest returns a request as the dashboard page sends it.
func pageRequest(method, path string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	req.Host = "127.0.0.1:8742"
	req.Header.Set("Origin", "http://127.0.0.1:8742")
	req.Header.Set(dashboardPageHeader, "1")
	return req
}

func TestPRDashboardPollAndHandler(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "test-token")

	client := NewGitHubAPIClient("https://api.github.example", &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), `"bad"`) {
				return jsonHTTPResponse(http.StatusOK, `{"errors":[{"message":"Could not resolve to a Repository"}]}`), nil
			}
			return jsonHTTPResponse(http.StatusOK, `{
				"data": {
					"repository": {
						"pullRequests": {
							"nodes": [{
								"number": 7,
								"title": "fix: bug",
								"url": "https://github.com/cloudengio/go.pkgs/pull/7",
								"isDraft": true,
								"mergeable": "CONFLICTING",
								"reviewDecision": "REVIEW_REQUIRED",
								"updatedAt": "2026-12-10T09:00:00Z",
								"headRefName": "fix-bug",
								"author": {"login": "bob"},
								"commits": {"nodes": []}
							}]
						}
					}
				}
			}`), nil
		}),
	})

	dash := NewPRDashboard([]string{"cloudengio/go.pkgs", "cloudengio/bad"}, 15*time.Second, client)
	snap := dash.PollOnce(context.Background())
	if len(snap.Repos) != 2 {
		t.Fatalf("got %d repos, want 2", len(snap.Repos))
	}
	if snap.Repos[0].Error != "" || len(snap.Repos[0].PullRequests) != 1 {
		t.Errorf("unexpected first repo status: %+v", snap.Repos[0])
	}
	if !strings.Contains(snap.Repos[1].Error, "Could not resolve") {
		t.Errorf("expected error for second repo, got: %q", snap.Repos[1].Error)
	}

	h := dash.Handler()

	// GET / serves the HTML page.
	recHTML := httptest.NewRecorder()
	h.ServeHTTP(recHTML, pageRequest(http.MethodGet, "/"))
	if recHTML.Code != http.StatusOK || !strings.Contains(recHTML.Body.String(), "Active Pull Requests") {
		t.Errorf("GET /: code=%d body=%q", recHTML.Code, recHTML.Body.String())
	}

	// GET /api/prs returns the JSON snapshot.
	recJSON := httptest.NewRecorder()
	h.ServeHTTP(recJSON, pageRequest(http.MethodGet, "/api/prs"))
	if recJSON.Code != http.StatusOK {
		t.Fatalf("GET /api/prs: code=%d", recJSON.Code)
	}
	var got DashboardSnapshot
	if err := json.Unmarshal(recJSON.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal /api/prs: %v", err)
	}
	if len(got.Repos) != 2 || got.Repos[0].PullRequests[0].URL != "https://github.com/cloudengio/go.pkgs/pull/7" {
		t.Errorf("unexpected /api/prs payload: %+v", got)
	}

	// POST /api/refresh triggers a fresh poll and returns JSON.
	recRefresh := httptest.NewRecorder()
	h.ServeHTTP(recRefresh, pageRequest(http.MethodPost, "/api/refresh"))
	if recRefresh.Code != http.StatusOK {
		t.Fatalf("POST /api/refresh: code=%d", recRefresh.Code)
	}

	// POST /api/exit triggers dashboard shutdown.
	recExit := httptest.NewRecorder()
	h.ServeHTTP(recExit, pageRequest(http.MethodPost, "/api/exit"))
	if recExit.Code != http.StatusOK {
		t.Fatalf("POST /api/exit: code=%d", recExit.Code)
	}
	select {
	case <-dash.Exit():
	default:
		t.Fatal("expected Exit() channel to be closed after POST /api/exit")
	}
}
