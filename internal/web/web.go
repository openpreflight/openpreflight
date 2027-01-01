// SPDX-License-Identifier: Apache-2.0

// Package web is the configurator HTML layer: page data, helpers, and the
// compiled Tailwind stylesheet. Markup lives in layouts/ and pages/ as templ.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openpreflight/openpreflight/internal/store"
)

//go:generate npm run css

//go:embed assets/css/output.css
var outputCSS string

// CSSURL is the stylesheet's address, versioned by its content: the file is
// cached for an hour, and an upgrade must not leave the new markup styled by
// the old CSS until that hour is up.
var CSSURL = func() string {
	sum := sha256.Sum256([]byte(outputCSS))
	return "/assets/css/output.css?v=" + hex.EncodeToString(sum[:6])
}()

//go:embed assets/js/app.js
var appJS []byte

// AppJSURL is the app script's address, versioned like CSSURL.
var AppJSURL = func() string {
	sum := sha256.Sum256(appJS)
	return "/assets/js/app.js?v=" + hex.EncodeToString(sum[:6])
}()

//go:embed assets/fonts/*.woff2
var fonts embed.FS

//go:embed assets/brand/logo.svg
var brandLogo []byte

// Crumb is one breadcrumb. Empty Href means the current page.
type Crumb struct {
	Label string
	Href  string
}

// Page is the data every view receives.
type Page struct {
	Title     string
	Nav       string
	User      *store.User
	Flash     string
	FlashKind string // ok | warn | err
	CSRFToken string
	Data      any
	Narrow    bool // login / setup: narrower main column
	// RefreshSeconds is how often the page updates in place. Without the app
	// script the whole page reloads, so it is for pages with no form to lose;
	// LiveSeconds is the same without that fallback.
	RefreshSeconds   int
	LiveSeconds      int
	InFlightCount    int
	DockerAvailable  bool
	DockerHost       string
	Crumbs           []Crumb
	SidebarCollapsed bool
}

// CheckCSS lets api.New fail closed if the stylesheet was not compiled into
// the binary.
func CheckCSS() error {
	if len(outputCSS) < 500 {
		return fmt.Errorf("web: embedded CSS is empty; from internal/web run: npm install && npm run css")
	}
	return nil
}

// CSSHandler serves the compiled stylesheet.
func CSSHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		io.WriteString(w, outputCSS)
	})
}

// AppJSHandler serves the app's own script.
func AppJSHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(appJS))
	})
}

// FontHandler serves the two typefaces of the UI. A font file never changes
// under its name.
func FontHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := fonts.ReadFile("assets/fonts/" + r.PathValue("file"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "font/woff2")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Write(b)
	})
}

// LogoHandler serves the OpenPreflight status-quad mark. Login and setup need it
// before a session exists.
func LogoHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(brandLogo)
	})
}

// DashRepo is one repo card on the dashboard.
type DashRepo struct {
	ID      int64
	Repo    string
	LastJob store.Job
}

// BindingRow pairs a binding with the names it references, so the template does
// not have to look them up.
type BindingRow struct {
	Binding     store.RepoBinding
	AppName     string
	CoolifyName string
	LastJob     store.Job
	Recent      []store.Job // the last ten that ended, oldest first
}

// PickerRepo is one row of the repo picker.
type PickerRepo struct {
	FullName string
	Private  bool
	Bound    bool
}

// ShortSHA is the first 8 characters of a commit, or the whole string if shorter.
func ShortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// WebhookURL builds the value the user pastes into the GitHub App.
func WebhookURL(base, slug string) string {
	base = strings.TrimRight(base, "/")
	if base == "" {
		return "(set the public base URL) /webhook/" + slug
	}
	return base + "/webhook/" + slug
}

// Ago renders a coarse relative time; the exact instant is rarely what a
// configurator page needs.
func Ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < 0:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// HumanDuration formats a step or job wall time.
func HumanDuration(d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	if d < time.Second {
		// A step can finish in milliseconds; rounding would print "0s".
		return "<1s"
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// JobStatusLabel is the operator-facing word for a job row.
func JobStatusLabel(j store.Job) string {
	switch j.Status {
	case store.JobSuccess:
		return "passed"
	case store.JobFailure:
		return "failed"
	case store.JobError:
		return "error"
	case store.JobInProgress:
		return "running"
	case store.JobQueued:
		return "queued"
	case store.JobCancelled:
		return "cancelled"
	case store.JobSkipped:
		return "skipped"
	default:
		return j.Status
	}
}

// Rejection is how many deliveries to one App failed the signature check.
type Rejection struct {
	App   string    `json:"app"`
	Count int       `json:"count"`
	Last  time.Time `json:"last"`
}
