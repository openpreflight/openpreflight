# Changelog

All notable changes to this project are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added

- **AI agents can start runs and read results.** The server speaks the Model
  Context Protocol (MCP) at `/mcp`, so an agent in Paperclip, Claude Code or
  another MCP client can find a commit's run, read its log, see why a push did
  not start a run, run a branch and re-run a commit. It needs an API token;
  there are no tools for settings, secrets or tokens.
- **An API token that can only read and start runs** (`"access": "run"`), for an
  agent or a script. Before, a token that could start a run could also change
  the commands that run on the server.
- `GET /api/v1/jobs` takes `sha`, a commit id or the start of one.

### Upgrade

No action required. Migration `0019_run_tokens` adds a column on first boot.
Existing tokens keep their access.

## [2.6.0] - 2027-01-02

### Added

- **A waiting job shows on GitHub as queued.** When every job slot is busy, the
  commit now gets its Check Run right away, with the status `queued`. Before,
  GitHub showed nothing until the job started. The job uses the same Check Run
  when it starts, and a job cancelled while it waits completes it.
- **Run every job in Docker.** A job with no `runtime:` runs as a process on the
  server, where its code, or a package it installs, can read the server's
  database and use its Docker engine. Settings → Runner → **Run every job in
  Docker** (`docker_only`) gives such a job the image in `default_runtime`. If
  Docker is not reachable, the job fails and does not run on the server. It is
  off until you turn it on, and recommended for every server with Docker.
- **Secrets for a repository's jobs.** Set them on the repository page or with
  `PUT /api/v1/bindings/{id}/secrets`; each one is an environment variable in
  every step. Values are encrypted in the database, cannot be read back, show
  as `***` in the log and on GitHub, and are never given to a fork pull
  request.
- **Limits for a Docker job.** Settings → Runner sets how much memory, CPU and
  how many processes one job may use, so a bad build cannot take the server
  down. Memory and CPU are off until you set them.
- **Run now.** Run the newest commit of a branch without a push, from the
  repository page or with `POST /api/v1/bindings/{id}/run`. It ignores the
  branch list and the path filter, and it takes a branch only, so a fork's
  commit cannot run this way.
- **A log of webhook deliveries.** GitHub Apps → Webhook deliveries, or
  `GET /api/v1/deliveries`, shows what GitHub sent and why a push did not start
  a run. It also says when an App's deliveries fail the signature check.
- **A webhook for failed jobs.** Settings → Notifications posts to one Slack,
  Discord or JSON webhook when a job fails or times out. The URL is encrypted
  and is not shown again.
- **API tokens.** Settings → API tokens makes a token for a script: read only
  or full access, with an expiry date, shown once and revocable. A token cannot
  make tokens or change the password. A password change revokes every token.
- **A dependency cache, per repository and off by default.** npm, Yarn 1, pip
  and Go keep their downloads between jobs, and `CI_CACHE_DIR` is there for the
  rest. Fork pull requests neither read nor write it. Settings → Runner limits
  its size, 2 GiB unless you change it.
- **A log viewer on the run page.** The log is split into its steps, and a
  failed run opens at the step that failed, with the error lines marked. Each
  line has a link, and the whole log can be copied or downloaded.
- **Quick search.** ⌘K, or Ctrl K, finds a page, a repository or a recent run.
- **Run times on the repository page.** A bar for each recent run shows its
  time and its result.

### Changed

- **A new look for the admin UI.** Flat cards, one icon for each state, and
  less repetition on the Overview, Jobs, Repos and repository pages. The state
  filter on Jobs is now a row of tabs, and a switch turns a repository on or
  off. The fonts (Inter and JetBrains Mono, 91 KB) come from the server itself.
- **Pages update in place while a job runs.** Overview, Jobs, Repos and the
  repository page did not update; the run page reloaded whole.
- **A Docker job can have at most 4096 processes.** There was no limit before,
  so a fork bomb in one job could take the server down. This applies to
  existing servers from the first start. Normal builds stay far below it; a job
  that reaches it fails with errors such as `Resource temporarily unavailable`.
  Change it in Settings → Runner (`job_pids_limit`), where 0 turns it off. Jobs
  that run as a process on the server are not affected.

### Fixed

- **The Repos count on Overview does not call a repository passing** because a
  new run has started after the failed one.

### Upgrade

No configuration change is needed, unless a Docker job needs more than 4096
processes at once: then raise `job_pids_limit`, or set it to 0.

Migrations run on first boot:

- `0012_binding_secrets` and `0016_api_tokens` each add a table.
- `0013_job_limits`, `0014_webhook_log`, `0015_failure_webhook`,
  `0017_dependency_cache` and `0018_docker_only` add columns.

## [2.5.1] - 2027-01-01

### Security

- **Built with Go 1.27.5**, which fixes six standard library
  vulnerabilities that `govulncheck` reports as reachable from the server:
  GO-2026-7037, 7038, 7039, 7049, 7051 and 7052.
- **Re-run keeps a fork pull request a fork.** Re-run in the UI or the API
  dropped the fork flag, so re-running a fork pull request, also one that was
  skipped because forks are off, ran its code as a process on the server and
  not in Docker. A re-run now goes through the same fork settings as the
  webhook. The runner also refuses a fork job that has no image to run in.
  Re-runs recorded before this release are marked as forks again.
