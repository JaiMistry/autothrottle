/* The app's only front-end code: what server-rendered HTMX can't do. */
(function () {
  "use strict";

  var root = document.documentElement;

  /* ── Theme ──────────────────────────────────────────────────────
     "System" is the absence of data-theme, so prefers-color-scheme applies. */
  var MODES = ["system", "light", "dark"];

  function applyTheme(mode) {
    if (mode === "light" || mode === "dark") root.setAttribute("data-theme", mode);
    else root.removeAttribute("data-theme");
    root.setAttribute("data-theme-mode", mode);
    try { localStorage.setItem("at-theme", mode); } catch (e) {}
  }

  document.addEventListener("click", function (e) {
    var toggle = e.target.closest("[data-theme-cycle]");
    if (!toggle) return;
    var current = root.getAttribute("data-theme-mode") || "system";
    applyTheme(MODES[(MODES.indexOf(current) + 1) % MODES.length]);
  });

  /* ── Sidebar rail ───────────────────────────────────────────────
     The head script applies the stored state before first paint; this
     only handles the toggle. */
  document.addEventListener("click", function (e) {
    if (!e.target.closest("[data-rail-toggle]")) return;
    var collapsed = root.getAttribute("data-rail") === "collapsed";
    glideRail(function () {
      if (collapsed) root.removeAttribute("data-rail");
      else root.setAttribute("data-rail", "collapsed");
    });
    // Per tab, not per browser: a freshly opened app starts expanded.
    try { sessionStorage.setItem("at-rail", collapsed ? "0" : "1"); } catch (e2) {}
  });

  // The two layouts put the icons in different places: each glides from its
  // old one on the rail's own timing, which cancels out the rail's motion.
  // By left and top, not a transform: browsers can paint those a frame
  // apart from the layout, and the logo would flicker.
  function glideRail(change) {
    var shell = document.querySelector(".at-shell");
    var items = [].slice.call(document.querySelectorAll(
      ".at-rail .at-nav-item, .at-rail .at-nav-icon, .at-rail .at-brand img, .at-rail-theme, .at-rail-foot form svg"));
    var from = items.map(function (el) { return el.getBoundingClientRect(); });
    items.forEach(function (el) { if (el.__glide) el.__glide.cancel(); });
    change();
    var width = shell && shell.getAnimations && shell.getAnimations()[0];
    if (!width) return; // reduced motion
    var timing = { duration: width.effect.getTiming().duration, easing: getComputedStyle(shell).transitionTimingFunction };
    function glide(el, from, to) { el.__glide = el.animate([from, to], timing); }
    var rowDy = 0;
    items.map(function (el) { return el.getBoundingClientRect(); }).forEach(function (to, i) {
      var el = items[i], dx = from[i].left - to.left, dy = from[i].top - to.top;
      if (el.matches(".at-nav-item")) { dx = 0; rowDy = dy; }
      else if (el.matches(".at-nav-icon")) dy -= rowDy; // carried by its row
      glide(el, { left: dx + "px", top: dy + "px" }, { left: 0, top: 0 });
    });
    document.querySelectorAll(".at-rail .at-nav-label, .at-rail .at-rail-name, .at-rail-toggle").forEach(function (el) { glide(el, { opacity: 0 }, { opacity: 1 }); });
  }

  /* ── The banner's end time ──────────────────────────────────────
     The time is the server's, wherever the browser is. */
  function minutesUntil(form, time) {
    var now = Math.floor(Date.now() / 60000) + Number(form.dataset.utcOffset);
    var left = (Number(time.slice(0, 2)) * 60 + Number(time.slice(3, 5)) - now % 1440 + 1440) % 1440;
    return left || 1440; // this very minute is tomorrow's
  }
  function showUntil(form) {
    var time = form.elements.until.value, left = time && minutesUntil(form, time);
    form.querySelector(".at-paused-in").textContent = !left ? "" :
      "in " + (left < 60 ? left + " min" : Math.floor(left / 60) + "hr " + left % 60 + "m");
  }
  function editUntil(banner, on) {
    var form = banner.querySelector(".at-paused-editor");
    banner.toggleAttribute("data-editing", on);
    if (!on) { form.reset(); banner.querySelector("[data-pause-edit]").focus(); return; }
    if (!form.elements.until.value) {
      // An hour from now, on the next 5 minutes.
      var at = Math.ceil((Math.floor(Date.now() / 60000) + Number(form.dataset.utcOffset) + 60) / 5) * 5 % 1440;
      form.elements.until.value = String(Math.floor(at / 60)).padStart(2, "0") + ":" + String(at % 60).padStart(2, "0");
    }
    showUntil(form);
    form.elements.until.focus();
  }
  document.addEventListener("click", function (e) {
    var button = e.target.closest("[data-pause-edit], [data-pause-cancel]");
    if (button) editUntil(button.closest(".at-paused"), button.hasAttribute("data-pause-edit"));
  });
  document.addEventListener("input", function (e) {
    if (e.target.matches(".at-paused-editor input")) showUntil(e.target.form);
  });
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape" && e.target.closest && e.target.closest(".at-paused-editor")) editUntil(e.target.closest(".at-paused"), false);
  });

  /* Release the transition suppression once a frame has been painted. */
  requestAnimationFrame(function () {
    requestAnimationFrame(function () { root.classList.remove("at-boot"); });
  });

  /* ── Mobile drawer ──────────────────────────────────────────────
     Always mounted, so it has something to transition from. */
  function setDrawer(open) {
    document.body.setAttribute("data-drawer", open ? "1" : "0");
    var scrim = document.querySelector(".at-drawer-scrim");
    if (scrim) scrim.hidden = !open;
    var opener = document.querySelector("[data-drawer-open]");
    if (opener) opener.setAttribute("aria-expanded", open ? "true" : "false");
  }
  document.addEventListener("click", function (e) {
    if (e.target.closest("[data-drawer-open]")) { setDrawer(true); return; }
    if (e.target.closest("[data-drawer-close]")) { setDrawer(false); return; }
    // Choosing a destination closes the menu.
    if (e.target.closest(".at-rail a")) setDrawer(false);
  });
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    setDrawer(false);
    // A dialog over the drawer takes the first Esc itself.
    if (document.querySelector("dialog[open]")) return;
    // Or the same Esc would close the question it opens.
    if (sheetChanged()) e.preventDefault();
    leaveSheet(closeSheet);
  });

  /* ── Connections drawer ──────────────────────────────────────────
     Opens once a form has loaded into it, and keeps the form while
     sliding shut. */
  var sheetReturn = null;
  function setSheet(open) {
    var sheet = document.getElementById("sheet");
    if (!sheet) return;
    sheet.classList.toggle("open", open);
    sheet.inert = !open;
    var scrim = document.querySelector(".at-sheet-scrim");
    if (scrim) scrim.classList.toggle("open", open);
    keepEditing();
    if (open) {
      sheet.scrollTop = 0;
      var first = sheet.querySelector("input:not([type=hidden]), select");
      if (first) first.focus({ preventScroll: true });
    } else if (sheetReturn && document.contains(sheetReturn)) {
      sheetReturn.focus();
    }
  }
  document.addEventListener("click", function (e) {
    var opener = e.target.closest("[data-sheet-open]");
    if (opener) sheetReturn = opener;
    if (e.target.closest("[data-sheet-close]")) leaveSheet(closeSheet);
  });
  function closeSheet() { setSheet(false); }

  /* ── Unsaved changes ─────────────────────────────────────────────
     Leaving the drawer asks first when Save would store something else
     than when it opened. */
  // Once every other script has set the new form up.
  function noteOpened() {
    setTimeout(function () {
      var form = document.querySelector("#sheet form[data-require]");
      if (form && form.__opened === undefined) form.__opened = window.atStoredValues(form);
    });
  }
  document.addEventListener("DOMContentLoaded", noteOpened);
  function openForm() { return document.querySelector("#sheet.open form[data-require]"); }
  function sheetChanged() {
    var form = openForm();
    if (!form || form.__opened === undefined) return false;
    var section = form.querySelector("[data-schedule]");
    return window.atStoredValues(form) !== form.__opened || !!(section && section.__changed && section.__changed());
  }

  var leaving = null; // what to do once the changes are given up
  function leaveSheet(go) {
    var dialog = document.getElementById("discard-dialog");
    if (!dialog || !sheetChanged()) { go(); return; }
    var form = openForm();
    dialog.querySelector(".at-dialog-body").textContent = form.hasAttribute("data-editing")
      ? "Your changes to " + form.elements.name.defaultValue + " haven't been saved."
      : "What you entered hasn't been saved.";
    leaving = go;
    dialog.showModal();
  }
  function keepEditing() {
    var dialog = document.getElementById("discard-dialog");
    if (dialog && dialog.open) dialog.close();
  }
  document.addEventListener("click", function (e) {
    if (e.target.closest("[data-discard-keep]")) { keepEditing(); return; }
    if (!e.target.closest("[data-discard]")) return;
    delete openForm().__opened;
    keepEditing();
    leaving();
  });
  // A link, or another entry's Edit, leaves the form too. Caught before
  // htmx sees the click, and clicked again once that's settled.
  document.addEventListener("click", function (e) {
    var link = e.target.closest("a[href], [data-sheet-open]");
    if (!link || link.target === "_blank" || e.ctrlKey || e.metaKey || e.shiftKey || !sheetChanged()) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    leaveSheet(function () { link.click(); });
  }, true);
  document.body.addEventListener("htmx:afterSwap", function (e) {
    if (!e.detail.target || e.detail.target.id !== "sheet-body") return;
    noteOpened();
    keepEditing();
    var sheet = document.getElementById("sheet");
    var result = sheet.querySelector("#dl-form-test .at-testresult");
    // A save whose test failed: the form comes back as saved, still open.
    if (sheet.classList.contains("open") && result) {
      showResult(result);
      var save = sheet.querySelector("[data-submit]");
      if (save) save.focus({ preventScroll: true });
      return;
    }
    setSheet(true);
  });
  function showResult(box) {
    var still = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    box.scrollIntoView({ block: "nearest", behavior: still ? "auto" : "smooth" });
  }
  // A save refused before its test ran leaves no "Testing…" behind.
  document.body.addEventListener("htmx:afterSwap", function (e) {
    if (!e.detail.target || e.detail.target.id !== "sheet-error") return;
    var testing = document.querySelector('#dl-form-test .at-testresult[data-state="testing"]');
    if (testing) testing.remove();
    e.detail.target.scrollIntoView({ block: "nearest" });
  });
  // A test's answer lands under the buttons, which may be below the fold.
  document.body.addEventListener("htmx:afterSwap", function (e) {
    var box = e.detail.target && /-form-test$/.test(e.detail.target.id) && e.detail.target.firstElementChild;
    if (box) showResult(box);
  });

  // A hint near the panel's right edge is nudged left to fit inside it.
  ["mouseover", "focusin"].forEach(function (type) {
    document.addEventListener(type, function (e) {
      var hint = e.target.closest && e.target.closest(".at-ratepair-legend .at-hint");
      if (!hint || hint.contains(e.relatedTarget)) return;
      var anchor = hint.querySelector(".at-hint-anchor");
      anchor.style.left = "";
      var box = hint.closest(".at-sheet") || document.documentElement;
      var edge = box.getBoundingClientRect().left + box.clientLeft + box.clientWidth;
      var over = anchor.getBoundingClientRect().right - (edge - 12);
      if (over > 0) anchor.style.left = (-6 - Math.ceil(over)) + "px";
    });
  });
  document.body.addEventListener("at-sheet-close", function () {
    var dialog = document.querySelector("#sheet dialog[open]"); // Delete's
    if (dialog) dialog.close();
    setSheet(false);
  });

  /* ── Toast ───────────────────────────────────────────────────────
     The server's markup, out of band. It leaves by itself, and stays
     while the pointer rests on it. */
  document.body.addEventListener("htmx:oobAfterSwap", function (e) {
    var toast = e.detail.target && e.detail.target.id === "toasts" && e.detail.target.querySelector(".at-toast");
    if (!toast) return;
    var timer;
    function wait() {
      timer = setTimeout(function () {
        toast.classList.add("leaving");
        setTimeout(function () { toast.remove(); }, 200);
      }, 4500);
    }
    toast.addEventListener("mouseenter", function () { clearTimeout(timer); });
    toast.addEventListener("mouseleave", wait);
    wait();
  });

  /* ── Status dots ────────────────────────────────────────────────
     One fixed hover card for every dot, so a table's horizontal scroll
     can't clip it. */
  function showTip(dot) {
    var tip = document.querySelector(".at-st-tip");
    if (!tip) return;
    var r = dot.getBoundingClientRect();
    tip.dataset.tone = dot.dataset.tone;
    tip.firstElementChild.textContent = dot.dataset.label;
    tip.lastElementChild.textContent = dot.dataset.detail;
    tip.style.left = (r.left - 2) + "px";
    tip.style.top = (r.top - 6) + "px";
    tip.classList.add("on");
  }
  function hideTip() {
    var tip = document.querySelector(".at-st-tip");
    if (tip) tip.classList.remove("on");
  }
  ["mouseover", "focusin"].forEach(function (type) {
    document.addEventListener(type, function (e) {
      var dot = e.target.closest && e.target.closest(".at-st");
      if (dot) showTip(dot);
    });
  });
  ["mouseout", "focusout"].forEach(function (type) {
    document.addEventListener(type, function (e) {
      var dot = e.target.closest && e.target.closest(".at-st");
      if (dot && !dot.contains(e.relatedTarget)) hideTip();
    });
  });
  window.addEventListener("scroll", hideTip, true);

  // Connections' live refresh updates each dot and session count in
  // place, so a hovered or focused dot keeps its hover card.
  document.body.addEventListener("htmx:afterRequest", function (e) {
    if (!e.detail.elt || e.detail.elt.id !== "conn-live" || !e.detail.successful) return;
    var parsed = document.createElement("div");
    parsed.innerHTML = e.detail.xhr.responseText;
    [].forEach.call(parsed.children, function (fresh) {
      var el = fresh.id && document.getElementById(fresh.id);
      if (!el) return;
      if (fresh.classList.contains("at-st")) {
        ["data-tone", "data-caution", "data-label", "data-detail", "aria-label"].forEach(function (a) {
          if (el.getAttribute(a) !== fresh.getAttribute(a)) el.setAttribute(a, fresh.getAttribute(a));
        });
        var tip = document.querySelector(".at-st-tip.on");
        if (tip && (el.matches(":hover") || el === document.activeElement)) showTip(el);
      } else if (el.textContent !== fresh.textContent) {
        el.textContent = fresh.textContent;
      }
    });
  });

  /* ── Two-row cap ────────────────────────────────────────────────
     The Dashboard's list cards show two rows and scroll past that. Row
     height varies with wrapping, so the cap is measured, not CSS. */
  function capList(list) {
    var rows = list.children;
    if (rows.length < 3) {
      list.style.maxHeight = "";
      list.style.overflowY = "";
      return;
    }
    // At natural heights, with the scrollbar there: grid-auto-rows: 1fr
    // stretches every row to the tallest, and a scrollbar can wrap a line.
    // The cap stays on, so the list keeps its scroll position.
    list.style.gridAutoRows = "min-content";
    list.style.alignContent = "start";
    list.style.overflowY = "scroll";
    var two = rows[1].getBoundingClientRect().bottom - rows[0].getBoundingClientRect().top;
    list.style.gridAutoRows = "";
    list.style.alignContent = "";
    list.style.overflowY = "auto";
    if (two) list.style.maxHeight = Math.ceil(two) + "px";
  }

  var observer = window.ResizeObserver ? new ResizeObserver(function (entries) {
    entries.forEach(function (entry) { capList(entry.target); });
  }) : null;

  // Measured against the live document, never a swap's target: after an
  // outerHTML swap the target is the detached old element, which
  // measures 0. Disconnecting first drops references to detached rows.
  function bindCaps() {
    if (observer) observer.disconnect();
    document.querySelectorAll("[data-cap-rows]").forEach(function (list) {
      capList(list);
      if (!observer) return;
      observer.observe(list);
      // Each row too: a capped list no longer resizes when a row grows.
      list.querySelectorAll(":scope > *").forEach(function (row) { observer.observe(row); });
    });
  }

  document.addEventListener("DOMContentLoaded", function () { bindCaps(); });

  /* ── Keeping the scroll containers alive ───────────────────────────
     Recreating a list's scroll container on refresh resets its scroll
     offset, and Firefox flashes its overlay scrollbar whenever
     scrollHeight changes — even when children are replaced in place. So
     incoming rows are merged node by node into the existing element.
     Headless browsers draw classic scrollbars and can't show the flash. */
  var liveScrollers = [];

  /* Makes target's children match source's, touching only what differs.
     target's own attributes are left alone: the measured cap lives there. */
  function mergeChildren(target, source) {
    var t = target.firstChild, s = source.firstChild;
    while (t && s) {
      var nextT = t.nextSibling, nextS = s.nextSibling;
      if (t.nodeType !== s.nodeType || t.nodeName !== s.nodeName) {
        target.replaceChild(s, t);
      } else if (t.nodeType === 3 || t.nodeType === 8) {
        if (t.nodeValue !== s.nodeValue) t.nodeValue = s.nodeValue;
      } else if (t.nodeType === 1) {
        mergeAttributes(t, s);
        mergeChildren(t, s);
      }
      t = nextT;
      s = nextS;
    }
    while (s) {                       // rows the refresh added
      var addS = s.nextSibling;
      target.appendChild(s);
      s = addS;
    }
    while (t) {                       // rows the refresh dropped
      var dropT = t.nextSibling;
      target.removeChild(t);
      t = dropT;
    }
  }

  function mergeAttributes(target, source) {
    for (var i = source.attributes.length - 1; i >= 0; i--) {
      var attr = source.attributes[i];
      if (target.getAttribute(attr.name) !== attr.value) {
        target.setAttribute(attr.name, attr.value);
      }
    }
    // A cap list's measured style and signature are client state the
    // server copy lacks; stripping them would remeasure on every refresh.
    var keepsOwnState = target.hasAttribute("data-cap-rows");
    for (var j = target.attributes.length - 1; j >= 0; j--) {
      var own = target.attributes[j];
      if (source.hasAttribute(own.name)) continue;
      if (keepsOwnState && own.name === "style") continue;
      target.removeAttribute(own.name);
    }
  }

  function stashScrollers() {
    // Read now: detached by the swap, they report zero.
    liveScrollers = [].slice.call(document.querySelectorAll("[data-cap-rows]"))
      .map(function (el) { return { el: el, offset: el.scrollTop }; });
  }

  function restoreScrollers() {
    var incoming = [].slice.call(document.querySelectorAll("[data-cap-rows]"));
    // Positional matching, so only attempt it when the shape is identical.
    if (!liveScrollers.length || incoming.length !== liveScrollers.length) return;
    incoming.forEach(function (fresh, i) {
      var entry = liveScrollers[i];
      var kept = entry && entry.el;
      if (!kept || kept === fresh || !fresh.parentNode) return;
      mergeChildren(kept, fresh);
      fresh.replaceWith(kept);
      if (entry.offset) kept.scrollTop = entry.offset;
    });
    liveScrollers = [];
  }

  /* The Dashboard's live block is merged, never swapped: re-parenting a
     kept list into a rebuilt card also makes Firefox redraw (and flash)
     its scrollbar. Nothing is detached, re-parented or recreated. */
  function mergeLiveBlock(e) {
    var target = e.detail.target;
    if (!target || target.id !== "dash-live") return false;
    var body = e.detail.serverResponse;
    if (typeof body !== "string" || !body) return false;

    var parsed = document.createElement("div");
    parsed.innerHTML = body;
    var incoming = parsed.firstElementChild;
    if (!incoming || incoming.id !== "dash-live") return false;

    mergeAttributes(target, incoming);
    mergeChildren(target, incoming);
    swapOutOfBand(parsed, incoming);
    return true;
  }

  /* htmx applies a response's hx-swap-oob elements only in a swap it makes
     itself, and the merge cancels that one: the header's status pill and
     actions would keep the state of the last full page load. Each replaces
     its namesake only when it changed, so the pill's animation doesn't
     restart on every refresh. */
  function swapOutOfBand(parsed, merged) {
    [].slice.call(parsed.children).forEach(function (el) {
      if (el === merged || !el.id || !el.hasAttribute("hx-swap-oob")) return;
      var current = document.getElementById(el.id);
      if (!current) return;
      el.removeAttribute("hx-swap-oob");
      if (current.outerHTML === el.outerHTML) return;
      current.replaceWith(el);
      htmx.process(el);
    });
  }

  document.body.addEventListener("htmx:beforeSwap", function (e) {
    // A whole page aimed anywhere but the body would nest inside the app:
    // a second app (an inherited hx-target does it), or the sign-in page
    // reached through a redirect. Load it instead.
    var body = e.detail.serverResponse;
    // The menu's links take the content column from a whole page on
    // purpose, as long as it is an app page: the sign-in page has none.
    var nav = e.detail.requestConfig && e.detail.requestConfig.elt && e.detail.requestConfig.elt.closest &&
      e.detail.requestConfig.elt.closest("[data-nav]");
    var appPage = typeof body === "string" && /class="at-main-col"/.test(body);
    if (e.detail.target !== document.body && typeof body === "string" && /^\s*<!doctype html/i.test(body) &&
        !(nav && appPage)) {
      e.detail.shouldSwap = false;
      console.warn("AutoThrottle: a full page was aimed at #" + (e.detail.target && e.detail.target.id) + "; loading it instead");
      window.location.assign(e.detail.xhr.responseURL || window.location.href);
      return;
    }
    // A rejected form comes back 422 with the reason; htmx drops non-2xx
    // by default, which would leave the button looking dead.
    if (e.detail.xhr && e.detail.xhr.status === 422) {
      e.detail.shouldSwap = true;
      e.detail.isError = false;
      return;
    }
    // A refresh would take the banner's time field away mid-edit. Once
    // throttling is back on there is nothing left to edit.
    if (e.detail.target && e.detail.target.id === "paused-banner" && e.detail.target.querySelector("[data-editing]") && /class="at-paused"/.test(body)) {
      e.detail.shouldSwap = false;
      return;
    }
    if (mergeLiveBlock(e)) {
      e.detail.shouldSwap = false;
      // No afterSwap follows a cancelled swap, so announce it instead.
      bindCaps();
      document.body.dispatchEvent(new CustomEvent("at:merged"));
      return;
    }
    stashScrollers();
  });

  document.body.addEventListener("htmx:afterSwap", function (e) {
    restoreScrollers();
    // A boosted navigation brings a fresh, hidden scrim; re-sync it.
    setDrawer(document.body.getAttribute("data-drawer") === "1");
    bindCaps();

    // A swap that replaced the focused element drops focus to <body>;
    // put it back on what was pressed.
    var trigger = e.detail.requestConfig && e.detail.requestConfig.elt;
    if (trigger && document.activeElement === document.body && document.contains(trigger)) {
      trigger.focus({ preventScroll: true });
    }
  });
})();

