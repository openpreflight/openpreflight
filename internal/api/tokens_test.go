// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/openpreflight/openpreflight/internal/store"
)

func (ts *testServer) newToken(t *testing.T, session, body string) (string, store.APIToken) {
	t.Helper()
	rec := ts.authed(t, session, http.MethodPost, "/api/v1/tokens", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create token: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Token   string         `json:"token"`
		Details store.APIToken `json:"details"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Token, out.Details
}

func TestAPITokenAccess(t *testing.T) {
	ts := newTestServer(t)
	session := ts.login(t)
	binding, err := ts.store.UpsertBinding(store.BindingInput{GitHubAppID: ts.app.ID, Repo: "acme/api", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	read, details := ts.newToken(t, session, `{"name":"dashboard"}`)
	if !details.ReadOnly || details.ExpiresAt == nil || time.Until(*details.ExpiresAt) > 91*24*time.Hour {
		t.Errorf("a token nobody qualified should be read-only and expire: %+v", details)
	}
	full, _ := ts.newToken(t, session, `{"name":"deploy","access":"full","expires_in_days":0}`)
	toggle := "/api/v1/bindings/" + itoa(binding.ID) + "/toggle"

	for _, tc := range []struct {
		name, token, method, path, body string
		want                            int
	}{
		{"read reads", read, http.MethodGet, "/api/v1/jobs", "", http.StatusOK},
		{"read cannot write", read, http.MethodPost, toggle, "", http.StatusForbidden},
		{"full writes", full, http.MethodPost, toggle, "", http.StatusOK},
		// A token that could do these would survive its own revocation.
		{"full cannot make a token", full, http.MethodPost, "/api/v1/tokens", `{"name":"x"}`, http.StatusForbidden},
		{"full cannot list tokens", full, http.MethodGet, "/api/v1/tokens", "", http.StatusForbidden},
		{"full cannot change the password", full, http.MethodPost, "/api/v1/password", `{"password":"another-long-password"}`, http.StatusForbidden},
		{"made up", store.APITokenPrefix + "nope", http.MethodGet, "/api/v1/jobs", "", http.StatusUnauthorized},
		{"bad access", session, http.MethodPost, "/api/v1/tokens", `{"name":"x","access":"admin"}`, http.StatusBadRequest},
	} {
		if rec := ts.authed(t, tc.token, tc.method, tc.path, tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

func TestAPITokenStopsWorking(t *testing.T) {
	ts := newTestServer(t)
	session := ts.login(t)
	works := func(token string) bool {
		return ts.authed(t, token, http.MethodGet, "/api/v1/jobs", "").Code == http.StatusOK
	}

	revoked, details := ts.newToken(t, session, `{"name":"a"}`)
	expired, old := ts.newToken(t, session, `{"name":"b"}`)
	kept, _ := ts.newToken(t, session, `{"name":"c"}`)
	if !works(revoked) || !works(expired) || !works(kept) {
		t.Fatal("a new token does not work")
	}
	if rec := ts.authed(t, session, http.MethodDelete, "/api/v1/tokens/"+itoa(details.ID), ""); rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if _, err := ts.store.DB().Exec(`UPDATE api_tokens SET expires_at = '2026-01-01T00:00:00Z' WHERE id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}
	if works(revoked) || works(expired) || !works(kept) {
		t.Errorf("revoked %v, expired %v, kept %v", works(revoked), works(expired), works(kept))
	}

	// A new password locks out whoever held a credential, tokens included.
	if rec := ts.authed(t, session, http.MethodPost, "/api/v1/password", `{"password":"another-long-password"}`); rec.Code != http.StatusOK {
		t.Fatalf("password: %d %s", rec.Code, rec.Body.String())
	}
	if works(kept) {
		t.Error("a token outlived the password")
	}
}

// The token is in the page that answers the form, and nowhere else: not in the
// database, a cookie, the redirect or a later page.
func TestAPITokenIsShownOnce(t *testing.T) {
	ts := newTestServer(t)
	session := ts.login(t)
	form := url.Values{"name": {"deploy"}, "access": {"read"}, "expires_in_days": {"30"}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tokens", strings.NewReader(form.Encode()))
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+session)
	rec := ts.do(req)
	page := rec.Body.String()
	at := strings.Index(page, store.APITokenPrefix)
	if rec.Code != http.StatusOK || at < 0 {
		t.Fatalf("the page does not show the token: %d", rec.Code)
	}
	token := page[at : at+len(store.APITokenPrefix)+43]
	if ts.authed(t, token, http.MethodGet, "/api/v1/jobs", "").Code != http.StatusOK {
		t.Fatalf("the token on the page does not work: %q", token)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(strings.Join(rec.Header().Values("Set-Cookie"), ";"), token) {
		t.Errorf("headers: %v", rec.Header())
	}

	again := htmlReq(http.MethodGet, "/settings/tokens")
	again.Header.Set("Authorization", "Bearer "+session)
	if body := ts.do(again).Body.String(); strings.Contains(body, token) || !strings.Contains(body, "deploy") {
		t.Error("the list should name the token and not show it")
	}
	var stored int
	ts.store.DB().QueryRow(`SELECT count(*) FROM api_tokens WHERE instr(token_hash, ?) > 0 OR instr(name, ?) > 0`, token, token).Scan(&stored)
	if stored != 0 {
		t.Error("the database has the token")
	}
}
