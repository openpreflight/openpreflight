// SPDX-License-Identifier: Apache-2.0
//
// The app's own script: the log viewer, pages that update in place, running
// clocks and quick search. Every page works without it. It loads in <head>
// without defer, so the log is laid out before the first paint.
(function () {
  "use strict";
  document.documentElement.classList.add("js");

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  }
  function glyph(state) {
    var t = document.getElementById("glyph-" + state);
    return t ? t.content.firstElementChild.cloneNode(true) : el("span");
  }

  // ---- Log viewer -------------------------------------------------------
  // The server sends the log as plain text in #job-log. The runner marks each
  // step in it ("--- test ---", "--- test: passed in 4s ---"); this turns
  // those marks into sections that open and close.

  var STEPS = ["install", "test", "build"];
  var BEGIN = /^--- (install|test|build) ---$/;
  var END = /^--- (install|test|build): (.+?)(?: in ([\dhms.µn]+))? ---$/;
  // Lines a reader of a failed step is looking for. Kept to forms that state a
  // failure: a plain "error" also matches "0 errors".
  var BAD = /^\s*(?:FAIL\b|--- FAIL|✗|×|✕|✖|❌|panic:|fatal:|error(?:\[\w+\])?:|npm error|E {3}|[\w.]*(?:Error|Exception):)/i;
  var WARN = /^\s*(?:warn(?:ing)?\b[:\s]|npm warn)/i;
  // Past this many lines a closed section is not rendered until it opens, and
  // an open one starts with its last TAIL lines.
  var EAGER = 5000, TAIL = 2000;

  function LogView(pre) {
    this.pre = pre;
    this.root = el("div", "log-view");
    this.live = pre.hasAttribute("data-live");
    this.failed = pre.getAttribute("data-status") === "failure" || pre.getAttribute("data-status") === "error";
    this.follow = this.live;
    pre.hidden = true;
    pre.after(this.root);
    this.reset();
  }
  LogView.prototype.reset = function () {
    this.root.textContent = "";
    this.sections = [];
    this.text = "";
    this.rest = "";
    this.count = 0;
    this.section("set up");
  };
  LogView.prototype.section = function (name) {
    var self = this, prev = this.cur;
    var box = el("details", "log-section"), head = el("summary"), body = el("div", "log-lines");
    var s = { name: name, box: box, body: body, lines: [], gap: 0, shown: 0, first: this.count + 1, state: "" };
    s.icon = el("span", "log-icon");
    s.cmd = el("code", "log-cmd");
    s.time = el("span", "log-time");
    head.append(s.icon, el("span", "log-name", name), s.cmd, s.time);
    box.append(head, body);
    box.addEventListener("toggle", function () { if (box.open) self.render(s); });
    head.addEventListener("click", function () { s.touched = true; });
    this.root.append(box);
    this.sections.push(s);
    if (prev && !prev.state) this.mark(prev, "success");
    // Live: the step that runs is the one that is open.
    if (this.live) {
      this.mark(s, "live");
      if (prev && !prev.touched) prev.box.open = false;
      box.open = true;
    }
    this.cur = s;
  };
  LogView.prototype.mark = function (s, state, time) {
    s.state = state === "live" ? "" : state;
    s.box.setAttribute("data-state", state);
    s.icon.replaceChildren(glyph(state));
    if (time) s.time.textContent = time;
  };
  LogView.prototype.push = function (chunk) {
    this.text += chunk;
    var lines = (this.rest + chunk).split("\n");
    this.rest = lines.pop();
    for (var i = 0; i < lines.length; i++) this.line(lines[i]);
    this.flush();
  };
  LogView.prototype.line = function (text) {
    this.count++;
    var m = BEGIN.exec(text);
    if (m && !this.sections.some(function (s) { return s.name === m[1]; })) {
      this.section(m[1]);
      this.cur.first = this.count + 1;
      return;
    }
    m = END.exec(text);
    if (m) {
      if (m[2].indexOf("skipped") === 0 && m[1] !== this.cur.name) {
        this.section(m[1]);
        this.mark(this.cur, "neutral", "skipped");
        this.cur.box.open = false;
        this.cur.box.classList.add("log-empty");
        return;
      }
      if (m[1] === this.cur.name) {
        this.mark(this.cur, m[2] === "passed" ? "success" : "danger", (m[2] === "passed" ? "" : m[2] + " · ") + (m[3] || ""));
        return;
      }
    }
    var s = this.cur;
    // Blank lines at either end of a section say nothing.
    if (!text.trim()) { if (s.lines.length) s.gap++; else s.first = this.count + 1; return; }
    for (; s.gap; s.gap--) s.lines.push("");
    if (!s.lines.length && text.indexOf("$ ") === 0 && STEPS.indexOf(s.name) >= 0) s.cmd.textContent = text.slice(2);
    s.lines.push(text);
  };
  LogView.prototype.flush = function () {
    for (var i = 0; i < this.sections.length; i++) {
      var s = this.sections[i];
      if (s.box.open || this.count <= EAGER) this.render(s);
    }
    if (this.follow) this.toEnd();
  };
  LogView.prototype.row = function (s, i) {
    var n = s.first + i, text = s.lines[i];
    var row = el("div", "log-line");
    row.id = "L" + n;
    if (BAD.test(text)) row.classList.add("is-bad");
    else if (WARN.test(text)) row.classList.add("is-warn");
    else if (text.indexOf("$ ") === 0) row.classList.add("is-cmd");
    var a = el("a");
    a.href = "#L" + n;
    a.setAttribute("data-n", n);
    a.setAttribute("aria-label", "Link to line " + n);
    row.append(a, el("span", "", text || " "));
    return row;
  };
  LogView.prototype.render = function (s, all) {
    var self = this, from = s.shown, out = document.createDocumentFragment();
    if (!from && !all && s.lines.length > EAGER) {
      from = s.lines.length - TAIL;
      var more = el("button", "log-more", "Show " + from.toLocaleString() + " earlier lines");
      more.type = "button";
      more.addEventListener("click", function () {
        var old = document.createDocumentFragment();
        for (var i = 0; i < from; i++) old.append(self.row(s, i));
        more.replaceWith(old);
      });
      out.append(more);
    }
    for (var i = from; i < s.lines.length; i++) out.append(this.row(s, i));
    s.shown = s.lines.length;
    s.body.append(out);
  };
  LogView.prototype.toEnd = function () {
    var last = this.cur && this.cur.body.lastElementChild;
    if (last) last.scrollIntoView({ block: "nearest" });
  };
  // finish settles what the log itself does not say.
  LogView.prototype.finish = function () {
    if (this.rest) { this.line(this.rest); this.rest = ""; }
    this.live = this.follow = false;
    var bad = null, self = this;
    this.sections.forEach(function (s) {
      if (!s.state) self.mark(s, s === self.cur && self.failed ? "danger" : s === self.cur && self.pre.getAttribute("data-status") !== "success" ? "neutral" : "success");
      if (s.state === "danger") bad = s;
    });
    this.bad = bad;
    if (!this.sections.some(function (s) { return s.touched; })) {
      var open = bad || (this.sections.length === 1 ? this.cur : null);
      this.sections.forEach(function (s) { s.box.open = s === open; });
    }
    this.flush();
  };
  LogView.prototype.open = function (s, line) {
    s.box.open = true;
    this.render(s);
    var row = document.getElementById("L" + line);
    if (!row) { // above the tail of a long section
      var more = s.body.querySelector(".log-more");
      if (more) more.click();
      row = document.getElementById("L" + line);
    }
    if (row) row.scrollIntoView({ block: "center" });
  };
  LogView.prototype.toHash = function () {
    var m = /^#L(\d+)$/.exec(location.hash);
    if (!m) return;
    var n = +m[1], s = this.sections.filter(function (x) { return x.lines.length && n >= x.first && n < x.first + x.lines.length; })[0];
    if (!s) return;
    this.follow = false;
    this.open(s, n);
    this.root.querySelectorAll(".is-target").forEach(function (r) { r.classList.remove("is-target"); });
    var row = document.getElementById("L" + n);
    if (row) row.classList.add("is-target");
  };
  LogView.prototype.toError = function () {
    var s = this.bad;
    if (!s) return;
    for (var i = 0; i < s.lines.length; i++) if (BAD.test(s.lines[i])) break;
    this.open(s, s.first + (i < s.lines.length ? i : s.lines.length - 1));
  };

  function mountLog() {
    var pre = document.getElementById("job-log");
    if (!pre) return;
    var v = new LogView(pre);
    window.opLog = v;
    if (v.live) stream(v);
    else {
      v.push(pre.textContent);
      v.finish();
    }
    pre.textContent = "";
    var bar = document.getElementById("log-tools");
    if (bar) bar.hidden = false;
    document.addEventListener("click", function (e) {
      var b = e.target.closest && e.target.closest("[data-log]");
      if (!b) return;
      var act = b.getAttribute("data-log");
      if (act === "expand") {
        var open = v.sections.some(function (s) { return !s.box.open && s.lines.length; });
        v.sections.forEach(function (s) { s.touched = true; s.box.open = open && s.lines.length > 0; });
      } else if (act === "wrap") {
        b.setAttribute("aria-pressed", String(v.root.classList.toggle("no-wrap")));
      } else if (act === "copy") {
        navigator.clipboard.writeText(v.text).then(function () { note("Log copied."); }, function () { note("The browser did not allow the copy.", "error"); });
      } else if (act === "download") {
        var a = el("a");
        a.href = URL.createObjectURL(new Blob([v.text], { type: "text/plain" }));
        a.download = pre.getAttribute("data-file");
        a.click();
        setTimeout(function () { URL.revokeObjectURL(a.href); }, 1000);
      } else if (act === "follow") {
        setFollow(v, !v.follow);
      } else if (act === "error") v.toError();
    });
    window.addEventListener("hashchange", function () { v.toHash(); });
    // Scrolling up is how a reader says "stop moving the page".
    window.addEventListener("wheel", function (e) { if (e.deltaY < 0) setFollow(v, false); }, { passive: true });
    window.addEventListener("touchmove", function () { setFollow(v, false); }, { passive: true });
    window.addEventListener("keydown", function (e) { if (["ArrowUp", "PageUp", "Home"].indexOf(e.key) >= 0) setFollow(v, false); });
    v.toHash();
  }
  function setFollow(v, on) {
    if (on && !v.live) on = false;
    v.follow = on;
    var b = document.querySelector('[data-log="follow"]');
    if (b) b.setAttribute("aria-pressed", String(on));
    if (on) v.toEnd();
  }
  function note(title, type) {
    if (window.tui && window.tui.toast) window.tui.toast.add({ type: type || "success", title: title });
  }

  function stream(v) {
    var state = document.getElementById("job-log-state");
    function say(t) { if (state) state.textContent = t; }
    function wait(on) { var w = document.getElementById("job-log-waiting"); if (w) w.hidden = !on; }
    if (!window.EventSource) { v.push(v.pre.textContent); wait(false); return; }
    v.root.hidden = true;
    var es = new EventSource("/api/v1/jobs/" + v.pre.getAttribute("data-job-id") + "/logs/stream");
    // A stream always starts at the top of the log, also after a reconnect.
    es.onopen = function () { v.reset(); say("live"); };
    es.onmessage = function (ev) { wait(false); v.root.hidden = false; v.push(ev.data); };
    es.addEventListener("finished", function () {
      es.close();
      wait(false);
      v.root.hidden = false;
      say("finished");
      setFollow(v, false);
      // The result is on the page, not in the stream.
      refresh().then(function () {
        var s = document.querySelector("[data-job-status]");
        if (s) v.pre.setAttribute("data-status", s.getAttribute("data-job-status"));
        v.failed = /^(failure|error)$/.test(v.pre.getAttribute("data-status"));
        v.finish();
      });
    });
    // EventSource retries on its own, but a closed stream is final: say that,
    // and do not leave a log that has quietly stopped growing.
    es.onerror = function () {
      if (es.readyState !== EventSource.CLOSED) { say("reconnecting…"); return; }
      wait(false);
      say("disconnected");
      if (window.tui && window.tui.toast) window.tui.toast.add({
        type: "error",
        title: "Log stream disconnected",
        description: "The run is still going on the server. Reload the page to pick the log up again.",
        timeout: 14000,
      });
    };
  }

  // ---- Pages that update in place ---------------------------------------
  // While a job is in flight the page fetches itself and swaps the parts
  // marked data-live-part. It stops when nothing runs, when the tab is hidden,
  // and while a dialog, a menu or a field is in use.

  var loadedAt = Date.now(), pending = null;
  function busy() {
    if (document.querySelector("dialog[open], [popover]:popover-open, [role=alertdialog][data-open], [role=dialog][data-open], [role=listbox][data-open]")) return true;
    var a = document.activeElement;
    return !!(a && a.closest && a.closest("[data-live-part]") && a.matches("input, textarea, select, button, summary"));
  }
  function refresh() {
    if (pending) return pending;
    pending = fetch(location.pathname + location.search, { headers: { Accept: "text/html" }, credentials: "same-origin" })
      .then(function (r) {
        if (r.redirected || !r.ok) { location.reload(); throw 0; }
        return r.text();
      })
      .then(function (html) {
        var next = new DOMParser().parseFromString(html, "text/html");
        loadedAt = Date.now();
        document.querySelectorAll("[data-live-part]").forEach(function (old) {
          var now = next.querySelector('[data-live-part="' + old.getAttribute("data-live-part") + '"]');
          if (now && now.innerHTML !== old.getAttribute("data-was")) {
            var was = now.innerHTML;
            var at = old.contains(document.activeElement) && document.activeElement.getAttribute("href");
            now = document.adoptNode(now);
            now.setAttribute("data-was", was);
            old.replaceWith(now);
            // A keyboard user stays on the row they were on.
            if (at) { var same = now.querySelector('a[href="' + CSS.escape(at) + '"]'); if (same) same.focus({ preventScroll: true }); }
          }
        });
        document.body.setAttribute("data-refresh", next.body.getAttribute("data-refresh") || "0");
        document.title = next.title;
        clocks();
      })
      .catch(function () {})
      .then(function () { pending = null; });
    return pending;
  }
  function startRefresh() {
    setInterval(function () {
      var every = +document.body.getAttribute("data-refresh") || 0;
      if (every && !document.hidden && !busy() && Date.now() - loadedAt >= every * 1000) refresh();
    }, 1000);
    // Back on a tab that was left open: show what is true now.
    document.addEventListener("visibilitychange", function () {
      if (!document.hidden && document.querySelector("#main [data-live-part]") && !busy() && Date.now() - loadedAt > 15000) refresh();
    });
  }

  // ---- Running clocks ---------------------------------------------------
  // data-elapsed is the seconds at render time; the same format as
  // web.HumanDuration.
  function human(s) {
    return s < 1 ? "<1s" : s < 60 ? s + "s" : Math.floor(s / 60) + "m" + String(s % 60).padStart(2, "0") + "s";
  }
  function clocks() {
    document.querySelectorAll("[data-elapsed]").forEach(function (n) {
      if (!n._from) n._from = performance.now() - n.getAttribute("data-elapsed") * 1000;
      n.textContent = human(Math.floor((performance.now() - n._from) / 1000));
    });
  }

  // ---- Quick search -----------------------------------------------------
  var box, field, list, data = null, hits = [], at = 0;
  function items() {
    var out = [];
    document.querySelectorAll("[data-nav-item]").forEach(function (a) {
      out.push({ group: "Go to", label: a.getAttribute("data-nav-item"), href: a.getAttribute("href"), hint: a.getAttribute("data-nav-hint") || "" });
    });
    if (data) {
      data.repos.forEach(function (r) {
        out.push({ group: "Repositories", label: r.repo, href: "/repos/" + r.id, hint: r.enabled ? "" : "off" });
      });
      data.jobs.forEach(function (j) {
        out.push({ group: "Recent runs", label: j.repo + " " + (j.ref || "").replace(/^refs\/(heads|tags)\//, ""), href: "/runs/" + j.id, hint: j.sha.slice(0, 8), state: j.status });
      });
    }
    out.push({ group: "Actions", label: "Change theme", run: function () { var b = document.querySelector("[data-theme-cycle]"); if (b) b.click(); }, hint: "system, light, dark" });
    return out;
  }
  var STATE = { success: "success", failure: "danger", error: "danger", in_progress: "live", queued: "info" };
  function search() {
    var words = field.value.toLowerCase().split(/\s+/).filter(Boolean);
    var per = {};
    hits = items().filter(function (i) {
      var hay = (i.group + " " + i.label + " " + i.hint).toLowerCase();
      if (!words.every(function (w) { return hay.indexOf(w) >= 0; })) return false;
      per[i.group] = (per[i.group] || 0) + 1;
      return per[i.group] <= (words.length ? 8 : 6);
    });
    var q = field.value.trim();
    if (q && !/\s/.test(q) && q.indexOf("/") > 0) hits.push({ group: "Jobs", label: "Runs of " + q, href: "/jobs?repo=" + encodeURIComponent(q), hint: "" });
    at = 0;
    list.textContent = "";
    var group = "";
    hits.forEach(function (h, i) {
      if (h.group !== group) { group = h.group; var g = el("li", "cmdk-group", group); g.setAttribute("role", "presentation"); list.append(g); }
      var li = el("li", "cmdk-item");
      li.id = "cmdk-" + i;
      li.setAttribute("role", "option");
      if (h.state) li.append(glyph(STATE[h.state] || "neutral"));
      li.append(el("span", "cmdk-label", h.label), el("span", "cmdk-hint", h.hint));
      li.addEventListener("mousemove", function () { if (at !== i) pick(i); });
      li.addEventListener("click", function (e) { go(h, e.metaKey || e.ctrlKey); });
      h.node = li;
      list.append(li);
    });
    if (!hits.length) list.append(el("li", "cmdk-none", "Nothing matches. Type owner/name to see the runs of a repository."));
    pick(0);
  }
  function pick(i) {
    if (hits[at] && hits[at].node) hits[at].node.removeAttribute("aria-selected");
    at = i;
    if (!hits[i]) { field.removeAttribute("aria-activedescendant"); return; }
    hits[i].node.setAttribute("aria-selected", "true");
    field.setAttribute("aria-activedescendant", "cmdk-" + i);
    hits[i].node.scrollIntoView({ block: "nearest" });
  }
  function go(h, tab) {
    if (h.run) { box.close(); h.run(); return; }
    if (tab) { window.open(h.href, "_blank", "noopener"); return; }
    location.href = h.href;
  }
  function openSearch() {
    if (!box || box.open) return;
    field.value = "";
    box.showModal();
    search();
    function get(u) { return fetch(u, { headers: { Accept: "application/json" }, credentials: "same-origin" }).then(function (r) { return r.ok ? r.json() : {}; }); }
    Promise.all([get("/api/v1/bindings"), get("/api/v1/jobs?limit=30")]).then(function (r) {
      data = { repos: r[0].bindings || [], jobs: r[1].jobs || [] };
      var keep = at;
      search();
      if (keep < hits.length) pick(keep);
    }).catch(function () {});
  }
  function startSearch() {
    box = document.getElementById("cmdk");
    if (!box) return;
    field = box.querySelector("input");
    list = box.querySelector("ul");
    if (/Mac|iPhone|iPad/.test(navigator.platform)) document.querySelectorAll("[data-mod-key]").forEach(function (k) { k.textContent = "⌘"; });
    field.addEventListener("input", search);
    box.addEventListener("click", function (e) { if (e.target === box) box.close(); });
    box.addEventListener("keydown", function (e) {
      if (e.isComposing) return;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        if (hits.length) pick((at + (e.key === "ArrowDown" ? 1 : hits.length - 1)) % hits.length);
      } else if (e.key === "Enter" && hits[at]) { e.preventDefault(); go(hits[at], e.metaKey || e.ctrlKey); }
    });
    document.addEventListener("click", function (e) { if (e.target.closest && e.target.closest("[data-search-open]")) openSearch(); });
    document.addEventListener("keydown", function (e) {
      if ((e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === "k") { e.preventDefault(); box.open ? box.close() : openSearch(); }
    });
  }

  window.op = { mountLog: mountLog, refresh: refresh };
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll("[data-live-part]").forEach(function (n) { n.setAttribute("data-was", n.innerHTML); });
    clocks();
    setInterval(clocks, 1000);
    startRefresh();
    startSearch();
  });
})();