/* ── Page changes ─────────────────────────────────────────────────
   A menu link swaps only the content column, so the bar and menu stay
   put and the mobile drawer finishes sliding away. The tapped item lights
   up at once, the content dims while the next page loads, and the new
   page fades in when it lands. */
(function () {
  "use strict";

  function navLink(elt) { return elt && elt.closest ? elt.closest("[data-nav]") : null; }
  function column() { return document.querySelector(".at-main-col"); }

  // The menu outlives the swap, so it is told which page is current.
  function markCurrent(path) {
    document.querySelectorAll(".at-rail .at-nav-item").forEach(function (a) {
      if (new URL(a.href, location.href).pathname === path) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    });
  }

  document.body.addEventListener("htmx:beforeRequest", function (e) {
    var link = navLink(e.detail.elt);
    if (!link) return;
    markCurrent(new URL(link.href, location.href).pathname);
    var col = column();
    if (col) col.classList.add("at-leaving");
  });

  // A failed load leaves the page as it was.
  document.body.addEventListener("htmx:afterRequest", function (e) {
    if (!navLink(e.detail.elt) || e.detail.successful) return;
    var col = column();
    if (col) col.classList.remove("at-leaving");
    markCurrent(location.pathname);
  });

  document.body.addEventListener("htmx:afterSwap", function (e) {
    var link = navLink(e.detail.requestConfig && e.detail.requestConfig.elt);
    if (!link) return;
    markCurrent(new URL(link.href, location.href).pathname);
    var col = column();
    if (!col) return;
    col.classList.add("at-entering");
    // Its own fade, not one bubbling up from inside the page.
    col.addEventListener("animationend", function done(ev) {
      if (ev.target !== col) return;
      col.classList.remove("at-entering");
      col.removeEventListener("animationend", done);
    });
  });

  // Back and forward restore a saved page, menu included. It was saved as
  // it was being left, so still dimmed.
  document.body.addEventListener("htmx:historyRestore", function () {
    var col = column();
    if (col) col.classList.remove("at-leaving", "at-entering");
    markCurrent(location.pathname);
  });
})();