- **A fork pull request cannot cancel another branch's job.** A fork whose
  branch had the same name as one of yours, for example `main`, cancelled the
  job that was running for it. It now replaces only jobs of its own pull
  request.

### Fixed

- **A live log is live.** The server held the log back until 4 KB had built up
  or the job ended, so a quiet step showed nothing while it ran.
- **A timed-out or cancelled job completes its Check Run.** When the timeout
  came from the settings or the binding, or when the job was cancelled,
  superseded or stopped by a shutdown, the Check Run stayed in progress on
  GitHub, and a required check never got a result.
- **Re-run supersedes the run in flight** for the same commit, like Re-run on
  GitHub. Before, the commit got two live runs.
- **A short GitHub outage no longer loses a result.** One failed call could
  fail a job before it ran, or leave a passing commit with a check in progress
  forever. The server now tries each Check Run call four times, and keeps
  trying to report a finished job for about four hours.
- **`timeout:` in the pipeline file can be longer than the default.** The job
  still stopped at the timeout of the binding or the settings. A fork pull
  request can only make it shorter.
- **A step ends when its command ends.** With `npm start & npm test`, a job
  without `runtime:` waited for the server it had started, until the timeout.
  What a step leaves running with its output open is now stopped.
- **Unknown keys in the pipeline file are reported.** `tests:` instead of
  `test:` was ignored without a word. The log, the dry run and the Check Run
  now name the key. The job still runs.
- **A job that brings the server down is not run forever.** A job that was
  running when the server was killed runs again at the next start. After three
  such restarts it now fails, and its Check Run says why.

### Upgrade

Migration `0011_rerun_keeps_fork` runs on first boot and marks earlier re-runs
of fork pull requests as forks again. No configuration change is needed.

## [2.5.0] - 2026-11-12

### Added

- **`CI_SETUP_TOKEN` sets the setup token**, so whoever can set the
  deployment's environment (Coolify's UI, a compose file, a Kubernetes
  secret) can finish setup without reading the server log. It must be at
  least 16 characters. Unset, the server prints a random token to its log
  as before.

### Changed

- **Pick repositories, Sign in and Create the admin account use the new
  panels.** The picker has a Source panel (App, and Coolify when there is
  one) and a Repositories list with private / bound pills, saved from the
  bar pinned to the bottom; choosing an App loads the list without a button.
  The signed-out pages put their title on the muted frame and the form
  inset, with the button in the panel's footer.
- **An error notification stays until it is closed.** It used to disappear
  after 14 seconds, often before a long API error could be read. Success and
  warning notifications still close on their own.
