(function () {
  "use strict";

  const MIN_ZOOM = 0.25;
  const MAX_ZOOM = 2.5;
  const DRAG_THRESHOLD_PX = 6;
  const BASE_GRID_PX = 38;
  const STORAGE_PREFIX = "kubenotes_map_pos_v1:";

  const PALETTE_COLORS = {
    "orb-cyan": "#38bdf8",
    "orb-violet": "#a78bfa",
    "orb-emerald": "#34d399",
    "orb-amber": "#fbbf24",
    "orb-rose": "#fb7185",
    "orb-indigo": "#818cf8",
    "orb-teal": "#2dd4bf",
    "orb-magenta": "#e879f9",
  };

  const state = {
    panX: 0,
    panY: 0,
    zoom: 1,
    scope: "",
    positions: {}, // dragId -> { x, y }
    connectorRAF: 0,
  };

  let activeInteraction = null;
  let suppressClickUntil = 0;

  function getEls() {
    return {
      viewport: document.getElementById("map-viewport"),
      world: document.getElementById("map-world"),
      content: document.getElementById("map-content"),
      svg: document.getElementById("map-connectors"),
      readout: document.getElementById("zoom-readout"),
    };
  }

  function clamp(val, min, max) {
    return Math.min(max, Math.max(min, val));
  }

  function storageKey(scope) {
    return STORAGE_PREFIX + (scope || "cluster");
  }

  function loadPositions(scope) {
    try {
      const raw = localStorage.getItem(storageKey(scope));
      if (!raw) return {};
      const parsed = JSON.parse(raw);
      return parsed && typeof parsed === "object" ? parsed : {};
    } catch {
      return {};
    }
  }

  function savePositions() {
    try {
      localStorage.setItem(storageKey(state.scope), JSON.stringify(state.positions));
    } catch {
      // Ignore storage quota / private mode errors.
    }
  }

  function applyWorldTransform(animate) {
    const { viewport, world, readout } = getEls();
    if (!viewport || !world) return;

    if (animate) {
      world.classList.add("is-animating");
      window.setTimeout(() => world.classList.remove("is-animating"), 240);
    } else {
      world.classList.remove("is-animating");
    }

    world.style.transform = `translate3d(${state.panX}px, ${state.panY}px, 0) scale(${state.zoom})`;

    // Move & scale the Agar.io graph-paper background in lockstep with pan & zoom!
    const gridPx = Math.max(10, BASE_GRID_PX * state.zoom);
    viewport.style.backgroundSize = `${gridPx}px ${gridPx}px, ${gridPx}px ${gridPx}px, 100% 100%, 100% 100%`;
    viewport.style.backgroundPosition = `${state.panX}px ${state.panY}px, ${state.panX}px ${state.panY}px, 0 0, 0 0`;

    if (readout) {
      readout.textContent = `${Math.round(state.zoom * 100)}%`;
    }
  }

  function applyNodePosition(el, x, y) {
    el.style.setProperty("--drag-x", `${x}px`);
    el.style.setProperty("--drag-y", `${y}px`);
  }

  function restoreNodePositions() {
    const { world } = getEls();
    if (!world) return;
    world.querySelectorAll("[data-drag-id]").forEach((el) => {
      const id = el.getAttribute("data-drag-id");
      const pos = state.positions[id];
      if (pos && typeof pos.x === "number" && typeof pos.y === "number") {
        applyNodePosition(el, pos.x, pos.y);
        el.classList.add("is-rearranged");
      } else {
        applyNodePosition(el, 0, 0);
        el.classList.remove("is-rearranged");
      }
    });
  }

  function scheduleConnectors() {
    if (state.connectorRAF) return;
    state.connectorRAF = window.requestAnimationFrame(() => {
      state.connectorRAF = 0;
      drawConnectors();
    });
  }

  function drawConnectors() {
    const { world, svg } = getEls();
    if (!world || !svg) return;

    const children = world.querySelectorAll("[data-parent-id]");
    if (children.length === 0) {
      svg.innerHTML = "";
      return;
    }

    const worldRect = world.getBoundingClientRect();
    const invZoom = 1 / (state.zoom || 1);

    const byId = new Map();
    world.querySelectorAll("[data-drag-id]").forEach((el) => {
      byId.set(el.getAttribute("data-drag-id"), el);
    });

    const frag = document.createDocumentFragment();
    children.forEach((childEl) => {
      const parentId = childEl.getAttribute("data-parent-id");
      if (!parentId) return;
      const parentEl = byId.get(parentId);
      if (!parentEl) return;

      const pRect = parentEl.getBoundingClientRect();
      const cRect = childEl.getBoundingClientRect();

      const x1 = (pRect.left + pRect.width / 2 - worldRect.left) * invZoom;
      const y1 = (pRect.top + pRect.height / 2 - worldRect.top) * invZoom;
      const x2 = (cRect.left + cRect.width / 2 - worldRect.left) * invZoom;
      const y2 = (cRect.top + cRect.height / 2 - worldRect.top) * invZoom;

      const dy = (y2 - y1) * 0.55;
      const d = `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${x1.toFixed(1)} ${(y1 + dy).toFixed(1)}, ${x2.toFixed(1)} ${(y2 - dy).toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`;

      const palette = parentEl.getAttribute("data-palette") || childEl.getAttribute("data-palette") || "orb-cyan";
      const stroke = PALETTE_COLORS[palette] || "#38bdf8";

      const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
      path.setAttribute("d", d);
      path.setAttribute("class", "connector-path");
      path.setAttribute("stroke", stroke);
      frag.appendChild(path);
    });

    svg.innerHTML = "";
    svg.appendChild(frag);
  }

  function fitToView(animate) {
    const { viewport, world, content } = getEls();
    if (!viewport || !world || !content) return;

    const vpW = viewport.clientWidth;
    const vpH = viewport.clientHeight;
    if (vpW === 0 || vpH === 0) return;

    // Measure actual bounding box of all orbs (or content fallback) in world coordinates.
    const nodes = world.querySelectorAll("[data-drag-id]");
    const worldRect = world.getBoundingClientRect();
    const invZoom = 1 / (state.zoom || 1);

    let minX = Infinity;
    let minY = Infinity;
    let maxX = -Infinity;
    let maxY = -Infinity;

    if (nodes.length > 0) {
      nodes.forEach((el) => {
        const r = el.getBoundingClientRect();
        const x1 = (r.left - worldRect.left) * invZoom;
        const y1 = (r.top - worldRect.top) * invZoom;
        const x2 = x1 + r.width * invZoom;
        const y2 = y1 + r.height * invZoom;
        if (x1 < minX) minX = x1;
        if (y1 < minY) minY = y1;
        if (x2 > maxX) maxX = x2;
        if (y2 > maxY) maxY = y2;
      });
    } else {
      minX = 0;
      minY = 0;
      maxX = content.offsetWidth || 600;
      maxY = content.offsetHeight || 400;
    }

    const boxW = Math.max(120, maxX - minX);
    const boxH = Math.max(120, maxY - minY);
    const pad = 76;

    const targetZoom = clamp(
      Math.min((vpW - pad * 2) / boxW, (vpH - pad * 2) / boxH, 1.05),
      MIN_ZOOM,
      1.15
    );

    const centerX = (minX + maxX) / 2;
    const centerY = (minY + maxY) / 2;

    state.zoom = targetZoom;
    state.panX = vpW / 2 - centerX * targetZoom;
    state.panY = vpH / 2 - centerY * targetZoom;

    applyWorldTransform(animate);
    scheduleConnectors();
  }

  function zoomAroundPoint(nextZoom, clientX, clientY, animate) {
    const { viewport } = getEls();
    if (!viewport) return;

    const clamped = clamp(nextZoom, MIN_ZOOM, MAX_ZOOM);
    if (Math.abs(clamped - state.zoom) < 0.0001) return;

    const rect = viewport.getBoundingClientRect();
    const cx = clientX - rect.left;
    const cy = clientY - rect.top;

    // World point currently under cursor stays pinned under cursor (Google Earth zoom!).
    const worldX = (cx - state.panX) / state.zoom;
    const worldY = (cy - state.panY) / state.zoom;

    state.zoom = clamped;
    state.panX = cx - worldX * clamped;
    state.panY = cy - worldY * clamped;

    applyWorldTransform(animate);
  }

  function zoomCenter(factor) {
    const { viewport } = getEls();
    if (!viewport) return;
    const rect = viewport.getBoundingClientRect();
    zoomAroundPoint(state.zoom * factor, rect.left + rect.width / 2, rect.top + rect.height / 2, true);
  }

  function resetLayout() {
    state.positions = {};
    try {
      localStorage.removeItem(storageKey(state.scope));
    } catch {
      // Ignore storage errors.
    }
    restoreNodePositions();
    fitToView(true);
  }

  function handlePointerDown(e) {
    const { viewport } = getEls();
    if (!viewport || !viewport.contains(e.target)) return;
    if (e.button !== 0) return;

    // Never hijack clicks on floating note buttons or form controls.
    if (e.target.closest("button, a, input, select, textarea")) return;

    const orbWrap = e.target.closest("[data-drag-id]");
    if (orbWrap) {
      const id = orbWrap.getAttribute("data-drag-id");
      const cur = state.positions[id] || { x: 0, y: 0 };
      activeInteraction = {
        type: "orb",
        pointerId: e.pointerId,
        el: orbWrap,
        id,
        startX: e.clientX,
        startY: e.clientY,
        origX: cur.x,
        origY: cur.y,
        moved: false,
      };
    } else {
      activeInteraction = {
        type: "pan",
        pointerId: e.pointerId,
        startX: e.clientX,
        startY: e.clientY,
        origPanX: state.panX,
        origPanY: state.panY,
        moved: false,
      };
      viewport.classList.add("is-panning");
    }
  }

  function handlePointerMove(e) {
    if (!activeInteraction || e.pointerId !== activeInteraction.pointerId) return;

    const dx = e.clientX - activeInteraction.startX;
    const dy = e.clientY - activeInteraction.startY;

    if (!activeInteraction.moved && Math.hypot(dx, dy) >= DRAG_THRESHOLD_PX) {
      activeInteraction.moved = true;
      const { viewport } = getEls();
      if (viewport) {
        try {
          viewport.setPointerCapture(e.pointerId);
        } catch {
          // Ignore if pointer capture isn't supported.
        }
      }
      if (activeInteraction.type === "orb") {
        activeInteraction.el.classList.add("is-dragging");
      }
    }

    if (!activeInteraction.moved) return;

    if (activeInteraction.type === "pan") {
      state.panX = activeInteraction.origPanX + dx;
      state.panY = activeInteraction.origPanY + dy;
      applyWorldTransform(false);
    } else if (activeInteraction.type === "orb") {
      const worldDx = dx / state.zoom;
      const worldDy = dy / state.zoom;
      const nx = Math.round(activeInteraction.origX + worldDx);
      const ny = Math.round(activeInteraction.origY + worldDy);
      state.positions[activeInteraction.id] = { x: nx, y: ny };
      applyNodePosition(activeInteraction.el, nx, ny);
      activeInteraction.el.classList.add("is-rearranged");
      scheduleConnectors();
    }
  }

  function handlePointerUp(e) {
    if (!activeInteraction || e.pointerId !== activeInteraction.pointerId) return;

    const { viewport } = getEls();
    if (viewport) {
      viewport.classList.remove("is-panning");
      try {
        viewport.releasePointerCapture(e.pointerId);
      } catch {
        // Ignore.
      }
    }

    if (activeInteraction.type === "orb") {
      activeInteraction.el.classList.remove("is-dragging");
      if (activeInteraction.moved) {
        savePositions();
        scheduleConnectors();
        // Prevent the mouseup from also firing an HTMX click on the circle we just dragged!
        suppressClickUntil = Date.now() + 260;
      }
    }

    activeInteraction = null;
  }

  function handleWheel(e) {
    const { viewport } = getEls();
    if (!viewport || !viewport.contains(e.target)) return;
    e.preventDefault();

    // Smooth exponential zoom scaling for both mouse wheel and trackpad pinch.
    const intensity = e.ctrlKey ? 0.01 : 0.0018;
    const factor = Math.exp(-e.deltaY * intensity);
    zoomAroundPoint(state.zoom * factor, e.clientX, e.clientY, false);
  }

  function handleClickCapture(e) {
    if (Date.now() < suppressClickUntil) {
      e.stopPropagation();
      e.preventDefault();
    }
  }

  function handleKeyDown(e) {
    // Do not intercept shortcuts when typing in an input, textarea, or when drawer is open.
    if (e.target && /^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName)) return;
    const drawer = document.getElementById("inspector-drawer");
    if (drawer && drawer.children.length > 0) return;

    if (e.key === "+" || e.key === "=") {
      e.preventDefault();
      zoomCenter(1.22);
    } else if (e.key === "-" || e.key === "_") {
      e.preventDefault();
      zoomCenter(1 / 1.22);
    } else if (e.key === "0") {
      e.preventDefault();
      fitToView(true);
    }
  }

  function initStage(isSwap) {
    const { viewport } = getEls();
    if (!viewport) return;

    const nextScope = viewport.getAttribute("data-map-scope") || "cluster";
    const scopeChanged = nextScope !== state.scope;
    state.scope = nextScope;
    state.positions = loadPositions(nextScope);

    restoreNodePositions();

    if (!isSwap || scopeChanged) {
      // Reset to identity briefly before measuring & fitting cleanly to viewport.
      state.zoom = 1;
      state.panX = 0;
      state.panY = 0;
      applyWorldTransform(false);
      window.requestAnimationFrame(() => {
        fitToView(false);
      });
    } else {
      // Preserve current pan & zoom when expanding subtrees or refreshing notes in the same view!
      applyWorldTransform(false);
      window.requestAnimationFrame(() => {
        drawConnectors();
      });
    }
  }

  function bindGlobalListeners() {
    document.addEventListener("pointerdown", handlePointerDown);
    document.addEventListener("pointermove", handlePointerMove);
    document.addEventListener("pointerup", handlePointerUp);
    document.addEventListener("pointercancel", handlePointerUp);
    document.addEventListener("wheel", handleWheel, { passive: false });
    document.addEventListener("click", handleClickCapture, true);
    document.addEventListener("keydown", handleKeyDown);

    window.addEventListener("resize", scheduleConnectors);

    const btnIn = document.getElementById("btn-zoom-in");
    const btnOut = document.getElementById("btn-zoom-out");
    const btnFit = document.getElementById("btn-zoom-fit");
    const btnReset = document.getElementById("btn-layout-reset");

    if (btnIn) btnIn.addEventListener("click", () => zoomCenter(1.25));
    if (btnOut) btnOut.addEventListener("click", () => zoomCenter(1 / 1.25));
    if (btnFit) btnFit.addEventListener("click", () => fitToView(true));
    if (btnReset) btnReset.addEventListener("click", () => resetLayout());

    // Re-attach map transforms & connectors whenever HTMX swaps #bubble-stage.
    document.body.addEventListener("htmx:afterSwap", (e) => {
      if (e.detail && e.detail.target && e.detail.target.id === "bubble-stage") {
        initStage(true);
      }
    });
  }

  window.KubeNotesMap = {
    zoomIn: () => zoomCenter(1.25),
    zoomOut: () => zoomCenter(1 / 1.25),
    fit: () => fitToView(true),
    resetLayout,
    reinit: () => initStage(true),
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", () => {
      bindGlobalListeners();
      initStage(false);
    });
  } else {
    bindGlobalListeners();
    initStage(false);
  }
})();
