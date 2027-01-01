// SPDX-License-Identifier: Apache-2.0

package queue

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openpreflight/openpreflight/internal/notify"
	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/testsupport"
)

func TestRunnerNotifiesAFailure(t *testing.T) {
	for _, tc := range []struct {
		name, pipeline, conclusion, step string
	}{
		{"failed step", "install: true\ntest: exit 3\n", "failure", "test"},
		{"timed out", "timeout: 1s\ntest: sleep 30\n", "timed_out", "test"},
		{"passed", "test: true\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := make(chan notify.Message, 4)
			hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var m notify.Message
				json.NewDecoder(r.Body).Decode(&m)
				got <- m
			}))
			defer hook.Close()

			h := newHarness(t)
			if err := h.store.SetFailureWebhook(hook.URL); err != nil {
				t.Fatal(err)
			}
			sha := testsupport.NewRepo(t, h.repos, "acme/api", map[string]string{".ci.yml": tc.pipeline})
			b := h.binding(t, store.BindingInput{Repo: "acme/api", Enabled: true})
			job := h.runOne(t, store.JobInput{
				BindingID: b.ID, GitHubAppID: h.app.ID, Repo: "acme/api", SHA: sha, Ref: "main", InstallationID: 101,
			})

			if tc.conclusion == "" {
				select {
				case m := <-got:
					t.Fatalf("a %s job was reported: %+v", job.Status, m)
				case <-time.After(300 * time.Millisecond):
				}
				return
			}
			select {
			case m := <-got:
				if m.Event != notify.EventFailed || m.Job != job.ID || m.Repo != "acme/api" || m.SHA != sha ||
					m.Conclusion != tc.conclusion || m.Step != tc.step ||
					m.URL != "https://ci.example.com/runs/"+job.ID || !strings.Contains(m.Text, m.URL) {
					t.Errorf("message %+v", m)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no message for a job that ended %q %q", job.Status, job.Conclusion)
			}
		})
	}
}
