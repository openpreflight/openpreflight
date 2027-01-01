// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/web"
)

// rejections counts deliveries that failed the signature check, per App.
//
// They stay out of the database: anyone who knows the URL can send one, and the
// log must not be something a stranger can fill. In memory there is one entry
// per configured App. It is kept because a wrong webhook secret is the usual
// reason a new App "does nothing", and until now only the server log said so.
type rejections struct {
	mu    sync.Mutex
	byApp map[int64]web.Rejection
}

func (r *rejections) add(app store.GitHubApp) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byApp == nil {
		r.byApp = map[int64]web.Rejection{}
	}
	e := r.byApp[app.ID]
	r.byApp[app.ID] = web.Rejection{App: app.Name, Count: e.Count + 1, Last: time.Now().UTC()}
}

// accepted forgets an App's rejections once it sends a delivery with a good
// signature: the secret matches now.
func (r *rejections) accepted(appID int64) {
	r.mu.Lock()
	delete(r.byApp, appID)
	r.mu.Unlock()
}

func (r *rejections) list() []web.Rejection {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []web.Rejection{}
	for _, e := range r.byApp {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b web.Rejection) int { return strings.Compare(a.App, b.App) })
	return out
}

func (s *Server) loadDeliveries(r *http.Request) ([]store.Delivery, error) {
	q := r.URL.Query()
	return s.store.ListDeliveries(strings.TrimSpace(q.Get("outcome")), strings.TrimSpace(q.Get("repo")),
		atoiDefault(q.Get("limit"), 100))
}

func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request, _ store.User) {
	list, err := s.loadDeliveries(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": list, "rejected": s.rejected.list()})
}

func (s *Server) pageDeliveries(w http.ResponseWriter, r *http.Request, user store.User) {
	list, err := s.loadDeliveries(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	apps, err := s.store.ListGitHubApps()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := s.page(w, r, &user, "Webhook deliveries", "apps", map[string]any{
		"Deliveries": list,
		"Rejected":   s.rejected.list(),
		"Apps":       apps,
		"Outcome":    strings.TrimSpace(r.URL.Query().Get("outcome")),
		"Repo":       strings.TrimSpace(r.URL.Query().Get("repo")),
	})
	p.Crumbs = []web.Crumb{
		{Label: "GitHub Apps", Href: "/github-apps"},
		{Label: "Webhook deliveries"},
	}
	s.render(w, "deliveries", p)
}
