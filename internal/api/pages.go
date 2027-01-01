// SPDX-License-Identifier: Apache-2.0

package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openpreflight/openpreflight/internal/coolify"
	"github.com/openpreflight/openpreflight/internal/executor"
	"github.com/openpreflight/openpreflight/internal/githubapp"
	"github.com/openpreflight/openpreflight/internal/logs"
	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/web"
	"github.com/openpreflight/openpreflight/internal/web/pages"
)

func (s *Server) pageDashboard(w http.ResponseWriter, r *http.Request, user store.User) {
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	instances, err := s.store.ListCoolifyInstances()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	apps, err := s.store.ListGitHubApps()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	bindings, err := s.store.ListBindings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	inflight, err := s.store.ListInFlight()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	jobs, err := s.store.ListJobs(store.JobList{Limit: 8})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	recent, err := s.store.ListJobs(store.JobList{Limit: 100})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	daily, err := s.store.DailyJobCounts(14, time.Now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	latest := latestJobByRepo(recent)
	enabled := 0
	var cards []web.DashRepo
	for _, b := range bindings {
		if b.Enabled {
			enabled++
			if len(cards) < 12 {
				cards = append(cards, web.DashRepo{ID: b.ID, Repo: b.Repo, LastJob: latest[b.Repo]})
			}
		}
	}
	// The setup card tracks the whole arc, not just configuration: an install
	// with every box ticked and no green check is not finished, and an install
	// that has been running for a year should not still be shown instructions.
	ranAny, passedAny := false, false
	for _, j := range recent {
		ranAny = true
		if j.Status == store.JobSuccess {
			passedAny = true
			break
		}
	}
	s.render(w, "dashboard", live(s.page(w, r, &user, "Overview", "home", map[string]any{
		"RanAny":          ranAny,
		"PassedAny":       passedAny,
		"Settings":        settings,
		"Coolify":         instances,
		"Apps":            apps,
		"Bindings":        bindings,
		"EnabledBindings": enabled,
		"Jobs":            jobs,
		"Recent":          recent,
		"InFlight":        inflight,
		"RepoCards":       cards,
		"Daily":           daily,
	})))
}

func (s *Server) pageSettings(w http.ResponseWriter, r *http.Request, user store.User) {
	s.renderSettings(w, r, user, "configuration", "Settings", nil)
}

func (s *Server) pageSettingsRunner(w http.ResponseWriter, r *http.Request, user store.User) {
	s.renderSettings(w, r, user, "runner", "Runner", []web.Crumb{
		{Label: "Settings", Href: "/settings"},
		{Label: "Runner"},
	})
}

func (s *Server) pageSettingsLogs(w http.ResponseWriter, r *http.Request, user store.User) {
	s.renderSettings(w, r, user, "logs", "Logs", []web.Crumb{
		{Label: "Settings", Href: "/settings"},
		{Label: "Logs"},
	})
}

func (s *Server) pageSettingsNotifications(w http.ResponseWriter, r *http.Request, user store.User) {
	s.renderSettings(w, r, user, "notifications", "Notifications", []web.Crumb{
		{Label: "Settings", Href: "/settings"},
		{Label: "Notifications"},
	})
}

func (s *Server) pageSettingsAdmin(w http.ResponseWriter, r *http.Request, user store.User) {
	s.renderSettings(w, r, user, "admin", "Admin", []web.Crumb{
		{Label: "Settings", Href: "/settings"},
		{Label: "Admin"},
	})
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, user store.User, section, title string, crumbs []web.Crumb) {
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	hookHost, err := s.webhookHost()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := s.page(w, r, &user, title, "settings", map[string]any{
		"WebhookHost":     hookHost,
		"Settings":        settings,
		"DockerAvailable": s.dockerAvailable(),
		"DockerHost":      s.cfg.DockerHost,
		"Section":         section,
	})
	p.Crumbs = crumbs
	s.render(w, "settings", p)
}

func (s *Server) pageCoolify(w http.ResponseWriter, r *http.Request, user store.User) {
	instances, err := s.store.ListCoolifyInstances()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := map[string]any{"Instances": instances}

	if raw := r.URL.Query().Get("edit"); raw != "" {
		id, _ := strconv.ParseInt(raw, 10, 64)
		if inst, err := s.store.CoolifyInstance(id); err == nil {
			data["Edit"] = inst
		}
	}

	// ?inspect=N fetches that instance's servers and connectors server-side, so
	// the page needs no JavaScript.
	if raw := r.URL.Query().Get("inspect"); raw != "" {
		id, convErr := strconv.ParseInt(raw, 10, 64)
		if convErr != nil {
			s.badRequest(w, r, errors.New("invalid instance id"))
			return
		}
		inst, err := s.store.CoolifyInstance(id)
		if err != nil {
			s.notFound(w, r, err)
			return
		}
		data["Inspect"] = inst
		client, _, err := s.coolifyClient(id)
		if err != nil {
			data["InspectError"] = err.Error()
		} else {
			var problems []string
			servers, err := client.Servers(r.Context())
			if err != nil {
				problems = append(problems, err.Error())
			} else {
				data["Servers"] = servers
			}
			connectors, err := client.GitHubApps(r.Context())
			if err != nil {
				problems = append(problems, err.Error())
			} else {
				data["Connectors"] = connectors
			}
			if len(problems) > 0 {
				data["InspectError"] = joinComma(problems)
			}
		}
	}
	s.render(w, "coolify", s.page(w, r, &user, "Coolify", "coolify", data))
}

func (s *Server) pageGitHubApps(w http.ResponseWriter, r *http.Request, user store.User) {
	if raw := r.URL.Query().Get("edit"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err == nil && id > 0 {
			http.Redirect(w, r, "/github-apps/"+strconv.FormatInt(id, 10)+"/edit", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/github-apps", http.StatusSeeOther)
		return
	}
	apps, err := s.store.ListGitHubApps()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := map[string]any{"Apps": apps, "Settings": settings}

	if raw := r.URL.Query().Get("inspect"); raw != "" {
		id, convErr := strconv.ParseInt(raw, 10, 64)
		if convErr != nil {
			s.badRequest(w, r, errors.New("invalid app id"))
			return
		}
		app, err := s.store.GitHubApp(id)
		if err != nil {
			s.notFound(w, r, err)
			return
		}
		data["Inspect"] = app
		installs, repos, err := s.loadAppRepos(r.Context(), id)
		if err != nil {
			data["InspectError"] = err.Error()
		} else {
			data["Installations"] = installs
			data["Repos"] = repos
		}
	}
	s.render(w, "githubapps", s.page(w, r, &user, "GitHub Apps", "apps", data))
}

func (s *Server) pageGitHubAppsNew(w http.ResponseWriter, r *http.Request, user store.User) {
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := s.page(w, r, &user, "Add an App", "apps", map[string]any{"Settings": settings})
	p.Crumbs = []web.Crumb{
		{Label: "GitHub Apps", Href: "/github-apps"},
		{Label: "New"},
	}
	s.render(w, "githubapps-edit", p)
}

func (s *Server) pageGitHubAppsEdit(w http.ResponseWriter, r *http.Request, user store.User) {
	id, err := pathID(r)
	if err != nil {
		http.Redirect(w, r, "/github-apps", http.StatusSeeOther)
		return
	}
	app, err := s.store.GitHubApp(id)
	if err != nil {
		http.Redirect(w, r, "/github-apps", http.StatusSeeOther)
		return
	}
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := s.page(w, r, &user, "Edit App", "apps", map[string]any{
		"Settings": settings,
		"Edit":     app,
	})
	p.Crumbs = []web.Crumb{
		{Label: "GitHub Apps", Href: "/github-apps"},
		{Label: app.Name},
	}
	s.render(w, "githubapps-edit", p)
}

func latestJobByRepo(jobs []store.Job) map[string]store.Job {
	out := map[string]store.Job{}
	for _, j := range jobs {
		if _, ok := out[j.Repo]; !ok {
			out[j.Repo] = j
		}
	}
	return out
}

func (s *Server) pageRepos(w http.ResponseWriter, r *http.Request, user store.User) {
	if raw := r.URL.Query().Get("edit"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err == nil && id > 0 {
			http.Redirect(w, r, "/repos/"+strconv.FormatInt(id, 10)+"/edit", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/repos", http.StatusSeeOther)
		return
	}
	base, ok := s.loadReposBase(w, r)
	if !ok {
		return
	}
	s.render(w, "repos", live(s.page(w, r, &user, "Repos", "repos", base.data)))
}

// pageRepo is one repository's page. /repos is a management list and
// /repos/{id}/edit is a form; neither answers "what has this repo been doing",
// which is the question an operator actually arrives with.
func (s *Server) pageRepo(w http.ResponseWriter, r *http.Request, user store.User) {
	id, err := pathID(r)
	if err != nil {
		http.Redirect(w, r, "/repos", http.StatusSeeOther)
		return
	}
	binding, err := s.store.Binding(id)
	if err != nil {
		// Matches pageReposEdit and pageGitHubAppsEdit: a stale or guessed id on
		// an HTML page lands back on the list rather than a dead end.
		http.Redirect(w, r, "/repos", http.StatusSeeOther)
		return
	}
	jobs, err := s.store.ListJobs(store.JobList{Repo: binding.Repo, Limit: 20})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	last := store.Job{}
	if len(jobs) > 0 {
		last = jobs[0]
	}
	secrets, err := s.store.ListBindingSecrets(binding.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := s.page(w, r, &user, binding.Repo, "repos", map[string]any{
		"Binding": binding,
		"Secrets": secrets,
		"Jobs":    jobs,
		"Job":     last,
	})
	p.Crumbs = []web.Crumb{
		{Label: "Repos", Href: "/repos"},
		{Label: binding.Repo},
	}
	s.render(w, "repo", live(p))
}

// live has a page update in place while a job is in flight.
func live(p web.Page) web.Page {
	if p.InFlightCount > 0 {
		p.LiveSeconds = 5
	}
	return p
}

// pageRepoResolve is the dry run an operator can read: what this repository
// would do on a ref, without pushing a commit to find out.
//
// A GET rather than a form POST. It has no effect on GitHub and none on the
// database — it spends a clone and throws it away — so it is a link, with no
// CSRF token to thread through and a URL an operator can bookmark per ref.
func (s *Server) pageRepoResolve(w http.ResponseWriter, r *http.Request, user store.User) {
	id, err := pathID(r)
	if err != nil {
		http.Redirect(w, r, "/repos", http.StatusSeeOther)
		return
	}
	binding, err := s.store.Binding(id)
	if err != nil {
		http.Redirect(w, r, "/repos", http.StatusSeeOther)
		return
	}
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	data := map[string]any{"Binding": binding, "Ref": ref}
	// A dry run reaches GitHub and clones, so it can fail for reasons that have
	// nothing to do with the configuration. Render the failure on the page
	// instead of a 500: the operator came here to diagnose something.
	if res, err := s.resolveBinding(r.Context(), id, ref); err != nil {
		data["Error"] = err.Error()
	} else {
		data["Resolution"] = res
		data["Ref"] = res.Ref
	}
	p := s.page(w, r, &user, "Dry run - "+binding.Repo, "repos", data)
	p.Crumbs = []web.Crumb{
		{Label: "Repos", Href: "/repos"},
		{Label: binding.Repo, Href: "/repos/" + strconv.FormatInt(binding.ID, 10)},
		{Label: "Dry run"},
	}
	s.render(w, "repo-resolve", p)
}

func (s *Server) pageReposPick(w http.ResponseWriter, r *http.Request, user store.User) {
	base, ok := s.loadReposBase(w, r)
	if !ok {
		return
	}
	data := base.data
	selectedApp := int64(0)
	if raw := r.URL.Query().Get("app_id"); raw != "" {
		selectedApp, _ = strconv.ParseInt(raw, 10, 64)
	}
	selectedCoolify := int64(0)
	if raw := r.URL.Query().Get("coolify_id"); raw != "" {
		selectedCoolify, _ = strconv.ParseInt(raw, 10, 64)
	}
	data["SelectedAppID"] = selectedApp
	data["SelectedCoolifyID"] = selectedCoolify

	// Load the picker only once an App is chosen: it is the App that must be
	// able to see the repo, whichever list the names come from.
	if selectedApp != 0 {
		bound := map[string]bool{}
		for _, b := range base.bindings {
			if b.GitHubAppID == selectedApp {
				bound[b.Repo] = true
			}
		}
		var picker []web.PickerRepo
		if selectedCoolify != 0 {
			repos, err := s.loadCoolifyRepos(r.Context(), selectedCoolify)
			if err != nil {
				data["PickerError"] = err.Error()
			}
			picker = pickerFromCoolify(repos, bound)
		} else {
			_, repos, err := s.loadAppRepos(r.Context(), selectedApp)
			if err != nil {
				data["PickerError"] = err.Error()
			}
			picker = pickerFromGitHub(repos, bound)
		}
		// Bound repos the list no longer contains still need a checkbox, or
		// saving the form would silently unbind them.
		for repo := range bound {
			if !containsRepo(picker, repo) {
				picker = append(picker, web.PickerRepo{FullName: repo, Bound: true})
			}
		}
		sort.Slice(picker, func(i, j int) bool { return picker[i].FullName < picker[j].FullName })
		data["PickerRepos"] = picker
	}

	p := s.page(w, r, &user, "Pick repositories", "repos", data)
	p.Crumbs = []web.Crumb{
		{Label: "Repos", Href: "/repos"},
		{Label: "Pick"},
	}
	s.render(w, "repos-pick", p)
}

func (s *Server) pageReposNew(w http.ResponseWriter, r *http.Request, user store.User) {
	base, ok := s.loadReposBase(w, r)
	if !ok {
		return
	}
	p := s.page(w, r, &user, "Add a repository", "repos", base.data)
	p.Crumbs = []web.Crumb{
		{Label: "Repos", Href: "/repos"},
		{Label: "New"},
	}
	s.render(w, "repos-edit", p)
}

func (s *Server) pageReposEdit(w http.ResponseWriter, r *http.Request, user store.User) {
	id, err := pathID(r)
	if err != nil {
		http.Redirect(w, r, "/repos", http.StatusSeeOther)
		return
	}
	b, err := s.store.Binding(id)
	if err != nil {
		http.Redirect(w, r, "/repos", http.StatusSeeOther)
		return
	}
	base, ok := s.loadReposBase(w, r)
	if !ok {
		return
	}
	data := base.data
	data["Edit"] = b
	p := s.page(w, r, &user, "Edit binding", "repos", data)
	p.Crumbs = []web.Crumb{
		{Label: "Repos", Href: "/repos"},
		{Label: b.Repo},
	}
	s.render(w, "repos-edit", p)
}

type reposBase struct {
	bindings []store.RepoBinding
	data     map[string]any
}

func (s *Server) loadReposBase(w http.ResponseWriter, r *http.Request) (reposBase, bool) {
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return reposBase{}, false
	}
	apps, err := s.store.ListGitHubApps()
	if err != nil {
		s.fail(w, r, err)
		return reposBase{}, false
	}
	instances, err := s.store.ListCoolifyInstances()
	if err != nil {
		s.fail(w, r, err)
		return reposBase{}, false
	}
	bindings, err := s.store.ListBindings()
	if err != nil {
		s.fail(w, r, err)
		return reposBase{}, false
	}

	appNames := map[int64]string{}
	for _, a := range apps {
		appNames[a.ID] = a.Name
	}
	instNames := map[int64]string{}
	for _, i := range instances {
		instNames[i.ID] = i.Name
	}
	recent, err := s.store.ListJobs(store.JobList{Limit: 100})
	if err != nil {
		s.fail(w, r, err)
		return reposBase{}, false
	}
	latest, history := latestJobByRepo(recent), pages.RepoHistory(recent)
	rows := make([]web.BindingRow, 0, len(bindings))
	for _, b := range bindings {
		rows = append(rows, web.BindingRow{
			Binding:     b,
			AppName:     cmp.Or(appNames[b.GitHubAppID], "(deleted app)"),
			CoolifyName: instNames[b.CoolifyInstanceID],
			LastJob:     latest[b.Repo],
			Recent:      history[b.Repo],
		})
	}

	return reposBase{
		bindings: bindings,
		data: map[string]any{
			"Settings":  settings,
			"Apps":      apps,
			"Instances": instances,
			"Bindings":  rows,
		},
	}, true
}

func pickerFromCoolify(repos []coolify.Repository, bound map[string]bool) []web.PickerRepo {
	out := make([]web.PickerRepo, 0, len(repos))
	for _, r := range repos {
		out = append(out, web.PickerRepo{FullName: r.FullName, Private: r.Private, Bound: bound[r.FullName]})
	}
	return out
}

func pickerFromGitHub(repos []githubapp.Repository, bound map[string]bool) []web.PickerRepo {
	out := make([]web.PickerRepo, 0, len(repos))
	for _, r := range repos {
		if r.Archived {
			continue
		}
		out = append(out, web.PickerRepo{FullName: r.FullName, Private: r.Private, Bound: bound[r.FullName]})
	}
	return out
}

func containsRepo(list []web.PickerRepo, name string) bool {
	for _, r := range list {
		if r.FullName == name {
			return true
		}
	}
	return false
}

func (s *Server) pageJobs(w http.ResponseWriter, r *http.Request, user store.User) {
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The page shows 25 rows unless asked for more; the JSON API keeps its
	// own default of 100.
	if r.URL.Query().Get("limit") == "" {
		q := r.URL.Query()
		q.Set("limit", "25")
		r.URL.RawQuery = q.Encode()
	}
	jobs, f, ok := s.loadJobs(w, r)
	if !ok {
		return
	}
	total, err := s.store.CountJobs(f)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, "jobs", live(s.page(w, r, &user, "Jobs", "jobs", map[string]any{
		"Settings": settings,
		"Total":    total,
		"Jobs":     jobs,
		"Repo":     f.Repo,
		"Status":   f.Status,
		"Limit":    f.Limit,
		"Offset":   f.Offset,
	})))
}

// pageRun is the details_url target. GitHub never fetches it — the reader's
// browser does — so it is session-gated unless the binding opted into shareable
// logs (AUDIT.md).
func (s *Server) pageRun(w http.ResponseWriter, r *http.Request) {
	job, err := s.store.Job(r.PathValue("id"))
	if err != nil {
		// Do not confirm whether an id exists to an anonymous caller.
		w.WriteHeader(http.StatusNotFound)
		s.render(w, "error", s.page(w, r, nil, "Not found", "", map[string]string{
			"Heading": "No such job",
			"Message": "That job does not exist, or its logs have been pruned.",
		}))
		return
	}
	user, _, authed := s.authenticate(r)
	if !authed && !job.ShareableLogs {
		if wantsJSON(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	body, err := logs.Read(s.cfg.LogDir(), job.ID)
	if err != nil {
		s.log.Error("read log", "job", job.ID, "error", err)
	}
	var steps []executor.Result
	if job.StepsJSON != "" {
		json.Unmarshal([]byte(job.StepsJSON), &steps)
	}

	var pageUser *store.User
	if authed {
		pageUser = &user
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"job": job, "steps": steps, "log": body})
		return
	}
	p := s.page(w, r, pageUser, job.Repo, "jobs", map[string]any{
		"Job":       job,
		"Steps":     steps,
		"Log":       body,
		"Shared":    !authed,
		"CommitURL": githubCommitURL(job, s.appAPIURL(job.GitHubAppID)),
	})
	if authed {
		sha := job.SHA
		if len(sha) > 8 {
			sha = sha[:8]
		}
		p.Crumbs = []web.Crumb{
			{Label: "Jobs", Href: "/jobs"},
			{Label: job.Repo},
			{Label: sha},
		}
	}
	if job.InFlight() {
		p.RefreshSeconds = 3
	}
	s.render(w, "run", p)
}

// appAPIURL is the GitHub API base for the App that owns a job. Missing Apps
// (deleted after the job ran) return "" which githubCommitURL treats as github.com.
func (s *Server) appAPIURL(appID int64) string {
	if appID == 0 {
		return ""
	}
	app, err := s.store.GitHubApp(appID)
	if err != nil {
		return ""
	}
	return app.APIURL
}

// githubCommitURL links a SHA on github.com only. GitHub Enterprise hosts are
// left as plain text because the HTML URL is not the API URL.
func githubCommitURL(job store.Job, apiURL string) string {
	if job.Repo == "" || job.SHA == "" {
		return ""
	}
	apiURL = strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if apiURL != "" && apiURL != "https://api.github.com" {
		return ""
	}
	return "https://github.com/" + job.Repo + "/commit/" + job.SHA
}
