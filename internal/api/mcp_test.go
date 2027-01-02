// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/openpreflight/openpreflight/internal/logs"
	"github.com/openpreflight/openpreflight/internal/store"
)

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	r.Host = "ci.example.com" // what a reverse proxy on this machine sends
	return http.DefaultTransport.RoundTrip(r)
}

func (h *resolveHarness) apiToken(t *testing.T, access string) string {
	t.Helper()
	user, err := h.store.UserBySession(h.bearer)
	if err != nil {
		t.Fatal(err)
	}
	value, _, err := h.store.CreateAPIToken(user.ID, access, access, 0)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// agent connects the way a real one does, over HTTP with the SDK's client.
func (h *resolveHarness) agent(t *testing.T, access string) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(h.handler)
	t.Cleanup(srv.Close)
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer(h.apiToken(t, access))},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// call runs a tool and decodes its answer into out. It returns the error text.
func call(t *testing.T, c *mcp.ClientSession, tool string, args map[string]any, out any) string {
	t.Helper()
	res, err := c.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err.Error()
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		return text
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		t.Fatalf("%s: %v in %s", tool, err, text)
	}
	return ""
}

func TestMCPNeedsAnAPIToken(t *testing.T) {
	h := newResolveHarness(t)
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	post := func(set func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(list))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		set(req)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		return rec
	}
	for name, set := range map[string]func(*http.Request){
		"nothing": func(*http.Request) {},
		// A page the admin visits sends the cookie by itself.
		"a browser session": func(r *http.Request) { r.AddCookie(&http.Cookie{Name: sessionCookie, Value: h.bearer}) },
		"a session token":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+h.bearer) },
		"a made up token":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+store.APITokenPrefix+"x") },
	} {
		rec := post(set)
		if rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Header().Get("WWW-Authenticate"))
		}
	}
	token := h.apiToken(t, store.TokenRead)
	if rec := post(func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }); rec.Code != http.StatusOK {
		t.Errorf("an API token: %d %s", rec.Code, rec.Body)
	}
}

