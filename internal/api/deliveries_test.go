// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/web"
)

type deliveryLog struct {
	Deliveries []store.Delivery `json:"deliveries"`
	Rejected   []web.Rejection  `json:"rejected"`
}

func (ts *testServer) deliveries(t *testing.T, token, query string) deliveryLog {
	t.Helper()
	rec := ts.authed(t, token, http.MethodGet, "/api/v1/deliveries"+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("deliveries: %d %s", rec.Code, rec.Body.String())
	}
	var out deliveryLog
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// "I pushed and nothing happened" has to have an answer for every way a
// delivery can end without a job.
func TestDeliveryLogSaysWhatHappened(t *testing.T) {
	ts := newTestServer(t)
	token := ts.login(t)
	ts.store.UpsertBinding(store.BindingInput{GitHubAppID: ts.app.ID, Repo: "acme/api", Enabled: true, Branches: "main"})

	ts.post(t, "ci", "ping", "d-ping", `{"zen":"x"}`)
	ts.post(t, "ci", "check_suite", "d-unbound", checkSuiteBody("acme/other", "aaa", "main"))
	ts.post(t, "ci", "check_suite", "d-branch", checkSuiteBody("acme/api", "aaa", "dev"))
	ts.post(t, "ci", "check_suite", "d-completed", checkSuiteBodyAction("acme/api", "aaa", "main", "completed"))
	ts.post(t, "ci", "check_suite", "d-run", checkSuiteBody("acme/api", "aaa", "main"))
	ts.post(t, "ci", "check_suite", "d-again", checkSuiteBody("acme/api", "aaa", "main"))
	ts.post(t, "ci", "check_suite", "d-broken", `{`)

	log := ts.deliveries(t, token, "")
	byID := map[string]store.Delivery{}
	for _, d := range log.Deliveries {
		byID[d.ID] = d
	}
	for id, want := range map[string]struct{ outcome, event, repo, reason string }{
		"d-ping":      {store.DeliveryPing, "ping", "", ""},
		"d-unbound":   {store.DeliveryIgnored, "check_suite.requested", "acme/other", "no enabled binding"},
		"d-branch":    {store.DeliveryIgnored, "check_suite.requested", "acme/api", "branch dev"},
		"d-completed": {store.DeliveryIgnored, "check_suite.completed", "acme/api", "not actionable"},
		"d-run":       {store.DeliveryQueued, "check_suite.requested", "acme/api", ""},
		"d-again":     {store.DeliveryDuplicate, "check_suite.requested", "acme/api", ""},
		"d-broken":    {store.DeliveryIgnored, "check_suite", "", "decode"},
	} {
		d, ok := byID[id]
		if !ok {
			t.Errorf("%s is not in the log", id)
			continue
		}
		if d.Outcome != want.outcome || d.Event != want.event || d.Repo != want.repo || !strings.Contains(d.Reason, want.reason) {
			t.Errorf("%s: %+v, want %+v", id, d, want)
		}
		if started := want.outcome == store.DeliveryQueued || want.outcome == store.DeliveryDuplicate; started != (d.JobID != "") {
			t.Errorf("%s: job id %q", id, d.JobID)
		}
	}
	if len(log.Deliveries) != 7 || log.Deliveries[0].ID != "d-broken" {
		t.Errorf("want 7 deliveries, newest first; got %d, first %+v", len(log.Deliveries), log.Deliveries[0])
	}
	if got := ts.deliveries(t, token, "?outcome=ignored&repo=ACME/api").Deliveries; len(got) != 2 {
		t.Errorf("filter: %d deliveries, want 2", len(got))
	}

	// Redeliver on GitHub sends the same id again. It is now the newest.
	ts.post(t, "ci", "ping", "d-ping", `{"zen":"x"}`)
	if got := ts.deliveries(t, token, "").Deliveries; len(got) != 7 || got[0].ID != "d-ping" {
		t.Errorf("after a redelivery: %d deliveries, first %q", len(got), got[0].ID)
	}

	req := htmlReq(http.MethodGet, "/deliveries")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := ts.do(req)
	if !strings.Contains(rec.Body.String(), "branch dev is not in this binding") {
		t.Error("the page does not show why a delivery was ignored")
	}
}

// A wrong webhook secret is the usual reason a new App does nothing. A stranger
// can send a bad signature too, so it must be counted and not stored.
func TestRefusedDeliveriesAreCountedNotStored(t *testing.T) {
	ts := newTestServer(t)
	token := ts.login(t)
	badSignature := func(r *http.Request) { r.Header.Set("X-Hub-Signature-256", "sha256=00") }
	for range 3 {
		ts.post(t, "ci", "ping", "d-bad", `{}`, badSignature)
	}
	ts.post(t, "no-such-app", "ping", "d-bad", `{}`, badSignature)

	log := ts.deliveries(t, token, "")
	if len(log.Deliveries) != 0 {
		t.Fatalf("unsigned deliveries were stored: %+v", log.Deliveries)
	}
	if len(log.Rejected) != 1 || log.Rejected[0].App != "ci" || log.Rejected[0].Count != 3 {
		t.Fatalf("rejected: %+v", log.Rejected)
	}

	// The secret is right now, so the warning has to go away.
	ts.post(t, "ci", "ping", "d-good", `{}`)
	if log := ts.deliveries(t, token, ""); len(log.Rejected) != 0 || len(log.Deliveries) != 1 {
		t.Fatalf("after a good delivery: %+v", log)
	}
}