/* ── Credential method sub-tabs ───────────────────────────────────
   Plex takes a token or a sign-in; Emby and Jellyfin only a key. */
(function () {
  "use strict";

  function syncCredentialUI(form) {
    if (!form) return;
    var type = form.querySelector('select[name="type"]');
    if (!type || !form.querySelector("[data-credgroup]")) return;
    var isPlex = type.value === "plex";
    form.querySelectorAll("[data-credgroup]").forEach(function (group) {
      group.hidden = group.dataset.credgroup !== (isPlex ? "plex" : "apikey");
    });
    if (isPlex) {
      var active = form.querySelector('[data-credtab][aria-selected="true"]');
      showPane(form, active ? active.dataset.credtab : "token");
    } else {
      // Sign-in is Plex-only, so fall back to the token pane.
      form.querySelectorAll("[data-credtab]").forEach(function (t) {
        t.setAttribute("aria-selected", String(t.dataset.credtab === "token"));
      });
      showPane(form, "token");
    }
    syncDisabled(form);
  }

  // Hidden inputs still submit, so whatever can't be seen is disabled.
  function syncDisabled(form) {
    form.querySelectorAll("[data-credgroup], [data-credpane]").forEach(function (box) {
      var off = box.hidden || !!box.closest("[data-credgroup][hidden]");
      box.querySelectorAll("input, select, textarea").forEach(function (el) {
        el.disabled = off;
      });
    });
  }

  function showPane(form, name) {
    form.querySelectorAll("[data-credpane]").forEach(function (pane) {
      pane.hidden = pane.dataset.credpane !== name;
    });
    syncDisabled(form);
  }

  /* Playback clock: counts forward between server updates and re-syncs
     on each, reading its state from the element so nothing goes stale. */
  function pad(n) { return String(n).padStart(2, "0"); }

  function timecode(ms) {
    var t = Math.max(0, Math.floor(ms / 1000));
    var h = Math.floor(t / 3600), m = Math.floor((t % 3600) / 60), sec = t % 60;
    return h > 0 ? h + ":" + pad(m) + ":" + pad(sec) : m + ":" + pad(sec);
  }

  function paintPlayback() {
    document.querySelectorAll(".at-session-progress[data-position-ms]").forEach(function (el) {
      var total = Number(el.dataset.durationMs) || 0;
      if (!total) return;
      var server = Number(el.dataset.positionMs) || 0;
      var paused = el.dataset.paused === "1";

      // Re-baseline on each new report, pause or resume.
      var state = el.__atPlay;
      if (!state || state.server !== server || state.paused !== paused) {
        state = el.__atPlay = { server: server, paused: paused, since: Date.now() };
      }

      var at = paused ? server : Math.min(total, server + (Date.now() - state.since));
      var time = el.querySelector(".at-session-time");
      var fill = el.querySelector(".at-session-fill");
      if (time) time.textContent = timecode(at) + " / " + timecode(total);
      if (fill) fill.style.width = Math.max(0, Math.min(100, Math.round((at / total) * 100))) + "%";
    });
  }

  function startPlaybackTick() {
    // One interval for the page's life; it walks whatever is on screen.
    if (!window.__atPlayTick) {
      window.__atPlayTick = setInterval(paintPlayback, 1000);
    }
    paintPlayback();
  }

  // Uptime is recomputed from the boot timestamp, so a tab that slept
  // stays right.
  var uptimeTimer = null;
  function startUptime() {
    clearInterval(uptimeTimer);
    var el = document.querySelector("[data-uptime-since]");
    if (!el) return;
    var boot = Number(el.dataset.uptimeSince);
    if (!boot) return;
    var tick = function () {
      if (!el.isConnected) { clearInterval(uptimeTimer); return; }
      var secs = Math.max(0, Math.floor((Date.now() - boot) / 1000));
      el.textContent =
        Math.floor(secs / 86400) + "d : " + pad(Math.floor((secs % 86400) / 3600)) +
        "h : " + pad(Math.floor((secs % 3600) / 60)) + "m : " + pad(secs % 60) + "s";
    };
    uptimeTimer = setInterval(tick, 1000);
    tick();
  }

  // Nothing can be submitted until it can succeed; each form declares
  // its own requirements.
  function gateSubmit(form) {
    var require = form.getAttribute("data-require");
    var submit = form.querySelector("[data-submit]");
    if (!require || !submit) return;
    var val = function (name) {
      var el = form.querySelector('[name="' + name + '"]');
      return el && !el.disabled && !el.closest("[hidden]") ? el.value.trim() : "";
    };
    // A new connection needs a passing test. An edit needs one only once
    // a tested field changes; changing it back counts as unchanged.
    if (form.hasAttribute("data-editing") && form.__savedValues === undefined) {
      form.__savedValues = formValues(form);
      form.__savedUrl = val("url");
      form.__savedUser = val("username");
    }
    // A saved credential only goes to its saved address and username;
    // change either and it must be retyped (the server agrees).
    var stored = form.getAttribute("data-hascredential") === "1";
    var moved = stored && form.hasAttribute("data-editing") &&
      (!sameOrigin(form.__savedUrl, val("url")) || (form.__savedUser !== undefined && form.__savedUser !== val("username")));
    form.querySelectorAll("[data-keep-hint]").forEach(function (hint) {
      hint.hidden = !moved;
    });
    // A downloader is stored either way, and tested as it's saved.
    var ok = form.hasAttribute("data-savetests") ||
      !!form.querySelector('.at-testresult[data-state="connected"]') ||
      (form.hasAttribute("data-editing") && formValues(form) === form.__savedValues);
    require.split(",").forEach(function (need) {
      if (need === "credential") {
        // A stored credential or a Plex sign-in token counts too.
        ok = ok && (!!val("token") || !!val("api_token") || !!val("plex_token") || (stored && !moved));
      } else {
        ok = ok && !!val(need);
      }
    });
    if (moved && form.querySelector('[name="password"]') && !val("password")) ok = false;
    submit.disabled = !ok;
  }

  function sameOrigin(a, b) {
    try {
      var x = new URL(a), y = new URL(b);
      return x.protocol === y.protocol && x.host.toLowerCase() === y.host.toLowerCase();
    } catch (e) {
      return a === b;
    }
  }

  function gateAllSubmits() {
    document.querySelectorAll("form[data-require]").forEach(gateSubmit);
  }

  /* A pass covers the values tested: changing one retires it (a failure
     stays, to explain the outlined field). "Changed" compares values, not
     events. Name, rates and checkboxes aren't tested, so don't count. */
  var TESTED_FIELDS = ["type", "url", "token", "api_token", "plex_token", "username", "password"];
  /* A blank credential keeps the saved one, so it reads the same as one
     that is switched off: the drawer switches off the other type's field
     after the saved values are read, and a rename looked like a change. */
  var CREDENTIAL_FIELDS = ["token", "api_token", "plex_token", "password"];
  function formValues(form) {
    var pairs = [];
    new FormData(form).forEach(function (value, name) {
      if (TESTED_FIELDS.indexOf(name) === -1) return;
      if (value === "" && CREDENTIAL_FIELDS.indexOf(name) !== -1) return;
      pairs.push(name + "=" + value);
    });
    return pairs.join("&");
  }
  window.atFormValues = formValues; // schedule.js goes by the same ones

  /* What Save would store, for the unsaved changes check: a stray space, a
     rate of 0 left blank or a change put back isn't one. */
  function storedValues(form) {
    var pairs = [];
    new FormData(form).forEach(function (value, name) {
      // The time windows answer for themselves (schedule.js).
      if (name === "csrf_token" || name === "windows") return;
      var input = form.elements[name];
      if (CREDENTIAL_FIELDS.indexOf(name) !== -1) {
        if (value === "") return; // keeps the saved one
      } else if (input.type === "number") {
        value = input.validity.badInput ? "not a number" : String(Number(value));
      } else {
        value = value.trim();
      }
      pairs.push(name + "=" + value);
    });
    return pairs.join("\n");
  }
  window.atStoredValues = storedValues;

  // A new entry is named after its type until someone types a name.
  document.addEventListener("change", function (e) {
    var select = e.target;
    if (!select.matches || !select.matches('select[name="type"]')) return;
    var name = select.form && select.form.querySelector("[data-autoname]");
    if (!name || (name.value.trim() !== name.dataset.autoname && name.value.trim() !== "")) return;
    name.value = name.dataset.autoname = select.options[select.selectedIndex].text;
  });

  /* Fields only some types have (data-types lists them) are hidden, and
     switched off so they don't submit, for the others. Before the saved
     values are read on render, and before the gate on a change: a field
     switching off afterwards would read as an edit. */
  function syncTypeFields(form) {
    var type = form && form.querySelector('select[name="type"]');
    if (!type) return;
    // The URL's example is that type's usual address and port.
    var chosen = type.options[type.selectedIndex];
    var url = form.querySelector('input[name="url"]');
    if (url && chosen && chosen.getAttribute("data-placeholder")) url.placeholder = chosen.getAttribute("data-placeholder");
    form.querySelectorAll("[data-types]").forEach(function (el) {
      var on = el.getAttribute("data-types").split(" ").indexOf(type.value) !== -1;
      el.hidden = !on;
      el.querySelectorAll("input, select, textarea").forEach(function (input) {
        input.disabled = !on;
      });
    });
  }

  document.addEventListener("change", function (e) {
    if (e.target.matches && e.target.matches('select[name="type"]')) syncTypeFields(e.target.form);
  });

  function retireTestResult(form) {
    var passed = form.querySelector('.at-testresult[data-state="connected"]');
    if (passed && form.__testedValues !== formValues(form)) passed.remove();
  }

  function fieldEdited(e) {
    var form = e.target.closest("form[data-require]");
    if (!form) return;
    retireTestResult(form);
    gateSubmit(form);
  }

  document.addEventListener("input", fieldEdited);
  document.addEventListener("change", fieldEdited);

  // Remember exactly what passed, at the moment it passes.
  document.body.addEventListener("htmx:afterSwap", function (e) {
    var form = e.detail.target && e.detail.target.closest && e.detail.target.closest("form[data-require]");
    if (form && form.querySelector('.at-testresult[data-state="connected"]')) {
      form.__testedValues = formValues(form);
    }
  });

  // A failed test names the field(s) to outline.
  var testFieldSelectors = {
    name: '[name="name"]',
    url: '[name="url"]',
    credential: '[name="token"], [name="api_token"], [name="password"], [name="username"]',
  };

  function testFieldSelector(box) {
    var parts = (box.dataset.field || "").split(/\s+/).filter(Boolean)
      .map(function (f) { return testFieldSelectors[f]; }).filter(Boolean);
    return parts.length ? parts.join(", ") : null;
  }

  function markTestField(box) {
    var form = box && box.closest("form");
    if (!form) return;
    form.querySelectorAll(".at-input--invalid").forEach(function (el) {
      el.classList.remove("at-input--invalid");
    });
    var sel = testFieldSelector(box);
    if (!sel) return;
    form.querySelectorAll(sel).forEach(function (el) {
      if (!el.closest("[hidden]")) el.classList.add("at-input--invalid");
    });
  }

  function syncTestFields() {
    document.querySelectorAll("form .at-testresult").forEach(markTestField);
  }

  // Editing a blamed field retires the failure.
  document.addEventListener("input", function (e) {
    var form = e.target.closest("form");
    if (!form) return;
    var box = form.querySelector(".at-testresult[data-field]");
    if (!box) return;
    var sel = testFieldSelector(box);
    if (sel && e.target.matches(sel)) {
      form.querySelectorAll(".at-input--invalid").forEach(function (el) {
        el.classList.remove("at-input--invalid");
      });
      box.remove();
    }
  });

  // Browsers only allow the Plex popup inside the click, before the auth
  // URL is known: open it blank, then point it at Plex.
  var plexWindow = null;
  var plexWatch = null;

  function stopPlexWatch() {
    if (plexWatch) { clearInterval(plexWatch); plexWatch = null; }
  }

  function watchPlexWindow() {
    if (plexWatch) return;
    plexWatch = setInterval(function () {
      if (plexWindow && !plexWindow.closed) return;
      stopPlexWatch();
      // Grace for one poll: approving closes the window just before the
      // poll that collects the token.
      setTimeout(function () {
        var panel = document.querySelector('.at-plexsignin[data-state="waiting"]');
        if (!panel) return;
        var form = panel.closest("form");
        var csrf = form && form.querySelector('[name="csrf_token"]');
        window.htmx.ajax("POST", "/configuration/plex-signin/cancel", {
          target: "#plex-signin",
          swap: "innerHTML",
          values: csrf ? { csrf_token: csrf.value } : {},
        }).catch(function () {});
      }, 3000);
    }, 700);
  }

  document.addEventListener("click", function (e) {
    if (!e.target.closest("[data-plexstart]")) return;
    // No "noopener": it makes window.open return null, losing the handle
    // needed to navigate the window and notice it closing.
    plexWindow = window.open("", "at-plex-signin", "width=620,height=760,menubar=no,toolbar=no,location=no");
  });

  var plexSentTo = "";

  function syncPlexPanel() {
    var panel = document.querySelector(".at-plexsignin");
    if (!panel) return;
    var url = panel.dataset.authurl;
    if (url && plexWindow && !plexWindow.closed) {
      // Once per URL: the panel re-renders on every poll.
      if (url !== plexSentTo) {
        plexWindow.location = url;
        plexSentTo = url;
      }
      watchPlexWindow();
    }
    if (panel.dataset.state !== "waiting") {
      stopPlexWatch();
      plexSentTo = "";
      if (panel.dataset.state === "done" && plexWindow && !plexWindow.closed) plexWindow.close();
    }
  }

  // A test shows its pending state at once; the server only answers when
  // the probe finishes.
  function showTesting(elt) {
    var form = elt.closest("form");
    var sel = elt.getAttribute("hx-target") || (form && form.getAttribute("hx-target"));
    if (!sel) return;
    var box = document.querySelector(sel);
    var tpl = document.getElementById("at-tpl-testing");
    if (!box || !tpl) return;
    var node = tpl.content.firstElementChild.cloneNode(true);
    var target = (form && form.dataset.testtarget) || "";
    if (!target && form) {
      var url = form.querySelector('[name="url"]');
      target = url ? url.value : "";
    }
    if (target) {
      var slot = node.querySelector(".at-testresult-target");
      if (slot) slot.textContent = target;
      else {
        slot = document.createElement("span");
        slot.className = "at-testresult-target";
        slot.textContent = target;
        node.querySelector(".at-testresult-head").appendChild(slot);
      }
    }
    box.replaceChildren(node);
  }

  // A test that never answers must not leave "Testing…" up: htmx swaps
  // nothing in on a transport failure or a non-2xx.
  function testRequestFailed(e, why) {
    var elt = e.detail && e.detail.elt;
    if (elt && elt.matches("form[data-savetests]")) elt = elt.querySelector("[data-testbtn]");
    if (!elt || !elt.matches("[data-testbtn]")) return;
    var sel = elt.getAttribute("hx-target");
    var box = sel && document.querySelector(sel);
    if (!box) return;
    box.innerHTML =
      '<div class="at-testresult" data-state="failed" role="status">' +
      '<div class="at-testresult-head">' +
      '<span class="at-flag at-flag--sm" data-tone="critical">Failed</span>' +
      '<button type="button" class="at-testresult-close" data-testdismiss ' +
      'aria-label="Dismiss test result" title="Dismiss">\u2715</button></div>' +
      '<span class="at-testresult-hint">' + why + "</span></div>";
  }
  document.body.addEventListener("htmx:sendError", function (e) {
    testRequestFailed(e, "Could not reach AutoThrottle to run the test. It may be restarting, so reload the page and try again.");
  });
  document.body.addEventListener("htmx:responseError", function (e) {
    var s = (e.detail && e.detail.xhr && e.detail.xhr.status) || 0;
    testRequestFailed(e, "AutoThrottle answered " + s + " when asked to run the test. Reload the page and try again.");
  });
  document.body.addEventListener("htmx:timeout", function (e) {
    testRequestFailed(e, "The test did not finish in time. Reload the page and try again.");
  });

  document.body.addEventListener("htmx:beforeRequest", function (e) {
    var elt = e.detail.elt;
    if (!elt) return;
    var path = (e.detail.requestConfig && e.detail.requestConfig.path) || "";
    if (elt.closest("[data-testtarget], form") && /\/test$/.test(path)) {
      showTesting(elt);
      return;
    }
    // Saving a downloader tests it too.
    if (elt.matches("form[data-savetests]") && path === elt.getAttribute("hx-post")) {
      document.getElementById("sheet-error").replaceChildren();
      showTesting(elt.querySelector("[data-testbtn]"));
      return;
    }
    // Likewise the update check, which waits on GitHub.
    if (elt.matches("[data-updatebtn]")) {
      var box = document.querySelector("#update-check");
      var tpl = document.getElementById("at-tpl-checking");
      if (box && tpl) box.replaceChildren(tpl.content.firstElementChild.cloneNode(true));
    }
  });

  document.addEventListener("click", function (e) {
    var close = e.target.closest("[data-testdismiss]");
    if (!close) return;
    var box = close.closest(".at-testresult");
    if (box) box.remove();
  });

  document.addEventListener("click", function (e) {
    var tab = e.target.closest("[data-credtab]");
    if (!tab) return;
    var form = tab.closest("form");
    form.querySelectorAll("[data-credtab]").forEach(function (t) {
      t.setAttribute("aria-selected", String(t === tab));
    });
    showPane(form, tab.dataset.credtab);
  });

  document.addEventListener("change", function (e) {
    if (e.target.name === "type") syncCredentialUI(e.target.closest("form"));
  });

  // Re-applied whenever the server replaces part of the page.
  function syncAfterRender() {
    startUptime();
    startPlaybackTick();
    syncTestFields();
    document.querySelectorAll("form").forEach(syncTypeFields);
    gateAllSubmits();
    syncPlexPanel();
    document.querySelectorAll("form").forEach(syncCredentialUI);
  }

  document.body.addEventListener("htmx:afterSwap", syncAfterRender);
  document.body.addEventListener("at:merged", syncAfterRender);
  document.addEventListener("DOMContentLoaded", syncAfterRender);
})();

