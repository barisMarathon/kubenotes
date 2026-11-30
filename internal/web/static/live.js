(function () {
  "use strict";

  if (typeof window.EventSource !== "function") {
    return;
  }

  function detectTarget() {
    const mapForm = document.getElementById("map-filter-form");
    if (mapForm) return { kind: "map", form: mapForm, url: "/ui/events" };

    const resForm = document.getElementById("resource-filter-form");
    if (resForm) return { kind: "resources", form: resForm, url: "/ui/events" };

    const notesForm = document.getElementById("notes-feed-filter");
    if (notesForm) return { kind: "notes", form: notesForm, url: "/ui/events" };

    const demoForm = document.getElementById("demo-filter-form");
    if (demoForm) return { kind: "demo", form: demoForm, url: "/ui/demo/events" };

    return null;
  }

  const target = detectTarget();
  if (!target) {
    return;
  }

  let es = null;
  let connectedOnce = false;
  let pendingRefresh = false;
  let inFlight = false;

  function isUserInteracting() {
    return Boolean(
      window.KubeNotesMap &&
        typeof window.KubeNotesMap.isInteracting === "function" &&
        window.KubeNotesMap.isInteracting()
    );
  }

  function flushRefresh() {
    if (!pendingRefresh) return;
    if (document.hidden || isUserInteracting() || inFlight) return;
    if (!window.htmx || !document.body.contains(target.form)) return;

    pendingRefresh = false;
    inFlight = true;
    window.htmx.trigger(target.form, "liveRefresh");
  }

  function scheduleRefresh() {
    pendingRefresh = true;
    flushRefresh();
  }

  function parsePayload(raw) {
    if (!raw) return {};
    try {
      return JSON.parse(raw) || {};
    } catch {
      return {};
    }
  }

  function shouldRefreshForClusterEvent(payload) {
    if (target.kind === "notes") {
      return false;
    }
    if (target.kind === "map" && payload.systemOnly) {
      const sysInput = document.getElementById("map-state-sys");
      if (!sysInput || sysInput.value !== "1") {
        return false;
      }
    }
    return true;
  }

  function setStatus(state) {
    document.querySelectorAll("[data-live-indicator]").forEach((el) => {
      el.setAttribute("data-live-state", state);
      if (state === "live") {
        el.title = "Live updates connected — cluster changes appear automatically";
      } else {
        el.title = "Reconnecting live cluster updates…";
      }
    });
  }

  function connect() {
    if (es) {
      es.close();
      es = null;
    }

    es = new EventSource(target.url);

    es.addEventListener("connected", () => {
      setStatus("live");
      if (connectedOnce) {
        // Catch up on any cluster changes missed while disconnected.
        scheduleRefresh();
      }
      connectedOnce = true;
    });

    es.addEventListener("clusterChanged", (e) => {
      const payload = parsePayload(e.data);
      if (shouldRefreshForClusterEvent(payload)) {
        scheduleRefresh();
      }
    });

    es.addEventListener("notesChanged", () => {
      if (target.kind !== "demo") {
        scheduleRefresh();
      }
    });

    es.onerror = () => {
      setStatus("reconnecting");
    };
  }

  document.body.addEventListener("htmx:afterRequest", (e) => {
    if (e.detail && e.detail.elt === target.form) {
      inFlight = false;
      if (pendingRefresh) {
        window.setTimeout(flushRefresh, 120);
      }
    }
  });

  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && pendingRefresh) {
      flushRefresh();
    }
  });

  window.addEventListener("kubenotes:interactionEnd", () => {
    if (pendingRefresh) {
      flushRefresh();
    }
  });

  window.addEventListener("pagehide", () => {
    if (es) {
      es.close();
      es = null;
    }
  });

  connect();
})();
