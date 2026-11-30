(function () {
  "use strict";

  const POLL_INTERVAL_MS = 12000;

  function detectTarget() {
    const mapForm = document.getElementById("map-filter-form");
    if (mapForm) return { kind: "map", form: mapForm, baseUrl: "/ui/map" };

    const demoForm = document.getElementById("demo-filter-form");
    if (demoForm) return { kind: "demo", form: demoForm, baseUrl: "/ui/demo" };

    const resForm = document.getElementById("resource-filter-form");
    if (resForm) {
      const url = resForm.getAttribute("hx-get") || "";
      if (url) return { kind: "resources", form: resForm, baseUrl: url };
    }

    return null;
  }

  const target = detectTarget();
  if (!target) {
    return;
  }

  let lastEtag = "";
  let inFlight = false;
  let lastPollAt = Date.now();

  function isUserInteracting() {
    return Boolean(
      window.KubeNotesMap &&
        typeof window.KubeNotesMap.isInteracting === "function" &&
        window.KubeNotesMap.isInteracting()
    );
  }

  function buildPollURL() {
    const params = new URLSearchParams();
    const formData = new FormData(target.form);
    for (const [k, v] of formData.entries()) {
      const s = String(v);
      if (s !== "") {
        params.append(k, s);
      }
    }
    const qs = params.toString();
    return qs ? `${target.baseUrl}?${qs}` : target.baseUrl;
  }

  function patchMapInPlace(html) {
    const curStage = document.getElementById("bubble-stage");
    const curViewport = document.getElementById("map-viewport");
    const curContent = document.getElementById("map-content");
    if (!curStage || !curViewport || !curContent) return;

    const tpl = document.createElement("template");
    tpl.innerHTML = html;

    const newViewport = tpl.content.querySelector("#map-viewport");
    const newContent = tpl.content.querySelector("#map-content");
    if (!newViewport || !newContent) return;

    // Never patch if the user switched scope while the poll request was in flight.
    const curScope = curViewport.getAttribute("data-map-scope") || "";
    const newScope = newViewport.getAttribute("data-map-scope") || "";
    if (curScope !== newScope) return;

    // 1. Update Active Issues triage strip (outside #map-viewport; never affects camera).
    const curStrip = document.getElementById("active-issues-strip");
    const newStrip = tpl.content.querySelector("#active-issues-strip");
    if (curStrip && newStrip) {
      const prevScroller = curStrip.querySelector(".issues-pills-scroll");
      const savedScroll = prevScroller ? prevScroller.scrollLeft : 0;
      const clonedStrip = newStrip.cloneNode(true);
      curStrip.replaceWith(clonedStrip);
      if (savedScroll > 0) {
        const nextScroller = clonedStrip.querySelector(".issues-pills-scroll");
        if (nextScroller) nextScroller.scrollLeft = savedScroll;
      }
      if (window.htmx) window.htmx.process(clonedStrip);
    }

    // 2. Update breadcrumb counts without disturbing action controls.
    const curCrumbs = curStage.querySelector(".stage-breadcrumbs");
    const newCrumbs = tpl.content.querySelector(".stage-breadcrumbs");
    if (curCrumbs && newCrumbs && curCrumbs.innerHTML !== newCrumbs.innerHTML) {
      curCrumbs.innerHTML = newCrumbs.innerHTML;
      if (window.htmx) window.htmx.process(curCrumbs);
    }

    // 3. Update namespace membrane header (status / pod count) if inside a namespace view.
    const curHeader = curContent.querySelector(".ns-membrane-header");
    const newHeader = newContent.querySelector(".ns-membrane-header");
    if (curHeader && newHeader && curHeader.innerHTML !== newHeader.innerHTML) {
      curHeader.innerHTML = newHeader.innerHTML;
    }

    // 4. Compare bubble IDs: if the same bubbles are present, patch them IN PLACE so
    //    camera pan/zoom, bubble offsets, and physics bodies are NEVER touched!
    const existingOrbs = new Map();
    curContent.querySelectorAll("[data-drag-id]").forEach((el) => {
      existingOrbs.set(el.getAttribute("data-drag-id"), el);
    });
    const incomingOrbs = new Map();
    newContent.querySelectorAll("[data-drag-id]").forEach((el) => {
      incomingOrbs.set(el.getAttribute("data-drag-id"), el);
    });

    let sameSet = existingOrbs.size === incomingOrbs.size;
    if (sameSet) {
      for (const id of existingOrbs.keys()) {
        if (!incomingOrbs.has(id)) {
          sameSet = false;
          break;
        }
      }
    }

    if (sameSet && existingOrbs.size > 0) {
      existingOrbs.forEach((curEl, id) => {
        const newEl = incomingOrbs.get(id);
        if (!newEl) return;

        // Preserve dragging class & inline drag offsets while updating alert/status classes.
        const wasDragging = curEl.classList.contains("is-dragging");
        curEl.className = newEl.className;
        if (wasDragging) curEl.classList.add("is-dragging");

        const curOrb = curEl.querySelector(".orb");
        const newOrb = newEl.querySelector(".orb");
        if (curOrb && newOrb) {
          if (curOrb.getAttribute("title") !== newOrb.getAttribute("title")) {
            curOrb.setAttribute("title", newOrb.getAttribute("title") || "");
          }
          if (curOrb.innerHTML !== newOrb.innerHTML) {
            curOrb.innerHTML = newOrb.innerHTML;
          }
        }

        const curNoteBtn = curEl.querySelector(".orb-note-btn");
        const newNoteBtn = newEl.querySelector(".orb-note-btn");
        if (curNoteBtn && newNoteBtn) {
          curNoteBtn.className = newNoteBtn.className;
          curNoteBtn.setAttribute("title", newNoteBtn.getAttribute("title") || "");
          if (curNoteBtn.innerHTML !== newNoteBtn.innerHTML) {
            curNoteBtn.innerHTML = newNoteBtn.innerHTML;
          }
        }

        const curSat = curEl.querySelector(".orb-satellites");
        const newSat = newEl.querySelector(".orb-satellites");
        if (curSat && newSat && curSat.innerHTML !== newSat.innerHTML) {
          curSat.innerHTML = newSat.innerHTML;
        }
      });
      return;
    }

    // Bubbles were added or removed: replace ONLY #map-content (NEVER #map-viewport or #map-world),
    // so camera pan/zoom stays 100% locked at the exact pixel.
    curContent.innerHTML = newContent.innerHTML;
    if (window.htmx) window.htmx.process(curContent);
    if (window.KubeNotesMap && typeof window.KubeNotesMap.syncBodies === "function") {
      window.KubeNotesMap.syncBodies();
    }
  }

  function patchTableInPlace(html) {
    const wrap = document.getElementById("resource-table-wrap");
    if (!wrap) return;

    const tpl = document.createElement("template");
    tpl.innerHTML = html;
    if (!tpl.content.querySelector(".table-card")) return;

    wrap.innerHTML = html;
    if (window.htmx) window.htmx.process(wrap);
  }

  async function pollOnce() {
    if (document.hidden || inFlight || isUserInteracting()) return;
    if (!document.body.contains(target.form)) return;

    inFlight = true;
    lastPollAt = Date.now();
    try {
      const headers = { "X-Poll-Refresh": "1" };
      if (lastEtag) {
        headers["If-None-Match"] = lastEtag;
      }

      const res = await fetch(buildPollURL(), {
        method: "GET",
        headers,
        credentials: "same-origin",
        cache: "no-store",
      });

      if (res.status === 204) {
        return;
      }
      if (!res.ok) {
        return;
      }

      // Skip if redirected to login/setup page.
      if (res.redirected && (res.url.includes("/login") || res.url.includes("/setup"))) {
        return;
      }

      const etag = res.headers.get("ETag");
      if (etag) {
        lastEtag = etag;
      }

      const html = await res.text();
      if (isUserInteracting()) {
        // User started dragging while fetch was in flight — skip this tick cleanly.
        lastEtag = "";
        return;
      }

      if (target.kind === "map" || target.kind === "demo") {
        patchMapInPlace(html);
      } else if (target.kind === "resources") {
        patchTableInPlace(html);
      }
    } catch {
      // Network hiccup — quietly retry on the next 12s tick.
    } finally {
      inFlight = false;
    }
  }

  // Reset cached ETag whenever the user manually navigates, filters, or edits a note.
  document.body.addEventListener("htmx:afterRequest", (e) => {
    if (!e.detail) return;
    const xhr = e.detail.xhr;
    const etag = xhr && xhr.getResponseHeader && xhr.getResponseHeader("ETag");
    if (etag && (e.detail.elt === target.form || (e.detail.target && e.detail.target.id === "bubble-stage"))) {
      lastEtag = etag;
    } else if (e.detail.target && (e.detail.target.id === "bubble-stage" || e.detail.target.id === "resource-table-wrap")) {
      lastEtag = "";
    }
  });

  document.body.addEventListener("notesChanged", () => {
    lastEtag = "";
  });

  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && Date.now() - lastPollAt >= POLL_INTERVAL_MS) {
      pollOnce();
    }
  });

  window.setInterval(pollOnce, POLL_INTERVAL_MS);
})();