/* ── Create account ─────────────────────────────────────────────
   Show/Hide stands in for a confirm field. */
(function () {
  document.addEventListener("click", function (e) {
    var btn = e.target.closest("[data-reveal]");
    if (!btn) return;
    var input = btn.parentNode.querySelector("input");
    var show = input.type === "password";
    input.type = show ? "text" : "password";
    btn.textContent = show ? "Hide" : "Show";
    btn.setAttribute("aria-pressed", show ? "true" : "false");
    btn.setAttribute("aria-label", show ? "Hide password" : "Show password");
  });
  function gate(form) {
    var submit = form.querySelector("[data-submit]");
    if (!submit) return;
    submit.disabled = form.getAttribute("data-fill-required").split(",").some(function (name) {
      var el = form.querySelector('[name="' + name + '"]');
      return !el || el.value === "";
    });
  }
  document.addEventListener("input", function (e) {
    var form = e.target.closest && e.target.closest("form[data-fill-required]");
    if (form) gate(form);
  });
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll("form[data-fill-required]").forEach(gate);
  });
})();

// A rate pair with both rates at 0 (unlimited) slows nothing: its warning
// shows while that's so.
document.addEventListener("input", function (e) {
  var pair = e.target.closest && e.target.closest(".at-ratepair");
  var warn = pair && pair.querySelector("[data-ratewarn]");
  if (!warn) return;
  warn.hidden = !Array.prototype.every.call(pair.querySelectorAll("input[type=number]"), function (el) {
    return el.value === "" || Number(el.value) === 0;
  });
});

