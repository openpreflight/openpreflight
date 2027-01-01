// SPDX-License-Identifier: Apache-2.0

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFailureWebhookIsWriteOnly(t *testing.T) {
	got := make(chan string, 1)
	status := http.StatusOK
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- string(b)
		w.WriteHeader(status)
	}))
	defer hook.Close()
	ts := newTestServer(t)
	token := ts.login(t)
	const path = "/api/v1/failure-webhook"

	if rec := ts.authed(t, token, http.MethodPost, path+"/test", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("test with no webhook: %d", rec.Code)
	}
	if rec := ts.authed(t, token, http.MethodPut, path, `{"url":"javascript:alert(1)"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad URL: %d", rec.Code)
	}
	if rec := ts.authed(t, token, http.MethodPut, path, `{"url":"`+hook.URL+`/services/the-token"}`); rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}

	// The URL is a credential: no reader gets it back.
	page := htmlReq(http.MethodGet, "/settings/notifications")
	page.Header.Set("Authorization", "Bearer "+token)
	host := strings.TrimPrefix(hook.URL, "http://")
	for name, body := range map[string]string{
		"api":      ts.authed(t, token, http.MethodGet, path, "").Body.String(),
		"settings": ts.authed(t, token, http.MethodGet, "/api/v1/settings", "").Body.String(),
		"page":     ts.do(page).Body.String(),
	} {
		if strings.Contains(body, "the-token") {
			t.Errorf("%s shows the webhook URL", name)
		}
		if name != "settings" && !strings.Contains(body, host) {
			t.Errorf("%s does not say where the webhook goes", name)
		}
	}

	if rec := ts.authed(t, token, http.MethodPost, path+"/test", ""); rec.Code != http.StatusOK || !strings.Contains(<-got, "Test from openpreflight") {
		t.Errorf("test: %d %s", rec.Code, rec.Body.String())
	}
	status = http.StatusForbidden
	if rec := ts.authed(t, token, http.MethodPost, path+"/test", ""); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "403") {
		t.Errorf("a refused test: %d %s", rec.Code, rec.Body.String())
	}

	if rec := ts.authed(t, token, http.MethodDelete, path, ""); rec.Code != http.StatusOK {
		t.Errorf("delete: %d", rec.Code)
	}
	if u, err := ts.store.FailureWebhook(); err != nil || u != "" {
		t.Errorf("after delete: %q %v", u, err)
	}
}
