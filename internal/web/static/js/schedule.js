/* The edit panel's Schedule section: time windows, and the check that the
   client's own scheduler is off. The panel holds the windows in a hidden
   field and Save stores them; only turning a client's scheduler off is
   done at once. */
(function () {
  "use strict";

  /* ── Rules ───────────────────────────────────────────────────────
     The same ones the server enforces (internal/schedule). */
  var DAYS = ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"];
  var DAY = 1440, WEEK = 7 * DAY;

  function toMin(t) { var p = String(t).split(":"); return Number(p[0]) * 60 + Number(p[1]); }
  function clockParts(min) {
    var m = min % DAY, h = Math.floor(m / 60);
    return { hm: (h % 12 || 12) + ":" + String(m % 60).padStart(2, "0"), ap: h < 12 ? "AM" : "PM" };
  }
  function clock(min) { var c = clockParts(min); return c.hm + " " + c.ap; }
  function overnight(w) { return !!w.start && !!w.end && toMin(w.end) < toMin(w.start); }
  function hours(w) {
    return overnight(w) ? clock(toMin(w.start)) + " until " + clock(toMin(w.end)) + " the next day"
      : clock(toMin(w.start)) + "–" + clock(toMin(w.end));
  }
  function daysLabel(days) {
    var key = days.join("");
    if (key === "0123456") return "Every day";
    if (key === "01234") return "Weekdays";
    if (key === "56") return "Weekends";
    var parts = [];
    for (var i = 0; i < days.length; i++) {
      var last = i;
      while (days[last + 1] === days[last] + 1) last++;
      var a = DAYS[days[i]].slice(0, 3), b = DAYS[days[last]].slice(0, 3);
      if (last === i) parts.push(a); else if (last === i + 1) parts.push(a, b); else parts.push(a + "–" + b);
      i = last;
    }
    return parts.join(", ");
  }

  // Minutes across a week from Monday 00:00. Sunday night carries on at the start.
  function spans(w) {
    var s = toMin(w.start), e = toMin(w.end), out = [];
    if (e < s) e += DAY;
    w.days.forEach(function (d) {
      var a = d * DAY + s, b = d * DAY + e;
      if (b <= WEEK) out.push([a, b]);
      else out.push([a, WEEK], [0, b - WEEK]);
    });
    return out;
  }
  function overlap(a, b) {
    var hit = null;
    spans(a).some(function (x) {
      return spans(b).some(function (y) {
        var from = Math.max(x[0], y[0]), to = Math.min(x[1], y[1]);
        if (from < to) hit = DAYS[Math.floor(from / DAY)] + ", " + clock(from) + "–" + clock(to);
        return hit;
      });
    });
    return hit;
  }
  function isRate(n) { return Number.isInteger(n) && n >= 0; }
  // What is wrong with a window beside the others. A name or day still
  // missing isn't: the button waits for those.
  function problem(w, others) {
    if (!isRate(w.u) || !isRate(w.d)) return "Rates are whole numbers of KB/s, 0 or more. 0 means unlimited.";
    if (!w.days.length || !w.start || !w.end) return "";
    if (w.start === w.end) return "The start and end are the same time. Pick a different end time.";
    for (var i = 0; i < others.length; i++) {
      var hit = overlap(w, others[i]);
      if (hit) return "Overlaps " + others[i].name + " on " + hit + ". Change the days or times so the two don't share any hours.";
    }
    return "";
  }
  // Windows as compared: the same ones in another order are no change.
  function same(windows) {
    return windows.map(function (w) {
      return JSON.stringify([w.name.trim(), w.days, w.start, w.end, w.u, w.d, w.throttle]);
    }).sort().join();
  }

  /* ── Building blocks ─────────────────────────────────────────── */
  function el(tag, attrs, children) {
    var node = document.createElement(tag);
    Object.keys(attrs || {}).forEach(function (k) {
      if (k === "onclick") node.addEventListener("click", attrs[k]);
      else if (attrs[k] !== undefined && attrs[k] !== false) node.setAttribute(k, attrs[k] === true ? "" : attrs[k]);
    });
    (children || []).forEach(function (c) { if (c) node.append(c); });
    return node;
  }
  function svg(size, width, paths) {
    var t = document.createElement("template");
    t.innerHTML = '<svg width="' + size + '" height="' + size + '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="' +
      width + '" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + paths + "</svg>";
    return t.content.firstChild;
  }
  function button(label, kind, onclick) {
    return el("button", { type: "button", class: "at-btn" + (kind ? " " + kind : ""), onclick: onclick }, [label]);
  }
  // "Go to **Tools**": the names on screen in bold.
  function bold(text) {
    return text.split(/\*\*(.+?)\*\*/).map(function (part, i) { return i % 2 ? el("strong", {}, [part]) : part; });
  }
  function steps(client, lead) {
    return el("div", { class: "at-sched-steps" }, [
      lead && el("span", { class: "at-sched-steps-lead" }, ["Turn it off in " + client.Label + ":"]),
      el("ol", {}, client.Steps.map(function (s) { return el("li", {}, bold(s)); }))]);
  }
  function stillOn(client, at) {
    return el("span", { class: "at-sched-still", role: "status" },
      [el("strong", {}, ["Still on at " + at + "."]), " Make sure the change was saved in " + client.Label + ", then check again."]);
  }
  function calm() { return window.matchMedia("(prefers-reduced-motion: reduce)").matches; }
  // Whether the last thing done was by keyboard, which then needs the
  // focus put somewhere useful when what it was on goes away.
  var byKeyboard = false;
  document.addEventListener("keydown", function () { byKeyboard = true; }, true);
  document.addEventListener("pointerdown", function () { byKeyboard = false; }, true);

  var EASE = { duration: 280, easing: "cubic-bezier(0.2,0.7,0.3,1)" };

  /* A box that eases its own height as what is in it changes, and opens
     from and folds to nothing, so what is below glides. gap is the one its
     flex column leaves after it, folded away too: a grid would keep it to
     the end, and jump. Each move starts from wherever the last had got to. */
  function Ease(gap) {
    var inner = el("div");
    var outer = el("div", { class: "at-ease", hidden: true }, [inner]);
    var size = null, anim = null, folding = false;
    var shut = { height: 0, marginBottom: -gap + "px", opacity: 0, overflow: "clip" };
    function open(h) { return { height: h + "px", marginBottom: 0, opacity: 1, overflow: "clip" }; }
    function still() { return calm() || !outer.animate || !outer.isConnected; }
    function moving() { return !!anim && anim.playState === "running"; }
    function here() {
      var s = getComputedStyle(outer);
      return { height: outer.getBoundingClientRect().height + "px", marginBottom: s.marginBottom, opacity: s.opacity, overflow: "clip" };
    }
    function run(from, to) {
      if (anim) anim.cancel();
      anim = outer.animate([from, to], EASE);
      return anim;
    }
    outer.__moving = moving;
    if (window.ResizeObserver) new ResizeObserver(function () {
      if (outer.hidden || folding) return;
      var was = size, now = { w: inner.offsetWidth, h: inner.offsetHeight };
      size = now;
      if (!was || was.w !== now.w || was.h === now.h || still()) return;
      // One inside that is moving already carries this along.
      if ([].some.call(inner.querySelectorAll(".at-ease"), function (e) { return e.__moving(); })) return;
      run(moving() ? here() : open(was.h), open(now.h));
    }).observe(inner);
    return {
      el: outer,
      set: function (node, atOnce) {
        if (node) {
          var from = outer.hidden ? shut : folding && here();
          inner.replaceChildren(node);
          outer.hidden = folding = false;
          if (!from) return;
          size = { w: inner.offsetWidth, h: inner.offsetHeight };
          if (!atOnce && !still()) run(from, open(size.h));
          return;
        }
        if (outer.hidden || folding) return;
        var done = function () { outer.hidden = true; folding = false; size = null; inner.replaceChildren(); };
        if (atOnce || still()) { if (anim) anim.cancel(); done(); return; }
        folding = true;
        run(here(), shut).onfinish = done;
      }
    };
  }

  // The connection test's own box, for what the check finds.
  function box(state, label, parts) {
    var node = document.getElementById("at-tpl-schedbox").content.firstElementChild.cloneNode(true);
    node.dataset.state = state;
    var flag = node.querySelector(state === "testing" ? '[data-flag="testing"]' : '[data-flag="critical"]');
    node.querySelectorAll("[data-flag]").forEach(function (f) { if (f !== flag) f.remove(); });
    flag.querySelector(".at-flag").append(label);
    if (parts.detail) node.append(el("span", { class: "at-testresult-detail" }, [parts.detail]));
    if (parts.hint) node.append(el("span", { class: "at-testresult-hint" }, [parts.hint]));
    if (parts.more) node.append(el("div", { class: "at-sched-more" }, parts.more));
    return node;
  }

  var NEEDS_TEST = "A successful connection test is required before creating schedules.";

  /* ── The section ─────────────────────────────────────────────── */
  function mount(section) {
    if (section.__schedule) return;
    section.__schedule = true;
    var form = section.closest("form");
    var start = JSON.parse(section.querySelector("script").textContent);
    var field = section.querySelector('[name="windows"]');
    var typeField = form.querySelector('[name="type"]');

    var windows = start.windows;
    var savedType = typeField.value;
    var okValues = start.connected ? form.__savedValues : null; // the details known to work
    var connected = isConnected();
    var opened = same(windows);
    var edit = null;           // the open editor
    var check = "idle";        // idle | checking | on | manual | unreachable | off
    if (windows.length) check = "off";
    var detail = "";           // unreachable's raw error
    var conflict = start.conflict;
    if (conflict) check = "on";
    var cleared = false, wasOn = conflict, asked = 0, foldTimer = 0;

    var top = Ease(12);
    var list = el("div", { class: "at-sched-lock" });
    section.append(top.el, el("div", { class: "at-sched-lockwrap" }, [list]));

    function client() { return start.clients[typeField.value]; }
    function isConnected() { return okValues !== null && okValues !== undefined && window.atFormValues(form) === okValues; }
    // Saved windows for another type of client wait for it to be proven.
    function retyped() { return windows.length > 0 && typeField.value !== savedType; }
    function store() { field.value = JSON.stringify(windows); }

    /* Asking the client. A newer question makes an older answer moot. */
    function ask(what) {
      var mine = ++asked;
      return fetch("/configuration/downloaders/scheduler/" + what, { method: "POST", body: new URLSearchParams(new FormData(form)) })
        .then(function (r) { return r.ok ? r.json() : Promise.reject(new Error("AutoThrottle answered " + r.status)); })
        .catch(function (e) { return { state: what === "off" ? "failed" : "unreachable", detail: e.message }; })
        .then(function (answer) { return mine === asked && section.isConnected ? answer : new Promise(function () {}); });
    }
    function runCheck() {
      setCheck("checking");
      ask("check").then(function (a) { setCheck(a.state, a.detail); });
    }
    function setCheck(next, why) {
      detail = why || "";
      if (next === "on" || next === "manual") wasOn = true;
      if (next === "off") {
        if (wasOn) showCleared();
        wasOn = false;
        conflict = false;
      }
      check = next;
      draw();
      if (next === "off" && edit && byKeyboard) edit.focusFirst();
    }
    // It folds away after a moment, but never while someone is working in
    // the section: the fields would move under the pointer or the cursor.
    function showCleared() {
      cleared = true;
      clearTimeout(foldTimer);
      foldTimer = setTimeout(function leave() {
        if (!section.isConnected) return;
        if (section.matches(":hover") || section.contains(document.activeElement)) { foldTimer = setTimeout(leave, 400); return; }
        cleared = false;
        draw();
      }, 4500);
    }

    /* What stands in the way, in one box. "I'll do it myself" swaps the
       two buttons for the steps; after a failed attempt they start folded,
       as the dialog has just shown them. */
    function checkBox() {
      var c = client();
      if (check === "checking") return box("testing", "Checking…", { hint: "Asking " + c.Label + " whether its own scheduler is on." });
      if (check === "unreachable") return box("failed", "Unreachable", {
        detail: detail,
        hint: "AutoThrottle was unable to detect if " + c.Label + "'s scheduler is on. Check that " + c.Label + " is running and reachable, then try again.",
        more: [el("span", {}, [button("Try again", "at-btn--xs", runCheck)])]
      });
      var manual = check === "manual";
      var self = manual, open = false, checking = false, still = "";
      var first = button("", "at-btn--xs at-btn--primary", function () { if (self) recheck(); else turnOff(); });
      var second = button("", "at-btn--xs", function () {
        if (!self) { self = open = true; }
        else { if (open && !manual) self = false; open = !open; }
        paint();
      });
      var chevron = svg(11, 2.5, '<path d="M6 9l6 6 6-6"/>');
      chevron.classList.add("at-sched-chevron");
      var told = Ease(8); // the steps, and what checking again found
      var actions = el("span", { class: "at-sched-actions" }, [first, second]);
      var more = el("div", { class: "at-sched-more" }, [told.el, actions]);
      function paint() {
        var was = actions.offsetHeight;
        first.textContent = !self ? "Turn it off for me" : checking ? "Checking…" : "Check again";
        first.disabled = checking;
        second.textContent = !self ? "I'll do it myself" : open ? "Hide steps" : "Show steps";
        if (self) { second.append(chevron); second.setAttribute("aria-expanded", String(open)); } else second.removeAttribute("aria-expanded");
        chevron.toggleAttribute("data-open", open);
        var says = [open && steps(c, true), self && still && stillOn(c, still)];
        told.set(says.some(Boolean) ? el("div", { class: "at-sched-told" }, says) : null);
        // Narrow, other wording can take the buttons from two rows to one.
        if (told.el.__moving()) actions.animate([{ marginBottom: was - actions.offsetHeight + "px" }, {}], EASE);
      }
      function recheck() {
        checking = true; still = ""; paint();
        ask("check").then(function (a) {
          if (a.state !== "on") { setCheck(a.state, a.detail); return; }
          checking = false; still = nowClock(); paint();
        });
      }
      paint();
      var why = c.Label + " and AutoThrottle would both change the speed limits and keep undoing each other.";
      var node = box("warning", conflict ? "Schedule not applied" : c.Label + "'s scheduler is on", {
        hint: manual ? "AutoThrottle was unable to disable " + c.Label + "'s schedule."
          : (conflict ? c.Label + "'s own scheduler was turned back on, so your schedule here isn't being applied. " : "") + why
      });
      node.append(more);
      return node;
    }
    function nowClock() { var d = new Date(); return clock(d.getHours() * 60 + d.getMinutes()); }

    function clearedBox() {
      return el("div", { class: "at-sched-cleared", role: "status" }, [
        el("span", { class: "at-sched-mark", "aria-hidden": "true" }, [svg(14, 3.4, '<path d="M5 12.5l4.5 4.5L19 7.5" stroke-dasharray="21"/>')]),
        el("span", { class: "at-sched-cleared-text" }, [
          el("span", { class: "at-sched-cleared-title" }, [client().Label + "'s scheduler is off"]),
          el("span", { class: "at-sched-cleared-note" }, [windows.length ? "Your schedule here applies now." : "You can set up your schedule now."])])]);
    }

    function boxFor(key) {
      if (!key) return null;
      if (key === "test") return box("warning", "Test the connection", { hint: NEEDS_TEST });
      return key === "cleared" ? clearedBox() : checkBox();
    }

    /* Confirm, then working, then it closes itself: the green box says it
       worked. A failure keeps it open with the steps. Outside the form, so
       nothing in it can submit it. */
    function turnOff() {
      var c = client();
      var phase = "confirm", checking = false, still = "";
      var dialog = el("dialog", { class: "at-dialog", id: "sched-dialog" });
      function close() { dialog.close(); dialog.remove(); }
      function failed() { close(); setCheck("manual"); }
      function finish() { close(); setCheck("off"); }
      function paint() {
        var had = dialog.contains(document.activeElement);
        var title, body, more = [], actions;
        if (phase === "failed") {
          title = "Unable to turn off";
          body = "AutoThrottle was unable to disable " + c.Label + "'s schedule. Follow the steps below to turn it off yourself, then check again.";
          more = [steps(c, false), still && stillOn(c, still)];
          var again = button(checking ? "Checking…" : "Check again", "at-btn--primary", function () {
            checking = true; still = ""; paint();
            ask("check").then(function (a) {
              if (a.state === "off") { finish(); return; }
              checking = false;
              if (a.state === "on") still = nowClock(); else { close(); setCheck(a.state, a.detail); return; }
              paint();
            });
          });
          again.disabled = checking;
          actions = [button("Close", "", failed), again];
        } else {
          var working = phase === "working";
          title = "Turn off " + c.Label + "'s " + c.Short + "?";
          body = c.Confirm;
          actions = [button("Cancel", "", close), button(working ? "Turning it off…" : c.ConfirmLabel, "at-btn--primary", function () {
            phase = "working"; paint();
            ask("off").then(function (a) {
              if (a.state === "off") { finish(); return; }
              phase = "failed"; paint();
            });
          })];
          actions.forEach(function (b) { b.disabled = working; });
        }
        dialog.replaceChildren(el("div", { class: "at-dialog-panel" }, [
          el("h3", { class: "at-dialog-title", id: "sched-dialog-title" }, [title]),
          el("p", { class: "at-dialog-body" }, [body])].concat(more, [el("div", { class: "at-dialog-actions" }, actions)])));
        if (had) { var last = actions[actions.length - 1]; if (!last.disabled) last.focus(); }
      }
      dialog.setAttribute("aria-labelledby", "sched-dialog-title");
      dialog.addEventListener("cancel", function (e) {
        e.preventDefault();
        if (phase === "failed") failed(); else if (phase === "confirm") close();
      });
      paint();
      document.getElementById("sheet-body").append(dialog);
      dialog.showModal();
    }

    /* Saved windows. */
    function card(w, i) {
      var from = clockParts(toMin(w.start)), to = clockParts(toMin(w.end));
      var at = function (c) { return el("span", { class: "at-sched-time" }, [c.hm, el("span", {}, [c.ap])]); };
      var rate = section.querySelector("[data-rates]").content.cloneNode(true);
      var unlimited = !w.u && !w.d;
      rate.querySelector(unlimited ? "[data-pair]" : "[data-unlimited]").remove();
      if (!unlimited) [["up", w.u], ["down", w.d]].forEach(function (leg) {
        var n = rate.querySelector('[data-leg="' + leg[0] + '"]');
        n.querySelector("svg").nextSibling.data = leg[1] ? leg[1].toLocaleString("en-US") : "unlimited";
        if (!leg[1]) n.querySelector(".at-rate-unit").remove();
      });
      var editBtn = button("Edit", "at-btn--xs", function () { openEditor(i); });
      var removeBtn = button("Remove", "at-btn--xs at-btn--danger", function () { windows.splice(i, 1); store(); draw(true); focusAdd(); });
      editBtn.disabled = removeBtn.disabled = !!edit;
      editBtn.setAttribute("aria-label", "Edit " + w.name);
      removeBtn.setAttribute("aria-label", "Remove " + w.name);
      return el("div", { class: "at-sched-card" }, [
        el("div", { class: "at-sched-row" }, [
          el("span", { class: "at-sched-who" }, [el("span", { class: "at-sched-name" }, [w.name]),
            el("span", { class: "at-badge at-badge--" + (w.throttle ? "warn" : "good") }, [w.throttle ? "Throttle" : "Don't throttle"])]),
          el("span", { class: "at-sched-actions" }, [editBtn, removeBtn])]),
        el("div", { class: "at-sched-days", role: "img", "aria-label": daysLabel(w.days), title: daysLabel(w.days) },
          DAYS.map(function (d, n) { return el("span", { "aria-hidden": "true", "data-on": w.days.indexOf(n) !== -1 }, [d[0]]); })),
        el("div", { class: "at-sched-row at-sched-row--when" }, [
          el("span", { class: "at-sched-range", role: "img", "aria-label": hours(w) }, [at(from), el("span", { class: "at-sched-dash", "aria-hidden": "true" }), at(to),
            overnight(w) && el("span", { class: "at-sched-next" }, ["next day"])]),
          el("span", { class: "at-sched-rates" }, [rate])])]);
    }

    function focusAdd() {
      var add = list.querySelector("[data-sched-add]");
      if (byKeyboard && add && !add.disabled) add.focus();
    }
    function addTile() {
      var off = !connected;
      return el("button", { type: "button", class: "at-sched-tile", "data-sched-add": true, disabled: off, onclick: function () { openEditor(-1); } }, [
        el("span", { class: "at-sched-tile-icon" }, [svg(18, 2, '<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 2"/>')]),
        el("span", { class: "at-sched-tile-text" }, [
          el("span", { class: "at-sched-tile-title" }, ["Add a time window"]),
          el("span", { class: "at-sched-tile-note" }, [off ? NEEDS_TEST : "Create schedules to override default throttling behavior"])]),
        el("span", { class: "at-sched-tile-end" }, [svg(18, 2, off
          ? '<rect x="5" y="11" width="14" height="9" rx="2"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/>' : '<path d="M12 5v14M5 12h14"/>')])]);
    }

    /* The editor. Built once and updated in place, so typing is never
       interrupted. */
    function openEditor(index) {
      edit = Editor(index, index === -1
        ? { name: "", days: [], start: "00:00", end: "07:00", u: 0, d: 0, throttle: true }
        : Object.assign({}, windows[index], { days: windows[index].days.slice() }));
      // Asked for every new window: it may have been turned back on since.
      if (index === -1 && connected) { check = "checking"; draw(true); runCheck(); } else draw(true);
      if (byKeyboard) edit.focusFirst();
    }
    function closeEditor() {
      var index = edit.index;
      edit = null;
      cleared = false;
      draw(true);
      if (index === -1) focusAdd();
      else if (byKeyboard) { var b = list.querySelectorAll(".at-sched-card .at-btn")[index * 2]; if (b) b.focus(); }
    }

    function Editor(index, w) {
      var isNew = index === -1, was = same([w]);
      var node = section.querySelector("[data-editor]").content.firstElementChild.cloneNode(true);
      var get = function (name) { return node.querySelector('[data-f="' + name + '"]'); };
      var gate = Ease(12), gateKey = null, pending = false;
      node.prepend(gate.el);
      var lock = get("lock"), error = get("error"), save = get("save"), hint = get("endhint");
      ["name", "start", "end"].forEach(function (k) {
        get(k).value = w[k];
        get(k).addEventListener("input", function () { w[k] = get(k).value; update(); });
      });
      ["u", "d"].forEach(function (k) {
        var input = get(k);
        input.value = w[k];
        input.addEventListener("input", function () { w[k] = input.value.trim() === "" && !input.validity.badInput ? 0 : Number(input.value || NaN); update(); });
      });
      var dayButtons = DAYS.map(function (d, n) {
        var b = el("button", { type: "button", class: "at-sched-day", "aria-label": d, onclick: function () {
          var at = w.days.indexOf(n);
          if (at === -1) w.days.push(n); else w.days.splice(at, 1);
          w.days.sort();
          update();
        } }, [d.slice(0, 3)]);
        get("days").append(b);
        return b;
      });
      var streams = [get("throttle"), get("none")];
      streams.forEach(function (b, n) { b.addEventListener("click", function () { w.throttle = n === 0; update(); }); });
      save.textContent = isNew ? "Add window" : "Update window";
      save.addEventListener("click", function () {
        w.name = w.name.trim();
        if (isNew) windows.push(w); else windows[index] = w;
        store();
        closeEditor();
      });
      get("cancel").addEventListener("click", closeEditor);

      function update(atOnce) {
        var others = windows.filter(function (_, i) { return i !== index; });
        var locked = isNew && (!connected || check !== "off");
        var wrong = locked ? "" : problem(w, others);
        dayButtons.forEach(function (b, n) { b.setAttribute("aria-pressed", String(w.days.indexOf(n) !== -1)); });
        streams.forEach(function (b, n) { b.setAttribute("aria-selected", String(w.throttle === (n === 0))); });
        ["u", "d"].forEach(function (k) { get(k + "unit").textContent = w[k] === 0 ? "unlimited" : "KB/s"; });
        hint.hidden = !overnight(w);
        if (!hint.hidden) hint.textContent = "Until " + clock(toMin(w.end)) + " the next day";
        node.toggleAttribute("data-error", !!wrong);
        if (wrong) pending = false;
        error.textContent = wrong || (pending ? "Add this window or cancel it before you save." : "");
        error.hidden = !error.textContent;
        lock.inert = locked;
        save.disabled = locked || !!wrong || !w.name.trim() || !w.days.length || !w.start || !w.end;

        // Its own check only: a conflict or another client is shown above.
        var above = conflict || retyped();
        var key = above || !isNew ? (cleared ? "cleared" : "") : !connected ? "test" : check !== "off" && check !== "idle" ? check + detail : cleared ? "cleared" : "";
        if (key === gateKey) return;
        gateKey = key;
        gate.set(boxFor(key), atOnce);
      }
      update(true);
      return {
        el: node, index: index, update: update,
        changed: function () { return same([w]) !== was; },
        focusFirst: function () { (lock.inert ? get("cancel") : get("name")).focus({ preventScroll: true }); },
        // Save was pressed with this still open.
        remind: function () {
          pending = true;
          update();
          node.scrollIntoView({ block: "nearest", behavior: calm() ? "auto" : "smooth" });
          (save.disabled ? get("cancel") : save).focus({ preventScroll: true });
        }
      };
    }

    var topKey = null;
    function draw(relist, atOnce) {
      var waiting = retyped() && !conflict && (!connected || check !== "off");
      var key = conflict ? "conflict" + check + detail
        : waiting ? (!connected ? "test" : check + detail)
        : cleared && !edit ? "cleared" : "";
      if (key !== topKey) {
        topKey = key;
        top.set(boxFor(key), atOnce);
      }
      list.inert = conflict || waiting;
      if (edit) edit.update();
      if (edit && !relist) return;
      list.replaceChildren.apply(list, windows.map(function (w, i) { return edit && edit.index === i ? edit.el : card(w, i); }).concat([
        edit && edit.index === -1 && edit.el,
        !edit && !windows.length && addTile(),
        !edit && windows.length > 0 && el("span", {}, [addButton()]),
        !edit && windows.length > 0 && el("span", { class: "at-sched-note" }, [connected
          ? "Outside these windows, Default rates apply. " + client().Label + "'s own scheduler must stay off." : NEEDS_TEST])
      ].filter(Boolean)));
    }
    function addButton() {
      var b = button("Add a time window", "", function () { openEditor(-1); });
      b.dataset.schedAdd = "";
      b.disabled = !connected;
      return b;
    }

    /* Other details may mean another client, so what was found no longer
       counts. */
    function recheckConnection() {
      var now = isConnected();
      if (now === connected) { if (!edit) draw(); return; }
      connected = now;
      if (!connected) {
        asked++;
        if (!conflict) { check = "idle"; wasOn = false; }
        cleared = false;
        draw();
        return;
      }
      if (!conflict && !retyped() && windows.length && !(edit && edit.index === -1)) check = "off";
      if (!conflict && check === "idle" && (retyped() || edit)) { runCheck(); return; }
      draw();
    }
    section.__onForm = recheckConnection;
    section.__onTest = function (result) {
      var values = window.atFormValues(form);
      if (result.dataset.state === "connected") okValues = values;
      else if (result.dataset.state === "failed" && okValues === values) okValues = null;
      recheckConnection();
    };
    section.__editor = function () { return edit; };
    // Whether closing would lose anything, a half-filled window included.
    section.__changed = function () { return same(windows) !== opened || !!edit && edit.changed(); };

    // Enter in a window's field must not submit the downloader form.
    section.addEventListener("keydown", function (e) {
      if (e.key === "Enter" && e.target.tagName === "INPUT") e.preventDefault();
    });
    store();
    draw(true, true);
  }

  function sections() { return document.querySelectorAll("[data-schedule]"); }
  function mountAll() { sections().forEach(mount); }
  document.addEventListener("DOMContentLoaded", mountAll);
  document.body.addEventListener("htmx:afterSwap", function (e) {
    mountAll();
    var box = e.detail.target && e.detail.target.id === "dl-form-test" && e.detail.target.querySelector(".at-testresult");
    if (box) sections().forEach(function (s) { s.__onTest(box); });
  });
  ["input", "change"].forEach(function (type) {
    document.addEventListener(type, function (e) {
      var form = e.target.closest && e.target.closest("form");
      var section = form && form.querySelector("[data-schedule]");
      if (section && section.__onForm && !section.contains(e.target)) section.__onForm();
    });
  });
  // An open editor isn't part of what Save stores: finish it first.
  document.addEventListener("submit", function (e) {
    var section = e.target.querySelector("[data-schedule]");
    var open = section && section.__editor && section.__editor();
    if (!open) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    open.remind();
  }, true);
})();