/* ── Live updates ───────────────────────────────────────────────
   One event stream per visible tab names what changed ("dashboard",
   "logs", "history"); each live block then fetches its own fragment.
   Without the stream, the five-second poll takes over. */
(function () {
  var source = null;
  var up = false;
  var everOpened = false;
  var retry = 0;
  var retryTimer = null;
  // Keyed by id: blocks that swap wholesale come back as new elements.
  var refreshedAt = {};
  // A safety refresh in case a signal was lost.
  var SAFETY = 30000;

  function blocks() { return document.querySelectorAll("[data-live]"); }
  // Shown on <html> for debugging (and the E2E).
  function mark(state) { document.documentElement.setAttribute("data-live-stream", state); }
  function visible() { return document.visibilityState === "visible"; }

  // The filter on each live block's own poll.
  window.atLivePoll = function (el) {
    if (!visible()) return false;
    if (!up) return true;
    return Date.now() - (refreshedAt[el.id] || 0) >= SAFETY;
  };

  function refresh(topics) {
    blocks().forEach(function (el) {
      var mine = el.getAttribute("data-live").split(" ");
      if (!topics || mine.some(function (t) { return topics[t]; })) htmx.trigger(el, "live");
    });
    if ((!topics || topics.history) && window.atRefreshHistory) window.atRefreshHistory();
  }

  // A burst of changes becomes one refresh.
  var pending = {};
  var flushTimer = null;
  function queue(topic) {
    pending[topic] = true;
    if (!flushTimer) flushTimer = setTimeout(function () {
      flushTimer = null;
      var topics = pending;
      pending = {};
      refresh(topics);
    }, 150);
  }

  function open() {
    if (source || retryTimer || !visible() || !blocks().length || !window.EventSource) return;
    source = new EventSource("/events");
    source.onopen = function () {
      up = true;
      mark("open");
      retry = 0;
      // Anything that changed while the stream was down was missed.
      if (everOpened) refresh(null);
      everOpened = true;
    };
    source.onmessage = function (e) { queue(e.data); };
    source.onerror = function () {
      up = false;
      mark("down");
      // The browser retries a dropped stream itself; one it gave up on
      // (sign-in redirect, a proxy refusing it) is retried here, backing off.
      if (source && source.readyState === EventSource.CLOSED) {
        source = null;
        retry = Math.min(retry + 1, 6);
        retryTimer = setTimeout(function () { retryTimer = null; open(); }, 2500 * Math.pow(2, retry - 1));
      }
    };
  }

  function close() {
    if (source) source.close();
    source = null;
    up = false;
    everOpened = false;
    mark("closed");
  }

  function sync() {
    if (visible() && blocks().length) open();
    else close();
  }

  document.addEventListener("visibilitychange", function () {
    var wasOpen = !!source;
    sync();
    // Coming back to the tab: catch up straight away.
    if (visible() && !wasOpen && blocks().length) refresh(null);
  });
  document.body.addEventListener("htmx:afterRequest", function (e) {
    var el = e.detail.elt;
    if (el && el.id && el.hasAttribute && el.hasAttribute("data-live")) refreshedAt[el.id] = Date.now();
  });
  // Boosted navigation swaps the page without reloading the script.
  document.body.addEventListener("htmx:afterSettle", sync);
  document.addEventListener("DOMContentLoaded", function () {
    blocks().forEach(function (el) { refreshedAt[el.id] = Date.now(); });
    sync();
  });
  window.addEventListener("pagehide", close);
})();