func TestMCPToolsFollowTheToken(t *testing.T) {
	h := newResolveHarness(t)
	h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	reads := []string{"get_run", "get_run_log", "list_deliveries", "list_repositories", "list_runs"}
	for access, want := range map[string][]string{
		store.TokenRead: reads,
		store.TokenRun:  append(slices.Clone(reads), "rerun", "run_branch"),
		store.TokenFull: append(slices.Clone(reads), "rerun", "run_branch"),
	} {
		c := h.agent(t, access)
		res, err := c.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, tool := range res.Tools {
			got = append(got, tool.Name)
			// Clients decide what needs an approval from these.
			a := tool.Annotations
			if a.ReadOnlyHint != slices.Contains(reads, tool.Name) || !a.ReadOnlyHint && (a.DestructiveHint == nil || *a.DestructiveHint) {
				t.Errorf("%s: annotations %+v", tool.Name, a)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", access, got, want)
		}
	}
	if msg := call(t, h.agent(t, store.TokenRead), "run_branch", map[string]any{"repo": "acme/api"}, nil); !strings.Contains(msg, "run_branch") {
		t.Errorf("a read token called run_branch: %q", msg)
	}
	if jobs, _ := h.store.ListJobs(store.JobList{}); len(jobs) != 0 {
		t.Errorf("a read token started %d jobs", len(jobs))
	}
}

func TestRunTokenStartsRunsAndNothingElse(t *testing.T) {
	h := newResolveHarness(t)
	binding, _ := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	token := h.apiToken(t, store.TokenRun)
	id := itoa(binding.ID)
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/api/v1/jobs", "", http.StatusOK},
		{http.MethodPost, "/api/v1/bindings/" + id + "/run", `{}`, http.StatusAccepted},
		{http.MethodPatch, "/api/v1/settings", `{"docker_only":false}`, http.StatusForbidden},
		{http.MethodPut, "/api/v1/bindings", `{"repo":"acme/api","test_cmd":"id"}`, http.StatusForbidden},
		{http.MethodPut, "/api/v1/bindings/" + id + "/secrets", `{"name":"A","value":"b"}`, http.StatusForbidden},
		{http.MethodDelete, "/api/v1/bindings/" + id, "", http.StatusForbidden},
		{http.MethodPost, "/api/v1/tokens", `{"name":"x"}`, http.StatusForbidden},
		{http.MethodGet, "/api/v1/tokens", "", http.StatusForbidden},
		{http.MethodPost, "/api/v1/password", `{"password":"another-long-password"}`, http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s %s: %d %s, want %d", tc.method, tc.path, rec.Code, rec.Body, tc.want)
		}
	}
	jobs, _ := h.store.ListJobs(store.JobList{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+jobs[0].ID+"/rerun", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	if h.handler.ServeHTTP(rec, req); rec.Code != http.StatusAccepted {
		t.Errorf("rerun: %d %s", rec.Code, rec.Body)
	}
}

func TestMCPStartsARunAndFollowsIt(t *testing.T) {
	h := newResolveHarness(t)
	_, sha := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	c := h.agent(t, store.TokenRun)

	var repos mcpRepositoriesOut
	if msg := call(t, c, "list_repositories", nil, &repos); msg != "" || len(repos.Repositories) != 1 || repos.Repositories[0].Repo != "acme/api" {
		t.Fatalf("repositories: %q %+v", msg, repos)
	}
	var first, second mcpStarted
	if msg := call(t, c, "run_branch", map[string]any{"repo": "Acme/API"}, &first); msg != "" {
		t.Fatal(msg)
	}
	if first.AlreadyRunning || first.Run.Commit != sha || first.Run.Branch != "main" || first.Run.Status != store.JobQueued ||
		first.Run.URL != "https://ci.example.com/runs/"+first.Run.RunID {
		t.Errorf("run: %+v", first)
	}
	// An agent that retries gets the run it has.
	for tool, args := range map[string]map[string]any{
		"run_branch": {"repo": "acme/api", "branch": "main"}, "rerun": {"run_id": first.Run.RunID},
	} {
		if msg := call(t, c, tool, args, &second); msg != "" || !second.AlreadyRunning || second.Run.RunID != first.Run.RunID {
			t.Errorf("%s again: %q %+v", tool, msg, second)
		}
	}

	steps := `[{"name":"install","exit_code":0,"duration_ns":1500000000},{"name":"test","exit_code":1,"duration_ns":2000000},{"name":"build","skipped":true}]`
	if err := h.store.FinishJob(first.Run.RunID, store.JobFailure, "failure", steps, "test failed"); err != nil {
		t.Fatal(err)
	}
	var runs mcpRunsOut
	if msg := call(t, c, "list_runs", map[string]any{"commit": strings.ToUpper(sha[:7]), "repo": "acme/api"}, &runs); msg != "" || len(runs.Runs) != 1 {
		t.Fatalf("runs of the commit: %q %+v", msg, runs)
	}
	got := runs.Runs[0]
	if got.Status != store.JobFailure || len(got.Steps) != 3 || got.Steps[0].Result != "passed" || got.Steps[0].Seconds != 1.5 ||
		got.Steps[1].Result != "failed" || got.Steps[2].Result != "skipped" {
		t.Errorf("finished run: %+v", got)
	}
	if call(t, c, "list_runs", map[string]any{"commit": "fffffff"}, &runs); len(runs.Runs) != 0 {
		t.Errorf("another commit has %d runs", len(runs.Runs))
	}
	if msg := call(t, c, "rerun", map[string]any{"run_id": first.Run.RunID}, &second); msg != "" || second.AlreadyRunning || second.Run.RunID == first.Run.RunID {
		t.Errorf("rerun of a finished run: %q %+v", msg, second)
	}
}

func TestMCPRefuses(t *testing.T) {
	h := newResolveHarness(t)
	_, sha := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	if _, err := h.store.UpsertBinding(store.BindingInput{GitHubAppID: h.app.ID, Repo: "acme/off"}); err != nil {
		t.Fatal(err)
	}
	c := h.agent(t, store.TokenRun)
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		// A fork's commit would run as the repository's own code.
		{"run_branch", map[string]any{"repo": "acme/api", "branch": sha}, "has no branch named"},
		{"run_branch", map[string]any{"repo": "acme/api", "branch": "refs/pull/7/head"}, "has no branch named"},
		{"run_branch", map[string]any{"repo": "acme/off"}, "is disabled"},
		{"run_branch", map[string]any{"repo": "acme/other"}, "does not check"},
		{"rerun", map[string]any{"run_id": "nope"}, "no run with the id"},
		{"get_run", map[string]any{"run_id": "nope"}, "no run with the id"},
		{"get_run_log", map[string]any{"run_id": "../../ci"}, "no run with the id"},
		{"list_runs", map[string]any{"commit": "%"}, "first 7 characters"},
		{"list_runs", map[string]any{"status": "broken"}, "status"},
	} {
		if msg := call(t, c, tc.tool, tc.args, &struct{}{}); !strings.Contains(msg, tc.want) {
			t.Errorf("%s %v: %q, want %q", tc.tool, tc.args, msg, tc.want)
		}
	}
	if jobs, _ := h.store.ListJobs(store.JobList{}); len(jobs) != 0 {
		t.Errorf("refused calls left %d jobs", len(jobs))
	}
}

// A fork's code is no more trusted when an agent asks for it.
func TestMCPRerunKeepsTheForkRules(t *testing.T) {
	h := newResolveHarness(t)
	binding, sha := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	old, err := h.store.EnqueueJob(store.JobInput{BindingID: binding.ID, GitHubAppID: h.app.ID, Repo: "acme/api", SHA: sha,
		InstallationID: 101, IsFork: true, PullNumber: 7})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.FinishJob(old.ID, store.JobFailure, "failure", "[]", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logs.Path(h.cfg.LogDir(), old.ID), []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := h.agent(t, store.TokenRun)
	var log mcpLogOut
	if msg := call(t, c, "get_run_log", map[string]any{"run_id": old.ID, "lines": 2}, &log); msg != "" ||
		!log.FromFork || log.Log != "two\nthree" || log.FirstLine != 2 || log.TotalLines != 3 {
		t.Errorf("log: %q %+v", msg, log)
	}
	var again mcpStarted
	if msg := call(t, c, "rerun", map[string]any{"run_id": old.ID}, &again); msg != "" || !again.Run.FromFork || again.Run.PullRequest != 7 || again.WillSkip == "" {
		t.Errorf("rerun of a fork: %q %+v", msg, again)
	}
}

func TestLogWindow(t *testing.T) {
	long := strings.Repeat("x", mcpLogMaxBytes+10)
	for _, tc := range []struct {
		name, body   string
		n, before    int
		want         string
		first, total int
	}{
		{"no log yet", "", 0, 0, "", 0, 0},
		{"all", "a\nb\n", 0, 0, "a\nb", 1, 2},
		{"the end", "a\nb\nc\n", 1, 0, "c", 3, 3},
		{"further back", "a\nb\nc\n", 1, 3, "b", 2, 3},
		{"before the start", "a\nb\n", 5, 1, "", 1, 2},
		{"past the end", "a\nb\n", 5, 99, "a\nb", 1, 2},
		{"a long line before the end", long + "\nend\n", 5, 0, "end", 2, 2},
		{"a long line alone", "a\n" + long + "\n", 5, 0, long[10:], 2, 2},
	} {
		if text, first, total := logWindow(tc.body, tc.n, tc.before); text != tc.want || first != tc.first || total != tc.total {
			t.Errorf("%s: %d bytes from %d of %d", tc.name, len(text), first, total)
		}
	}
}

// Clients from before July 2026 open with a handshake.
func TestMCPOlderClients(t *testing.T) {
	h := newResolveHarness(t)
	srv := httptest.NewServer(h.handler)
	defer srv.Close()
	client := &http.Client{Transport: bearer(h.apiToken(t, store.TokenRead))}
	for _, tc := range []struct{ body, want string }{
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`, `"protocolVersion":"2025-06-18"`},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, ""},
		{`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_runs","arguments":{}}}`, `"runs":[]`},
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode >= 300 || !strings.Contains(string(body), tc.want) {
			t.Errorf("%s: %d %s", tc.body, res.StatusCode, body)
		}
	}
}