- **The GitHub Apps page is a list, with broken Apps listed first.** Apps that
  are not installed anywhere, or whose last check failed, get their own
  "Needs attention" list with the stored error, Install, Open on GitHub (the
  App's settings page, under the organization for an org-owned App) and
  Remove.
- **An App's last check outlives the notification.** "Not installed" and a
  webhook URL GitHub refused are now stored on the App like any other error.
  Loading repositories on the Repos page re-checks it, so installing the App
  and loading again clears it.
- **One list and one status language across the UI.** Jobs, Overview, Repos,
  a repo's runs, Coolify, GitHub Apps and Status use the same list layout,
  and every state (job, App, instance, binding, health) uses the same five
  colours: passed/connected/ok green, failed red, attention amber, running
  blue (pulsing), skipped/cancelled/disabled grey. A whole job row opens the
  run; Re-run is an icon on the row.
- **Plain words for machine values.** Refs read `main` and `PR #47`, events
  read `push`, `pull request` or `re-run`, log sizes `10 MiB`, retention
  "Kept for 14 days".
- **Jobs pages properly.** The list ends in a footer with rows per page
  (25, 50 or 100), "26–50 of 87" and numbered pages, instead of a bare
  Previous / Next under a 100-row page. Filters carry across pages.
- **A new Overview.** Three tiles (pass rate with its week-on-week change,
  median run time with p90 and the slowest repo, enabled repos with how many
  are failing), every enabled repo with a strip of its last ten runs, and a
  chart of finished runs per day for two weeks, stacked by outcome. It stops
  giving setup instructions once setup is done.
- Panels are two-tone: the title on a muted frame, the content inset.
- GitHub Apps show the GitHub mark, tinted by the App's state.
- **One action per row, the rest in a menu.** A GitHub App shows Install on
  GitHub when it is not installed and Test otherwise; a Coolify instance
  shows Test; a repo shows Enable or Disable. Everything else (Open on
  GitHub, Edit, installations, dry run, Remove) is under ⋯, with Remove set
  apart in red and still behind a confirmation.
- **A clearer Add / Edit repository form.** Each setting is a row with its
  label and explanation on the left and the control on the right, in three
  panels: Repository (with a `github.com/` prefix on the name), When to run,
  and Access (Enabled and Public build logs as switches, the second marked
  as widening who can read output). Check name, pipeline file, timeout and
  fallback commands fold into Overrides, which says what each falls back to
  and opens on its own when a binding sets one. Save and Cancel sit in a bar
  pinned to the bottom of the window. The Coolify field only appears when
  there is an instance to pick.
- **Every form uses the same rows.** Settings (Configuration, Runner, Logs,
  Admin), the GitHub App editor and the Coolify add / edit form now use the
  same label-left rows as the repository form. Numbers show their unit
  ("seconds", "bytes", "days"), Skip fork pull requests is a switch, and each
  settings panel saves from its own footer. The App editor's long form keeps
  Save and Cancel pinned to the bottom of the window. Adding an App puts
  "Create the App on GitHub" in a panel with the webhook URL, permissions and
  events it will ask for.
- **The dry run reads like a run page.** The verdict heads a panel with a
  pill (would run / would skip / would fail), steps are a list with the
  layer that supplied each command, and the ref box is a single row.
- Each GitHub App reads as its own card: what it is and its state on top,
  then a rule and a footer with its webhook URL and its actions.
- Coolify instances are a list with their last error on the row; adding one
  is folded under the list.
- The sidebar footer is one line (Docker state and version); the theme
  toggle says which theme it is on.

### Fixed

- **A Coolify base URL behind a login page says so.** Pointing an instance at
  an address behind Cloudflare Access or another sign-in gateway failed with
  "invalid character '<' looking for beginning of value". It now says the API
  call was redirected to a login page, and the Base URL hint says to use the
  address the worker reaches directly (on the same host, usually
  `http://127.0.0.1:8000`).
- **Built with Go 1.27.4**, which fixes a `net/http` vulnerability
  (GO-2026-6859) that govulncheck reports as reachable from this code in
  1.26.10 and 1.27.3. The CSS build stage uses Node 26.
- **Test checks where GitHub sends the App's webhooks.** A webhook URL that
  is missing, or points at this worker under the wrong slug (what is left
  when GitHub refuses the URL at creation), marks the App failed with the URL
  to set. Before, the next successful Test or repo load cleared that warning
  while GitHub still delivered nothing. A URL on another host (a relay such
  as smee) is left alone.
- Leaving the Add repository or App inspect page before GitHub answers no
  longer saves "context canceled" as the App's error. A Test that times out
  is still recorded as a failure.
- If GitHub cannot say where the webhook goes (an outage, a rate limit), a
  stored webhook problem stays until a check can confirm it is fixed.
- An App that authenticates but is not installed counts as seen, and Status
  says "not installed on any account" for it instead of blaming a rotated key.
- Filtering the Jobs list keeps the chosen rows per page.
- The pass rate and its weekly change both leave out cancelled runs, so the
  two compare the same thing; cancelled runs no longer count towards run time.
- The Activity chart's first day counted no runs created in its first second.
- Creating an App from the manifest takes its owner from GitHub's reply
  instead of asking again, and Test only asks while the owner is unknown.
- The Activity panel says "runs", not "finished runs", and its legend says
  "Skipped or cancelled", matching what the chart counts.
- Long messages in a notification wrap inside it instead of running off the
  edge.
- **Errors that last are shown on the page, not in a toast.** A run's error
  or skip reason, a Coolify instance's failed check, an inspect failure, a
  repo picker failure and dry-run errors stayed on screen for 8–14 seconds
  and were then gone.
- A failed run with a long step command no longer scrolls the page sideways
  and hides Re-run.
- The browser no longer fills the Coolify form with the operator's login
  (Base URL got the username, API token the password).
- After an upgrade the browser could keep the old stylesheet for up to an
  hour; the stylesheet URL now changes when its content does.
- Form placeholders are fainter than real values, so an example no longer
  reads as a saved setting.
- A fresh install no longer logs `UNIQUE constraint failed: settings.id` when
  two parts of the server read the settings for the first time at once.
- The Repos page's "Add a binding" button says "Add a repository", like the
  page it opens.

### Upgrade

Migration `0010_github_app_owner_org` adds one column to `github_apps` on first
boot. No configuration change is needed.

## [2.4.0] - 2026-11-07

### Added

- **`openpreflight backup <file>` copies the database while the server runs.**
  It uses SQLite's `VACUUM INTO`, so the copy is consistent without stopping
  the container: `docker compose exec openpreflight openpreflight backup
  /data/backup.db`. Logs are plain files; copy `DATA_DIR/logs` as before.
- **`CI_CLIENT_IP_HEADER`** names the header a reverse proxy sets to the
  client's IP, such as `CF-Connecting-IP` or `X-Forwarded-For`. The sign-in
  limit then counts each client on its own. Before, every client behind a
  proxy shared one budget of five attempts a minute. Set it only when the
  proxy overwrites or appends that header.

### Changed

- **A path filter reads the whole pull request, or the whole push.** It read
  only the head commit, so a pull request whose last commit changed only
  `README.md` was skipped even when earlier commits changed filtered paths,
  and a required check let it merge. The range starts at the pull request's
  base, else at the branch tip before the push. A new branch, and a re-run of
  a job from before this release, still read the head commit. The dry run
  still reads the one commit it is given.
- Built with templ 0.3.1100.

### Security

- Every response sends `X-Frame-Options: DENY` and
  `X-Content-Type-Options: nosniff`.

### Upgrade

Migration `0009_job_base_sha` adds one column to `jobs` on first boot. No
configuration change is needed; `CI_CLIENT_IP_HEADER` is off until set.

## [2.3.2] - 2026-11-07

A security patch: a current Go toolchain, a supported Alpine, and Node 22.23.4
in the image. No behaviour change, no schema change and no contract change.
Image `ghcr.io/openpreflight/openpreflight:2.3.2`.

### Security

- **Built with Go 1.26.10.** 2.3.1 was built with Go 1.26.5, and
  `govulncheck -mode binary` reports 22 standard-library vulnerabilities in
  it. `go.mod` now names the patch release, and the image's build stage uses
  the same one as the release binaries.
- **The runtime image is Alpine 3.22.** Alpine 3.21 reaches end of life on
  2026-11-01. The default job runtime stays on Node 22, at 22.23.4 or later
  (the October 2026 Node security release); the Tailwind lockfile takes the
  same release's npm fixes.

### Changed

- The pipeline that checks this repository reads the Go version from `go.mod`
  and runs `govulncheck`, so a reachable known vulnerability fails the check.
- The Actions `image` job builds the Docker image again on a pull request or
  push that changes the Dockerfile, `go.mod`, the Tailwind lockfile or a
  workflow. Before, a broken image showed up only when a tag was pushed.
- templ is a `go tool` dependency. Run `go tool templ generate`; the generator
  and the library can no longer be on different versions.
- Dependabot also watches the Dockerfile's base images and the Tailwind
  `package.json`.
- `golang.org/x/crypto` 0.58.0, `modernc.org/sqlite` 1.61.0, templ 0.3.1070,
  and `docker/login-action` v4 in the release workflows.

### Upgrade

No migration and no configuration change. Pull the image.

## [2.3.1] - 2026-09-27

Go jobs clean up after themselves, logs written before 2.2.0 read as plain
text, and every page has a refresh button. No schema change and no contract
change. Image `ghcr.io/openpreflight/openpreflight:2.3.1`.

### Added

- **A refresh button at the top right of every signed-in page.** It reloads
  the page's own URL with a GET, so job, queue and status state is current
  without the browser asking to resubmit the form that led there.

### Fixed

- **A Go job's workspace is removed when it finishes.** Go writes its module
  cache read-only, and the job's `HOME` (so `GOPATH`) is inside the workspace,
  so cleanup failed with `permission denied` and every Go job left about 270 MB
  under `/workspace`. Cleanup now grants write permission on each directory
  before removing the tree, which is what `go clean -modcache` does.
- **Old logs are shown without escape codes.** 2.2.0 strips ANSI sequences as a
  log is written; a log written before that still held them, so its run page
  and `GET /api/v1/jobs/{id}/logs` showed `[2m06:08:10[22m`. Reading a log now
  strips them too.
- **git's stdout and stderr share one writer during clone**, so they are copied
  on one goroutine, and the token is redacted from both streams rather than
  only stderr.

### Changed

- `golang.org/x/crypto` 0.57.0, `modernc.org/sqlite` 1.59.0,
  `tailwind-merge-go` 0.2.3, and the release workflow's Docker and
  `setup-node` actions on their current majors.

### Upgrade

No migration and no configuration change. Workspaces that earlier Go jobs left
behind are not removed by the upgrade; delete them from `/workspace` once no
job is running.

## [2.3.0] - 2026-09-27

A fresh instance can no longer be claimed by whoever finds its URL first,
sign-in is rate limited, and the database holds no usable session token. The
running version is shown in the sidebar and on the sign-in page. No schema
change.
Image `ghcr.io/openpreflight/openpreflight:2.3.0`.

### Security

- **Setup needs a token from the server log.** Until an admin exists, the
  process prints `setup_token=…` at startup, and `POST /api/v1/setup` refuses
  without it. Before, whoever reached a fresh instance's URL first could create
  the admin. `CI_BOOTSTRAP_ADMIN_PASSWORD` still skips setup entirely.
- **Sign-in is rate limited.** Five attempts per minute per client address,
  counted before the bcrypt compare; a successful sign-in resets the count.
  Over budget, `POST /api/v1/login` answers `429` with `Retry-After`. Behind a
  reverse proxy every client shares one budget.
- **Session tokens are stored as SHA-256 hashes.** A copy of `ci.db` no longer
  holds a credential that signs anyone in. Upgrading signs every existing
  session out once.

### Added

- **The version is on screen.** The sidebar's Docker box and the sign-in page
  both end with `openpreflight <version>` (`dev` for an unversioned build).

### Upgrade

No migration. Every session is signed out once, because the stored value is now
a hash that no pre-2.3.0 token matches. An instance that already has an admin
never prints a setup token and is otherwise unaffected. A script that drives
first-run setup over the API must now send `setup_token`, or use
`CI_BOOTSTRAP_ADMIN_PASSWORD` as before. No endpoint or JSON field is renamed or
removed.

## [2.2.0] - 2026-09-18

Sessions expire on idleness rather than on a calendar, job logs arrive as plain
text, and the two editor forms are grouped into labelled sections. No schema
change. Image `ghcr.io/openpreflight/openpreflight:2.2.0`.

### Security

- **Sessions are idle-expiring.** A session now dies 24 hours after the request
  that last used it, and 7 days after it was issued however much it is used,
  replacing a flat 14-day TTL that nothing but an explicit logout ever
  shortened. The store is the authority; the cookie carries the 7-day ceiling.
- **Changing the password revokes every session** for that user, cookie and
  bearer token alike. The browser that made the change is handed a fresh
  cookie. Rotating the password is now a working revocation.

### Fixed

- **ANSI escape sequences are stripped from job logs** as they are written.
  Build tools colour their output whether or not a terminal is attached, and
  none of the four readers interpret escape codes, so a coloured line arrived
  as `[42m[30m generating static routes [39m[49m`.
- **Select menus show the tick on the selected row.** The item markup and the
  component's own script both write a bare `data-selected`, but the class was
  compiled to match `[data-selected="true"]` only, so no select in the app had
  ever drawn its checkmark.
- **Popovers are a distinct surface in dark mode.** `--popover` was the same
  colour as `--card`, and a black drop shadow does not separate two dark
  surfaces, so an open menu had no visible edge against the card beneath it.

### Changed

- **`/github-apps/new` and `/repos/new` are grouped into labelled sections**,
  each field carries a description, and the App page presents the manifest flow
  as the recommended path with the paste-credentials form as a disclosure.
- **Select menus open below their trigger** instead of positioning the selected
  item over it. On a one-item list the old behaviour was indistinguishable from
  the menu staying shut.

### Upgrade

No migration. Existing sessions are pulled onto the idle window the next time
they are used, so anyone signed in for more than a week is asked to sign in
again. No endpoint or JSON field is added, renamed or removed.

## [2.1.3] - 2026-09-09

The operator mark is the status-quad logo. No schema change and no
contract change. Image `ghcr.io/openpreflight/openpreflight:2.1.3`.

### Changed

- **Brand mark is the status quad** (running, pending, passed, skipped)
  instead of the old runway-check. Embedded in the operator UI assets
  and the README banner.

### Upgrade

No action required. No migration, no configuration change, and no endpoint
or JSON field is added, renamed or removed.

## [2.1.2] - 2026-09-07

Flash becomes a toast, and the run log looks like the Check Run it is.
No schema change and no contract change. Image
`ghcr.io/openpreflight/openpreflight:2.1.2`.

### Changed

- **Flash messages are toasts.** The banner at the top of every page ate a
  row of the layout for a sentence that belongs in the corner. A success
  dismisses itself; an error stays longer. The log stream disconnect notice
  uses the same toaster instead of an alert inside the card.
- **The run log is a dark Check Run panel** in light or dark chrome. An
  in-progress badge pulses so a live row is not the same grey as a queued
  one.
- **The shell header sticks, tables breathe, empty cards go.** Dashboard
  stats render even with no recent jobs. The Coolify empty state was a card
  that said to use the form below the card. Health errors sit on the badge
  `title` and a toast, not as a paragraph on the card.
- **Inter and JetBrains Mono**, a real focus ring, and
  `prefers-reduced-motion`.

### Upgrade

No action required. No migration, no configuration change, and no endpoint
or JSON field is added, renamed or removed.

## [2.1.1] - 2026-09-07

The operator UI finishes its move onto the component registry, and the binary
carries only the code it runs. No schema change and no contract change: this is
UI work and deletion. Image `ghcr.io/openpreflight/openpreflight:2.1.1`.

### Changed

- **The operator UI finishes its move onto the component registry.** Six raw
  `<select>` elements, the jobs pager, three inline `<dl>` grids and two
  hand-written copies of the "where every value came from" table are now the
  registry `select` and `pagination` components, `detailList`, and one shared
  `originsTable` with the empty state neither copy had. The pager shows the page
  number it never showed, and Previous and Next go disabled at the ends instead
  of vanishing and shifting the row beside them.
- **Cancelling a run asks first.** It was a single click, and in a dense table
  the neighbouring row is a different build, so the dialog names the repository
  and the commit. `ConfirmDelete` becomes `Confirm` taking a props struct — its
  six positional strings hardcoded the button as "Remove", which is why a cancel
  had no dialog to reuse.
- **The log stream says when it dies.** It closed silently, leaving a log that
  had stopped growing — on the busiest screen in the app, indistinguishable from
  a slow build. There is now a live region reporting the connection state, an
  alert when `EventSource` gives up, and skeleton bars while the runner holds a
  job it has not yet written to.
- **A new binding's App is an explicit choice.** A native `<select>` posted its
  first option when the operator touched nothing; the registry component submits
  only what is set, so the first App is now selected deliberately rather than by
  the browser's default.
- **Dashboard stat tiles hold their icon component rather than its name**, so an
  icon that does not exist fails the build instead of 500-ing the overview page.

### Removed

- **The Lucide set ships the icons the pages render.** It carried all 1,702
  definitions for the 29 that are used: `icon_data.go` goes from 6,773 lines to
  94, and the `linux/amd64` binary from 20.3 MB to 16.9 MB. The per-icon SVG
  cache — a map and a mutex memoising one `Sprintf` — went with it.
- **`aspectratio` and `dropdownmenu`**, which no page imported: roughly 25 KB of
  JavaScript off every page load and 2.3 KB of CSS. `dialog`'s markup goes too,
  for the same reason, but `dialog.js` stays: `sheet` and `alertdialog` emit its
  `data-tui-dialog-*` contract and the mobile sidebar calls `window.tui.dialog`.
- **Duplicated declarations across the API and web packages.** `pickerRepo`,
  `bindingRow` and `dashRepo` were declared identically in both, so the accessor
  bridging them fell through to a JSON round trip to move a Go value between two
  names for the same struct; they have one home now and the accessor is a type
  assertion. `web.Renderer` was an empty struct stored on the server and never
  read, the Coolify client wrote the same thirty lines for `get` and `post`,
  three copies of a getenv-with-default helper are `cmp.Or`, and the ✓/✗/–
  alphabet lived in two files each commented to say it must match the other and
  now lives on `executor.Result`, where both callers already look.

### Upgrade

No action required. No migration, no configuration change, and no endpoint or
JSON field is added, renamed or removed.

One thing to know rather than to do: a native `<select>` posted its first option
when the operator touched nothing, and the registry component submits only what
is set. On a repository binding created from now on, the App is whatever was
actually chosen. Existing bindings are untouched.

## [2.1.0] - 2026-09-05

Correctness, a dry run, and a worker that says what is wrong with it. Image
`ghcr.io/openpreflight/openpreflight:2.1.0`.

### Fixed

- **`on_empty_pipeline` is settable.** It shipped readable by the runner but
  absent from the JSON API and the binding form, so no operator could actually
  choose it. That is the same mistake migration `0004` exists to undo.
- **Cancel and timeout now actually stop a Docker job.** `Docker.Run` killed the
  `docker` CLI and waited on pipes the container still held, so a cancelled
  `runtime:` job reported cancelled on the Check Run and kept building. It also
  kept its concurrency slot and workspace, which stalled the queue on an
  instance running `max_concurrent_jobs: 1`. The container is now removed
  engine-side and the process group killed, matching the process executor.
- **A job requeued after a crash reuses its Check Run.** `RequeueStaleJobs`
  keeps `check_run_id`, and the runner reopens that run instead of creating a
  second one. Previously the first run was left `in_progress` with nothing ever
  completing it, so a required check on that commit never resolved. One
  repository + commit + pipeline is one logical Check Run, across restarts.
- **Fork pull requests now get a completed Check Run.** A fork PR refused by
  policy was answered at the webhook with no job and no check, so a required
  check waited forever with nothing explaining why. It is queued instead and
  concludes `skipped`, with a summary naming the settings an operator can
  change. Unbound repositories still produce nothing.
- **The Docker probe no longer fails a job on a busy host.** `Available` used a
  3-second budget and, like `Run`, ignored it when a child held the output
  pipes. A slow-but-healthy engine could fail a job with "the engine is not
  reachable". The budget is 15s and actually enforced.

### Added

- **A page per repository** at `/repos/{id}`: what the binding is configured to
  do, its last run with duration and the reason it did not pass, and that
  repository's recent runs. `/repos` is a management list and `/repos/{id}/edit`
  is a form; neither answered "what has this repo been doing".
- **Executor and plan source on the run page.** Whether a job ran in the worker
  process or `docker:<image>`, and whether its commands came from `.ci.yml`,
  binding overrides or inference, both existed only in the log body. They are
  recorded on the job now (migration `0007`) and shown.
- **The onboarding checklist tracks the whole arc**, adding *First run* and
  *Passing Check Run* to the four configuration steps, and **retires itself**
  once the arc is complete. A finished install should not still be shown
  instructions; it returns if a step regresses.
- **The Check Run title names the failing step** — `Failed: test (exit 1)`
  rather than `Failed`. The title is the only part visible in a pull request's
  collapsed check list.
- **`on_empty_pipeline`** on a binding: `skip` (the default, unchanged
  behaviour) or `fail`. A pipeline that resolves to no steps is usually a
  configuration mistake, and it used to be indistinguishable from an intentional
  path-filter skip.
- **`skip_reason`** on a job (`path_filter`, `no_pipeline`, `fork_disabled`,
  `fork_no_docker`, `fork_no_runtime`), exposed on the Jobs API. Every kind of
  skip concluded `skipped` with no way to tell which.
- **Path-filter diagnostics.** Changed count, matched count, the filter, and the
  decision now appear in the log on every outcome, and in the Check Run summary
  on a skip. A fail-open says so in words rather than only in the worker log.
- **`max_workspace_bytes`** is back, and enforced this time: measured after
  clone and between steps, failing the job rather than filling the disk. Default
  1 GiB; `0` disables. Migration `0004` dropped the column precisely because
  nothing read it.
- **A dry run.** `GET /repos/{id}/resolve` and
  `POST /api/v1/bindings/{id}/resolve` answer "what would this repository run,
  on this ref?" — checking out a real commit, resolving the plan the worker
  would resolve, evaluating the path filter, and reporting every configuration
  problem at once. It writes no Check Run, no job row and nothing to the queue.
  Until now the only way to find out what a configuration did was to push a
  commit and read the result afterwards.
- **Per-value provenance.** Every resolved value records which of the four
  layers supplied it — the pipeline file in the commit, the binding, settings,
  or a built-in default. Shown on the dry run and on the run page for a finished
  job (migration `0008`), and returned by the jobs API. One `plan_source` string
  could say where the *commands* came from but not that the timeout came from
  settings while the image came from `.ci.yml`.
- **Pre-flight validation.** A bad `timeout:`, a rejected `runtime:` image, an
  unreadable pipeline file and an empty plan are reported together by the dry
  run, before a real commit fails on the first of them.
- **Inference for Go, Rust and Python**, not only Node. `go.mod`, `Cargo.toml`
  and `pyproject.toml`/`requirements.txt` each yield at most the same three
  steps. Node is still checked first, so no repository that works today changes
  plan, and a repository matching two ecosystems gets a warning rather than a
  silent pick. Python's test step is emitted only where something says tests
  exist: `pytest` exits 5 on "no tests collected", which would fail a check for
  a repository that simply has none.
- **`GET /health?verbose=1`** reports six components — Database, Webhook,
  GitHub, Repositories, Worker, Docker — each with the reason it is not ok and
  what to do about it. The plain `GET /health` body and its status codes are
  unchanged, deliberately: a proxy health check must not start failing on an
  upgrade. The detail names the base URL and the installed Apps, so it is
  returned only to an authenticated caller; anonymous callers still get
  liveness.
- **A `/status` page** in the Workspace group renders the same report, for the
  case where the thing that is broken is the reason you cannot use `curl`
  comfortably. Docker is not an error when nothing in the configuration needs an
  engine, and the worker reports queued rows and running goroutines separately —
  they differ exactly when a crash left something behind.
- **The binary reports its own version.** `internal/build.Version` is set at
  link time in the Dockerfile and in both release build steps, so a running
  worker and its image tag can be compared rather than assumed.
- **The fork runtime fallback names itself.** A fork commit inheriting
  `settings.default_runtime` used to be credited to the pipeline file. It is the
  one resolved value with security consequences, so it now says where it came
  from like every other value.

### Upgrade

Run migrations `0006`, `0007` and `0008` (automatic on boot). No configuration
change is required: `on_empty_pipeline` defaults to today's behaviour and
`max_workspace_bytes` defaults to 1 GiB. If a repository's checkout plus build
legitimately exceeds 1 GiB, raise it in Settings → Runner or set it to `0`.

A dry run clones to the workspace directory and deletes the checkout when it is
done. It does not take a concurrency slot, so it can run alongside a job; on a
disk-constrained host, note that it is one extra checkout for the duration of
the call.

## [2.0.2] - 2026-09-02

Operator UI refresh on the 2.0.0 binary. Image
`ghcr.io/openpreflight/openpreflight:2.0.2`.

### Changed

- Operator chrome is full width (the login/setup column stays 440px). The
  sidebar and wordmark use the website runway-check mark.
- Jobs is a denser table (Status, Repo with ref and SHA stacked, Event, Took,
  When, Actions). Filters sit in a toolbar on the table card.
- Empty lists use a dashed panel, an icon, and one primary action.
- Repos is a list. Pick repositories is `/repos/pick`; add is `/repos/new`.
  Edit is `/repos/{id}/edit` (same form as add). `/repos?edit=` redirects
  to that URL.
- Settings is four pages: Configuration (`/settings`), Runner, Logs, Admin.
  Each form saves only its fields and returns to that page.
- GitHub Apps is a list. Add is `/github-apps/new`; edit is
  `/github-apps/{id}/edit`. `/github-apps?edit=` redirects to the edit page.

### Upgrade

No action required. The 2.0.2 image is the 2.0.0 binary with the operator UI
rebuilt; no migration, no configuration change, no API change.

## [2.0.0] - 2026-09-02

Job query, live logs, Create with GitHub, and path filters. Image
`ghcr.io/openpreflight/openpreflight:2.0.0`.

### Added

- Binding **paths** (`frontend/**`, comma or newline). Empty is every path. A
  complete file list with no match skips the job (Check Run conclusion
  `skipped`) before clone. A truncated or failed file list fail-opens and runs.
- **Create with GitHub** on the GitHub Apps page uses GitHub's App manifest
  flow (`POST /api/v1/github-apps/manifest/start` and the callback). Paste
  remains under Advanced, including for GitHub Enterprise.
- `GET /api/v1/jobs/{id}/logs/stream` tails an in-flight log over SSE. The run
  page opens EventSource while the job is running; meta-refresh stays for
  no-JS. If a reverse proxy swallows events, disable buffering on this path.
- `GET /jobs` and `GET /api/v1/jobs` accept `repo`, `status`, `limit`, and
  `offset` query parameters. Unknown `status` is 400. The Jobs page has a
  GET form for repo and status.

### Upgrade

Migration `0005_binding_paths` runs on boot and adds the binding `paths`
column. No configuration change is required: an empty filter means every
path, which is the behaviour every install had before it.

## [1.1.0] - 2026-09-01

Operator chrome and the docker.sock workspace mount rewrite. Image
`ghcr.io/openpreflight/openpreflight:1.1.0`.

### Changed

- Configurator chrome is a shadcn-templ operator shell: Sidebar (Workspace /
  Setup / Settings), resource cards, Inset breadcrumbs. **templ** + copied
  shadcn-templ 2.0 components on Tailwind v4 (nova / olive, forest green). Theme
  follows `localStorage.theme` (`system` default). Sidebar collapse persists in
  the `sidebar_state` cookie.

### Added

- `.ci.yml` so this repository's Check Runs go through ci.openpreflight.xyz.

### Fixed

- `runtime:` jobs using the host `docker.sock` mount the checkout from the
  host path behind `WORKSPACE_DIR` (via `/proc/self/mountinfo`, or
  `CI_WORKSPACE_HOST`). Sibling containers no longer see an empty `/work`.

### Upgrade

No schema change and no configuration change. One caveat rather than a blanket
"no action": `runtime:` jobs now resolve the host workspace path themselves
through `/proc/self/mountinfo`. If your deployment mounts the workspace in a
way that detection cannot see, set `CI_WORKSPACE_HOST` to the host path.

## [1.0.0] - 2026-08-29

v1 of the configurator and worker in one Go binary.

### Added

- Web UI and JSON API to register Coolify team tokens, GitHub Apps, and repo
  bindings.
- GitHub App webhook receiver that enqueues install/test/build on the exact
  commit and reports one Check Run with logs.
- SQLite store (`modernc.org/sqlite`) with AES-256-GCM for PEM, webhook secret,
  and Coolify token columns.
- First-boot setup wizard, optional `CI_BOOTSTRAP_ADMIN_PASSWORD` for headless
  deploys, session cookie plus Bearer token from `POST /api/v1/login`.
- Docker image and Compose file: persistent `/data`, disposable `/workspace`,
  non-root runtime, `git`, Node, and `docker-cli` in the image. Compose mounts
  the host docker socket for `runtime:` jobs.
- `POST /api/v1/coolify/{id}/install-worker` creates a Coolify compose
  application with `instant_deploy: false`.
- `CI_SECRET_KEY_OLD` re-seals secret columns under `CI_SECRET_KEY` on boot.
- Graceful shutdown waits up to 30 seconds for in-flight jobs to record
  themselves cancelled before the process exits, so a redeploy leaves a
  cancelled Check Run rather than a job stranded `in_progress`. A job still
  running past that, or a hard kill, is requeued on the next boot.
- Settings `default_runtime`. `skip_fork_prs` is writable when Docker is
  reachable and a default runtime is set; fork jobs always use Docker.
- `check_suite_id` recorded on every job, from both the `check_suite` and the
  `check_run` payload, as a stable handle back to GitHub's suite.
- One live run per `(app, repo, sha)`. A `check_suite.requested` delivery for a
  commit already in flight is answered `already queued`; a `rerequested` one
  cancels that run and enqueues a fresh one.
- [ADR 005](https://docs.openpreflight.xyz/adr/005-check-suite-gating/) records the trigger model:
  `check_suite`/`check_run` only, one Check Run per job, Zuul as the referenced
  model with its architecture rejected.

### Changed

- `install-worker` falls back to Coolify `POST /api/v1/services` when
  `/api/v1/applications/dockercompose` is missing (self-hosted 4.3.x).

### Fixed

- Duplicate Check Runs with the same name on one commit. Dedup was keyed on
  `delivery_id` and cancellation on `(repo, ref)`, so the same commit arriving on
  a second ref — or a rerequest landing while a job ran — started a second
  concurrent job, and branch protection read whichever finished last.
- Intermittent failures in the `internal/queue` tests: the harness asserted as
  soon as a job's status went terminal, which is written before the Check Run
  PATCH and the final log-size write.

### Security

- HMAC webhook verification per App slug.
- Fork PRs skipped by default; opt-in requires Docker isolation.
- CSRF on cookie-authenticated writes; Bearer callers skip CSRF.
- Clone credential passed via `GIT_CONFIG_*`, never the remote URL; remote
  stripped before pipeline steps run.
- Job containers: `--security-opt no-new-privileges`, `--cap-drop ALL`, no
  engine socket.

### Upgrade

First release. Migrations `0001`–`0004` create the schema on first boot;
there is nothing to upgrade from.

[unreleased]: https://github.com/openpreflight/openpreflight/compare/v2.6.0...HEAD
[2.6.0]: https://github.com/openpreflight/openpreflight/releases/tag/v2.6.0
[2.5.1]: https://github.com/openpreflight/openpreflight/releases/tag/v2.5.1
[2.5.0]: https://github.com/openpreflight/openpreflight/releases/tag/v2.5.0
[2.4.0]: https://github.com/openpreflight/openpreflight/releases/tag/v2.4.0
[2.3.2]: https://github.com/openpreflight/openpreflight/releases/tag/v2.3.2
[2.3.1]: https://github.com/openpreflight/openpreflight/releases/tag/v2.3.1
[2.3.0]: https://github.com/openpreflight/openpreflight/releases/tag/v2.3.0
[2.2.0]: https://github.com/openpreflight/openpreflight/releases/tag/v2.2.0
[2.1.3]: https://github.com/openpreflight/openpreflight/releases/tag/v2.1.3
[2.1.2]: https://github.com/openpreflight/openpreflight/releases/tag/v2.1.2
[2.1.1]: https://github.com/openpreflight/openpreflight/releases/tag/v2.1.1
[2.1.0]: https://github.com/openpreflight/openpreflight/releases/tag/v2.1.0
[2.0.2]: https://github.com/openpreflight/openpreflight/releases/tag/v2.0.2
[2.0.0]: https://github.com/openpreflight/openpreflight/releases/tag/v2.0.0
[1.1.0]: https://github.com/openpreflight/openpreflight/releases/tag/v1.1.0
[1.0.0]: https://github.com/openpreflight/openpreflight/releases/tag/v1.0.0