/* ── Session timer and Throttle History ─────────────────────────────
   The timer re-reads data-throttled-since every tick, so a refresh can
   move it. The history card holds all 30 days; switching range animates
   the total and the grid's height. */
(function () {
  "use strict";

  var reduceMotion = function () {
    return window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  };
  function pad(n) { return String(n).padStart(2, "0"); }

  setInterval(function () {
    document.querySelectorAll("[data-throttled-since]").forEach(function (el) {
      var since = Date.parse(el.dataset.throttledSince);
      if (isNaN(since)) return;
      var t = Math.max(0, Math.floor((Date.now() - since) / 1000));
      var n = el.querySelectorAll(".at-timer-n");
      if (n.length !== 3) return;
      n[0].textContent = pad(Math.floor(t / 3600));
      n[1].textContent = pad(Math.floor((t % 3600) / 60));
      n[2].textContent = pad(t % 60);
    });
  }, 1000);

  var DURATION = 700;
  var EASE = "cubic-bezier(0.33, 1, 0.68, 1)";
  var animating = false;

  function label(min) { return Math.floor(min / 60) + "hr " + (min % 60) + "m"; }

  // Hours and minutes sit in right-aligned slots sized for the widest
  // value the count passes through, so nothing after them jumps; they ease
  // to it, and once it settles to the final value's natural width.
  function countTotal(el, from, to) {
    if (from === to) return;
    if (reduceMotion()) { el.innerHTML = ""; settle(build(el), to); return; }
    var parts = build(el);
    settle(parts, from);
    void el.offsetWidth; // so the widths ease from there
    parts.h.style.width = String(Math.floor(Math.max(from, to) / 60)).length + "ch";
    parts.m.style.width = "2ch";
    var t0 = performance.now();
    (function frame(now) {
      var p = Math.min(1, (now - t0) / DURATION);
      var v = Math.round(from + (to - from) * (1 - Math.pow(1 - p, 3)));
      parts.h.textContent = Math.floor(v / 60);
      parts.m.textContent = v % 60;
      if (p < 1) { requestAnimationFrame(frame); return; }
      settle(parts, to);
    })(t0);
    el.setAttribute("aria-label", label(to));
  }

  function build(el) {
    el.innerHTML = '<span class="at-hm-slot"></span>hr <span class="at-hm-slot"></span>m';
    return { el: el, h: el.children[0], m: el.children[1] };
  }

  function settle(parts, total) {
    var h = Math.floor(total / 60), m = total % 60;
    parts.h.textContent = h;
    parts.m.textContent = m;
    parts.h.style.width = String(h).length + "ch";
    parts.m.style.width = String(m).length + "ch";
    parts.el.setAttribute("aria-label", label(total));
  }

  function setRange(card, range) {
    var from = card.dataset.range;
    if (from === range || animating) return;
    var days = range === "30d" ? 30 : 7;
    card.querySelectorAll("[data-history-range]").forEach(function (tab) {
      tab.setAttribute("aria-selected", tab.dataset.historyRange === range ? "true" : "false");
    });
    var empty = card.getAttribute("data-empty-" + days) === "true";
    card.querySelector(".at-hm-caption-text").textContent = empty ? "No throttled history" : "throttled in the last " + days + " days";
    card.querySelector(".at-hm").setAttribute("aria-label", "Minutes throttled per hour, last " + days + " days");
    try { history.replaceState(history.state, "", "?range=" + range); } catch (e) {}

    countTotal(card.querySelector(".at-hm-total"),
      Number(card.getAttribute("data-total-" + (from === "30d" ? 30 : 7))),
      Number(card.getAttribute("data-total-" + days)));

    var wrap = card.querySelector(".at-hm-wrap");
    var before = wrap.offsetHeight;
    if (reduceMotion() || !wrap.animate) { card.dataset.range = range; return; }
    // Clipped only while it moves, so tooltips on the top rows are not.
    animating = true;
    wrap.style.overflow = "hidden";
    if (range === "30d") {
      // Expanding: draw the new rows, then reveal them.
      card.dataset.range = range;
      var after = wrap.offsetHeight;
      wrap.animate([{ height: before + "px" }, { height: after + "px" }], { duration: DURATION, easing: EASE })
        .onfinish = function () { wrap.style.overflow = ""; animating = false; };
      return;
    }
    // Collapsing: animate down to the top of the 8th row while the old
    // rows are still drawn, then drop them and release the height in
    // the same frame, so nothing snaps.
    var grid = wrap.firstElementChild;
    var cut = grid.querySelector('[data-row="7"]');
    var gap = parseFloat(getComputedStyle(grid).rowGap) || 0;
    var target = cut ? cut.getBoundingClientRect().top - wrap.getBoundingClientRect().top - gap : before;
    wrap.style.height = target + "px";
    wrap.animate([{ height: before + "px" }, { height: target + "px" }], { duration: DURATION, easing: EASE })
      .onfinish = function () {
        card.dataset.range = range;
        wrap.style.height = "";
        wrap.style.overflow = "";
        animating = false;
      };
  }

  document.addEventListener("click", function (e) {
    var tab = e.target.closest && e.target.closest("[data-history-range]");
    if (!tab) return;
    var card = tab.closest("#throttle-history");
    if (!card) return;
    e.preventDefault();
    setRange(card, tab.dataset.historyRange);
  });

  // The current hour keeps filling, so refresh — but not under a hovering
  // pointer or mid-animation. The live stream refreshes it on changes.
  function refreshHistory() {
    var card = document.getElementById("throttle-history");
    if (!card || animating || document.visibilityState !== "visible" || card.matches(":hover") || !window.htmx) return;
    // htmx rejects with nothing when the request fails (AutoThrottle
    // restarting); the next refresh catches up.
    htmx.ajax("GET", "/dashboard/history?range=" + card.dataset.range, { target: "#throttle-history", swap: "outerHTML" }).catch(function () {});
  }
  window.atRefreshHistory = refreshHistory;
  setInterval(refreshHistory, 60000);

  // Hovering an hour highlights every hour of its stretch, so how long the
  // throttling ran shows in the grid rather than in the tooltip.
  var hovered = null;
  document.addEventListener("mouseover", function (e) {
    var cell = e.target.closest && e.target.closest("#throttle-history [data-stretch]");
    if (cell === hovered) return;
    document.querySelectorAll(".at-hm-linked").forEach(function (el) { el.classList.remove("at-hm-linked"); });
    hovered = cell;
    if (!cell) return;
    cell.getAttribute("data-stretch").split(" ").forEach(function (id) {
      cell.parentNode.querySelectorAll('[data-stretch~="' + id + '"]').forEach(function (el) {
        el.classList.add("at-hm-linked");
      });
    });
  });
})();
