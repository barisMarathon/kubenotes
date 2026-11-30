(function () {
  "use strict";

  const MIN_ZOOM = 0.25;
  const MAX_ZOOM = 2.5;
  const DRAG_THRESHOLD_PX = 6;
  const BASE_GRID_PX = 38;
  const STORAGE_PREFIX = "kubenotes_map_pos_v1:";

  // Carefully tuned physics constants: tactile, weighty, and calm (never jittery or runaway).
  const ORB_FRICTION = 0.87;         // Viscous damping per 60fps frame
  const PAN_FRICTION = 0.88;         // Google-Earth-style background glide damping
  const MAX_ORB_SPEED = 780;         // World px/sec cap on flick release
  const MAX_PAN_SPEED = 1400;        // Screen px/sec cap on map pan flick
  const COLLISION_GAP = 14;          // Breathing room between bubbles (world px)
  const COLLISION_STIFFNESS = 135;   // Soft spring separation acceleration (1/s^2)
  const COLLISION_BOUNCE = 0.35;     // Gentle elastic restitution on bump
  const WALL_BOUNCE = 0.42;          // Soft ricochet off parent rectangle walls
  const WALL_PAD = 18;               // Inner padding from rectangle border (world px)
  const JELLY_STIFFNESS = 190;       // Soft-body squish spring frequency
  const JELLY_DAMPING = 14;          // Smooth settle with ~1.5 subtle oscillations
  const ZOOM_EASE = 14;              // Smooth wheel zoom interpolation speed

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
    targetPanX: 0,
    targetPanY: 0,
    targetZoom: 1,
    zoomAnimating: false,
    panVx: 0,
    panVy: 0,
    scope: "",
    positions: {}, // dragId -> { x, y }
    bodies: [],    // physics bodies for all visible [data-drag-id] circles
    bodyMap: new Map(),
    rafId: 0,
    lastFrameMs: 0,
    dirtySave: false,
  };

  let activeInteraction = null;
  let suppressClickUntil = 0;
  const activePointers = new Map(); // pointerId -> { x, y } for 2-finger mobile pinch-to-zoom
  let pinchState = null;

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

  function clampVec(vx, vy, maxSpeed) {
    const mag = Math.hypot(vx, vy);
    if (mag > maxSpeed && mag > 0) {
      const s = maxSpeed / mag;
      return [vx * s, vy * s];
    }
    return [vx, vy];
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
    const out = {};
    state.bodies.forEach((b) => {
      if (Math.abs(b.x) > 0.5 || Math.abs(b.y) > 0.5) {
        out[b.id] = { x: Math.round(b.x), y: Math.round(b.y) };
      }
    });
    state.positions = out;
    try {
      localStorage.setItem(storageKey(state.scope), JSON.stringify(out));
    } catch {
      // Ignore storage quota / private mode errors.
    }
  }

  function applyWorldTransform() {
    const { viewport, world, readout } = getEls();
    if (!viewport || !world) return;

    const px = Math.round(state.panX);
    const py = Math.round(state.panY);
    world.style.transform = `translate3d(${px}px, ${py}px, 0) scale(${state.zoom.toFixed(4)})`;

    // Move & scale the Agar.io graph-paper background in lockstep with pan & zoom.
    const gridPx = Math.max(10, Math.round(BASE_GRID_PX * state.zoom));
    viewport.style.backgroundSize = `${gridPx}px ${gridPx}px, ${gridPx}px ${gridPx}px, 100% 100%, 100% 100%`;
    viewport.style.backgroundPosition = `${px}px ${py}px, ${px}px ${py}px, 0 0, 0 0`;

    if (readout) {
      readout.textContent = `${Math.round(state.zoom * 100)}%`;
    }
  }

  function applyBodyVisual(b) {
    // Integer pixel offsets avoid subpixel GPU raster tile seams ("strips") while dragging!
    b.el.style.setProperty("--drag-x", `${Math.round(b.x)}px`);
    b.el.style.setProperty("--drag-y", `${Math.round(b.y)}px`);

    if (b.orbEl) {
      // Subtle soft-body jelly squash/stretch around 1.0 (clamped to +/- 6% so text stays crisp).
      const jx = clamp(1 + b.jelly, 0.94, 1.06);
      const jy = clamp(1 - b.jelly * 0.85, 0.94, 1.06);
      b.orbEl.style.setProperty("--jelly-x", jx.toFixed(4));
      b.orbEl.style.setProperty("--jelly-y", jy.toFixed(4));
    }
  }

  function pulseJelly(body, impulse) {
    if (!body) return;
    body.jellyV = clamp(body.jellyV + impulse, -1.6, 1.6);
  }

  function measureBoundsBox(el, worldRect, invZoom) {
    const box = el.closest("[data-bounds-box]");
    if (!box) return null;

    const br = box.getBoundingClientRect();
    let topPx = br.top;
    const header = box.querySelector("[data-bounds-header]");
    if (header) {
      topPx = Math.max(topPx, header.getBoundingClientRect().bottom);
    }

    return {
      left: (br.left - worldRect.left) * invZoom + WALL_PAD,
      right: (br.right - worldRect.left) * invZoom - WALL_PAD,
      top: (topPx - worldRect.top) * invZoom + WALL_PAD,
      bottom: (br.bottom - worldRect.top) * invZoom - WALL_PAD,
    };
  }

  function constrainToBounds(b, bounce) {
    if (!b.bounds) return false;
    let minCx = b.bounds.left + b.radius;
    let maxCx = b.bounds.right - b.radius;
    let minCy = b.bounds.top + b.radius;
    let maxCy = b.bounds.bottom - b.radius;

    if (minCx > maxCx) {
      const mid = (b.bounds.left + b.bounds.right) / 2;
      minCx = mid;
      maxCx = mid;
    }
    if (minCy > maxCy) {
      const mid = (b.bounds.top + b.bounds.bottom) / 2;
      minCy = mid;
      maxCy = mid;
    }

    let hit = false;
    const cx = b.baseX + b.x;
    const cy = b.baseY + b.y;

    if (cx < minCx) {
      b.x = minCx - b.baseX;
      if (bounce && b.vx < 0) {
        b.vx = -b.vx * WALL_BOUNCE;
        if (Math.abs(b.vx) > 30) pulseJelly(b, 0.2);
      }
      hit = true;
    } else if (cx > maxCx) {
      b.x = maxCx - b.baseX;
      if (bounce && b.vx > 0) {
        b.vx = -b.vx * WALL_BOUNCE;
        if (Math.abs(b.vx) > 30) pulseJelly(b, 0.2);
      }
      hit = true;
    }

    if (cy < minCy) {
      b.y = minCy - b.baseY;
      if (bounce && b.vy < 0) {
        b.vy = -b.vy * WALL_BOUNCE;
        if (Math.abs(b.vy) > 30) pulseJelly(b, -0.2);
      }
      hit = true;
    } else if (cy > maxCy) {
      b.y = maxCy - b.baseY;
      if (bounce && b.vy > 0) {
        b.vy = -b.vy * WALL_BOUNCE;
        if (Math.abs(b.vy) > 30) pulseJelly(b, -0.2);
      }
      hit = true;
    }

    return hit;
  }

  function rebuildBodies() {
    const { world } = getEls();
    state.bodies = [];
    state.bodyMap.clear();
    if (!world) return;

    const worldRect = world.getBoundingClientRect();
    const invZoom = 1 / (state.zoom || 1);

    world.querySelectorAll("[data-drag-id]").forEach((el) => {
      const id = el.getAttribute("data-drag-id");
      const saved = state.positions[id];
      const ox = saved && typeof saved.x === "number" ? saved.x : 0;
      const oy = saved && typeof saved.y === "number" ? saved.y : 0;

      // Apply saved offset before measuring so we can cleanly derive the base layout center.
      el.style.setProperty("--drag-x", `${ox}px`);
      el.style.setProperty("--drag-y", `${oy}px`);

      const r = el.getBoundingClientRect();
      const curCenterX = (r.left + r.width / 2 - worldRect.left) * invZoom;
      const curCenterY = (r.top + r.height / 2 - worldRect.top) * invZoom;
      const radius = Math.max(40, (r.width * invZoom) / 2);

      const body = {
        id,
        el,
        orbEl: el.querySelector(".orb"),
        radius,
        bounds: measureBoundsBox(el, worldRect, invZoom),
        baseX: curCenterX - ox,
        baseY: curCenterY - oy,
        x: ox,
        y: oy,
        vx: 0,
        vy: 0,
        jelly: 0,
        jellyV: 0,
      };
      // Ensure restored positions always stay neatly inside their parent rectangle.
      constrainToBounds(body, false);
      state.bodies.push(body);
      state.bodyMap.set(id, body);
      applyBodyVisual(body);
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

    const frag = document.createDocumentFragment();
    children.forEach((childEl) => {
      const parentId = childEl.getAttribute("data-parent-id");
      const childId = childEl.getAttribute("data-drag-id");
      if (!parentId || !childId) return;

      const parentBody = state.bodyMap.get(parentId);
      const childBody = state.bodyMap.get(childId);
      if (!parentBody || !childBody) return;

      const x1 = parentBody.baseX + parentBody.x;
      const y1 = parentBody.baseY + parentBody.y;
      const x2 = childBody.baseX + childBody.x;
      const y2 = childBody.baseY + childBody.y;

      const dy = (y2 - y1) * 0.55;
      const d = `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${x1.toFixed(1)} ${(y1 + dy).toFixed(1)}, ${x2.toFixed(1)} ${(y2 - dy).toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`;

      const palette = parentBody.el.getAttribute("data-palette") || childEl.getAttribute("data-palette") || "orb-cyan";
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

  function ensureSimLoop() {
    if (state.rafId) return;
    state.lastFrameMs = performance.now();
    state.rafId = window.requestAnimationFrame(stepPhysics);
  }

  function stepPhysics(now) {
    state.rafId = 0;
    const rawDt = (now - state.lastFrameMs) / 1000;
    state.lastFrameMs = now;
    // Clamp dt so tab switches never cause physics explosions.
    const dt = clamp(rawDt, 0.001, 0.033);
    const frameScale = dt * 60;

    let anyActive = false;
    let worldMoved = false;
    let bodiesMoved = false;

    // 1. Smooth Google-Earth zoom / fit easing.
    if (state.zoomAnimating) {
      const alpha = 1 - Math.exp(-ZOOM_EASE * dt);
      state.zoom += (state.targetZoom - state.zoom) * alpha;
      state.panX += (state.targetPanX - state.panX) * alpha;
      state.panY += (state.targetPanY - state.panY) * alpha;
      worldMoved = true;

      if (
        Math.abs(state.targetZoom - state.zoom) < 0.0008 &&
        Math.abs(state.targetPanX - state.panX) < 0.3 &&
        Math.abs(state.targetPanY - state.panY) < 0.3
      ) {
        state.zoom = state.targetZoom;
        state.panX = state.targetPanX;
        state.panY = state.targetPanY;
        state.zoomAnimating = false;
      } else {
        anyActive = true;
      }
    }

    // 2. Smooth background pan inertia when user flicks the map.
    const isPanningNow = activeInteraction && activeInteraction.type === "pan" && activeInteraction.moved;
    if (!isPanningNow && (Math.abs(state.panVx) > 2 || Math.abs(state.panVy) > 2)) {
      state.panX += state.panVx * dt;
      state.panY += state.panVy * dt;
      state.targetPanX = state.panX;
      state.targetPanY = state.panY;

      const damp = Math.pow(PAN_FRICTION, frameScale);
      state.panVx *= damp;
      state.panVy *= damp;
      worldMoved = true;

      if (Math.hypot(state.panVx, state.panVy) < 4) {
        state.panVx = 0;
        state.panVy = 0;
      } else {
        anyActive = true;
      }
    }

    const draggedId =
      activeInteraction && activeInteraction.type === "orb" && activeInteraction.moved
        ? activeInteraction.id
        : null;

    // 3. Soft-body circle-to-circle collisions (gentle elastic push-apart, zero jitter).
    const bodies = state.bodies;
    for (let i = 0; i < bodies.length; i++) {
      const a = bodies[i];
      const ax = a.baseX + a.x;
      const ay = a.baseY + a.y;

      for (let j = i + 1; j < bodies.length; j++) {
        const b = bodies[j];
        const bx = b.baseX + b.x;
        const by = b.baseY + b.y;

        let dx = bx - ax;
        let dy = by - ay;
        let dist = Math.hypot(dx, dy);
        const minDist = a.radius + b.radius + COLLISION_GAP;

        if (dist < minDist) {
          if (dist < 0.001) {
            dx = 1;
            dy = 0;
            dist = 1;
          }
          const nx = dx / dist;
          const ny = dy / dist;
          const overlap = minDist - dist;

          const aHeld = a.id === draggedId;
          const bHeld = b.id === draggedId;

          // Smooth spring separation (true dt-integrated acceleration) + gentle elastic bump.
          const sepImpulse = Math.min(overlap * COLLISION_STIFFNESS * dt, 85);
          const relVn = (b.vx - a.vx) * nx + (b.vy - a.vy) * ny;
          const bounceImpulse = relVn < -18 ? -(1 + COLLISION_BOUNCE) * relVn * 0.5 : 0;

          if (aHeld && !bHeld) {
            const push = sepImpulse * 1.15 + bounceImpulse;
            b.vx += nx * push;
            b.vy += ny * push;
            if (overlap > 3) {
              pulseJelly(b, 0.24);
              pulseJelly(a, -0.14);
            }
          } else if (bHeld && !aHeld) {
            const push = sepImpulse * 1.15 + bounceImpulse;
            a.vx -= nx * push;
            a.vy -= ny * push;
            if (overlap > 3) {
              pulseJelly(a, 0.24);
              pulseJelly(b, -0.14);
            }
          } else if (!aHeld && !bHeld) {
            const halfPush = sepImpulse * 0.65 + bounceImpulse * 0.7;
            a.vx -= nx * halfPush;
            a.vy -= ny * halfPush;
            b.vx += nx * halfPush;
            b.vy += ny * halfPush;
            if (Math.abs(relVn) > 55) {
              pulseJelly(a, 0.22);
              pulseJelly(b, 0.22);
            }
          }

          state.dirtySave = true;
          anyActive = true;
        }
      }
    }

    // 4. Integrate orb velocities + viscous damping + jelly spring.
    const orbDamp = Math.pow(ORB_FRICTION, frameScale);
    for (let i = 0; i < bodies.length; i++) {
      const b = bodies[i];
      const isHeld = b.id === draggedId;

      if (!isHeld) {
        [b.vx, b.vy] = clampVec(b.vx, b.vy, MAX_ORB_SPEED);
        if (Math.hypot(b.vx, b.vy) > 3) {
          b.x += b.vx * dt;
          b.y += b.vy * dt;
          constrainToBounds(b, true);
          b.vx *= orbDamp;
          b.vy *= orbDamp;
          bodiesMoved = true;
          state.dirtySave = true;
          anyActive = true;
        } else if (b.vx !== 0 || b.vy !== 0) {
          b.vx = 0;
          b.vy = 0;
          constrainToBounds(b, false);
        }
      } else {
        constrainToBounds(b, false);
      }

      // Soft-body jelly spring integration.
      if (Math.abs(b.jelly) > 0.0005 || Math.abs(b.jellyV) > 0.002) {
        const springF = -JELLY_STIFFNESS * b.jelly - JELLY_DAMPING * b.jellyV;
        b.jellyV += springF * dt;
        b.jelly += b.jellyV * dt;
        bodiesMoved = true;
        anyActive = true;
      } else if (b.jelly !== 0 || b.jellyV !== 0) {
        b.jelly = 0;
        b.jellyV = 0;
        bodiesMoved = true;
      }

      applyBodyVisual(b);
    }

    if (worldMoved) {
      applyWorldTransform();
    }
    if (bodiesMoved || draggedId) {
      drawConnectors();
    }

    if (anyActive || draggedId) {
      state.rafId = window.requestAnimationFrame(stepPhysics);
    } else if (state.dirtySave) {
      state.dirtySave = false;
      savePositions();
    }
  }

  function fitToView(animate) {
    const { viewport, content } = getEls();
    if (!viewport || !content) return;

    const vpW = viewport.clientWidth;
    const vpH = viewport.clientHeight;
    if (vpW === 0 || vpH === 0) return;

    let minX = Infinity;
    let minY = Infinity;
    let maxX = -Infinity;
    let maxY = -Infinity;

    if (state.bodies.length > 0) {
      state.bodies.forEach((b) => {
        if (b.bounds) {
          if (b.bounds.left - WALL_PAD < minX) minX = b.bounds.left - WALL_PAD;
          if (b.bounds.top - 72 < minY) minY = b.bounds.top - 72;
          if (b.bounds.right + WALL_PAD > maxX) maxX = b.bounds.right + WALL_PAD;
          if (b.bounds.bottom + WALL_PAD > maxY) maxY = b.bounds.bottom + WALL_PAD;
        }
        const cx = b.baseX + b.x;
        const cy = b.baseY + b.y;
        if (cx - b.radius < minX) minX = cx - b.radius;
        if (cy - b.radius < minY) minY = cy - b.radius;
        if (cx + b.radius > maxX) maxX = cx + b.radius;
        if (cy + b.radius > maxY) maxY = cy + b.radius;
      });
    } else {
      minX = 0;
      minY = 0;
      maxX = content.offsetWidth || 600;
      maxY = content.offsetHeight || 400;
    }

    const boxW = Math.max(120, maxX - minX);
    const boxH = Math.max(120, maxY - minY);
    const pad = vpW < 640 ? 22 : 76;

    const targetZoom = clamp(
      Math.min((vpW - pad * 2) / boxW, (vpH - pad * 2) / boxH, 1.05),
      MIN_ZOOM,
      1.15
    );

    const centerX = (minX + maxX) / 2;
    const centerY = (minY + maxY) / 2;
    const nextPanX = vpW / 2 - centerX * targetZoom;
    const nextPanY = vpH / 2 - centerY * targetZoom;

    state.panVx = 0;
    state.panVy = 0;

    if (animate) {
      state.targetZoom = targetZoom;
      state.targetPanX = nextPanX;
      state.targetPanY = nextPanY;
      state.zoomAnimating = true;
      ensureSimLoop();
    } else {
      state.zoom = targetZoom;
      state.panX = nextPanX;
      state.panY = nextPanY;
      state.targetZoom = targetZoom;
      state.targetPanX = nextPanX;
      state.targetPanY = nextPanY;
      state.zoomAnimating = false;
      applyWorldTransform();
      drawConnectors();
    }
  }

  function zoomAroundPoint(nextZoom, clientX, clientY) {
    const { viewport } = getEls();
    if (!viewport) return;

    const baseZoom = state.zoomAnimating ? state.targetZoom : state.zoom;
    const basePanX = state.zoomAnimating ? state.targetPanX : state.panX;
    const basePanY = state.zoomAnimating ? state.targetPanY : state.panY;

    const clamped = clamp(nextZoom, MIN_ZOOM, MAX_ZOOM);
    if (Math.abs(clamped - baseZoom) < 0.0001) return;

    const rect = viewport.getBoundingClientRect();
    const cx = clientX - rect.left;
    const cy = clientY - rect.top;

    // Keep world point under cursor stationary while smoothly easing zoom (Google Earth style!).
    const worldX = (cx - basePanX) / baseZoom;
    const worldY = (cy - basePanY) / baseZoom;

    state.panVx = 0;
    state.panVy = 0;
    state.targetZoom = clamped;
    state.targetPanX = cx - worldX * clamped;
    state.targetPanY = cy - worldY * clamped;
    state.zoomAnimating = true;
    ensureSimLoop();
  }

  function zoomCenter(factor) {
    const { viewport } = getEls();
    if (!viewport) return;
    const rect = viewport.getBoundingClientRect();
    const baseZoom = state.zoomAnimating ? state.targetZoom : state.zoom;
    zoomAroundPoint(baseZoom * factor, rect.left + rect.width / 2, rect.top + rect.height / 2);
  }

  function resetLayout() {
    state.positions = {};
    try {
      localStorage.removeItem(storageKey(state.scope));
    } catch {
      // Ignore storage errors.
    }
    state.bodies.forEach((b) => {
      b.x = 0;
      b.y = 0;
      b.vx = 0;
      b.vy = 0;
      pulseJelly(b, 0.22);
      applyBodyVisual(b);
    });
    drawConnectors();
    fitToView(true);
  }

  function startPinchIfReady(viewport) {
    if (activePointers.size !== 2) return false;
    const pts = Array.from(activePointers.values());
    const dist = Math.max(12, Math.hypot(pts[1].x - pts[0].x, pts[1].y - pts[0].y));
    const midX = (pts[0].x + pts[1].x) / 2;
    const midY = (pts[0].y + pts[1].y) / 2;
    const rect = viewport.getBoundingClientRect();

    // Cancel any single-finger drag cleanly when second finger touches down.
    if (activeInteraction && activeInteraction.type === "orb" && activeInteraction.el) {
      activeInteraction.el.classList.remove("is-dragging");
    }
    activeInteraction = null;
    viewport.classList.remove("is-panning");

    state.panVx = 0;
    state.panVy = 0;
    state.zoomAnimating = false;

    pinchState = {
      startDist: dist,
      startZoom: state.zoom,
      startWorldX: (midX - rect.left - state.panX) / state.zoom,
      startWorldY: (midY - rect.top - state.panY) / state.zoom,
    };
    return true;
  }

  function handlePointerDown(e) {
    const { viewport } = getEls();
    if (!viewport || !viewport.contains(e.target)) return;
    if (e.pointerType === "mouse" && e.button !== 0) return;

    // Never hijack clicks on floating note buttons or form controls.
    if (e.target.closest("button, a, input, select, textarea")) return;

    activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (activePointers.size === 2) {
      startPinchIfReady(viewport);
      return;
    }
    if (activePointers.size > 2) return;

    // Grab stops existing pan/zoom glide immediately.
    state.panVx = 0;
    state.panVy = 0;
    state.zoomAnimating = false;

    const now = performance.now();
    const orbWrap = e.target.closest("[data-drag-id]");
    if (orbWrap) {
      const id = orbWrap.getAttribute("data-drag-id");
      const body = state.bodyMap.get(id);
      if (!body) return;
      body.vx = 0;
      body.vy = 0;

      activeInteraction = {
        type: "orb",
        pointerId: e.pointerId,
        el: orbWrap,
        body,
        id,
        startX: e.clientX,
        startY: e.clientY,
        lastX: e.clientX,
        lastY: e.clientY,
        lastMs: now,
        origX: body.x,
        origY: body.y,
        velX: 0,
        velY: 0,
        moved: false,
      };
    } else {
      activeInteraction = {
        type: "pan",
        pointerId: e.pointerId,
        startX: e.clientX,
        startY: e.clientY,
        lastX: e.clientX,
        lastY: e.clientY,
        lastMs: now,
        origPanX: state.panX,
        origPanY: state.panY,
        velX: 0,
        velY: 0,
        moved: false,
      };
      viewport.classList.add("is-panning");
    }
  }

  function handlePointerMove(e) {
    if (activePointers.has(e.pointerId)) {
      activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
    }

    // Two-finger mobile pinch-to-zoom + pan centered between fingers!
    if (pinchState && activePointers.size === 2) {
      const { viewport } = getEls();
      if (!viewport) return;
      const pts = Array.from(activePointers.values());
      const dist = Math.max(12, Math.hypot(pts[1].x - pts[0].x, pts[1].y - pts[0].y));
      const midX = (pts[0].x + pts[1].x) / 2;
      const midY = (pts[0].y + pts[1].y) / 2;
      const rect = viewport.getBoundingClientRect();

      const nextZoom = clamp(pinchState.startZoom * (dist / pinchState.startDist), MIN_ZOOM, MAX_ZOOM);
      state.zoom = nextZoom;
      state.panX = midX - rect.left - pinchState.startWorldX * nextZoom;
      state.panY = midY - rect.top - pinchState.startWorldY * nextZoom;
      state.targetZoom = state.zoom;
      state.targetPanX = state.panX;
      state.targetPanY = state.panY;
      applyWorldTransform();
      suppressClickUntil = Date.now() + 260;
      return;
    }

    if (!activeInteraction || e.pointerId !== activeInteraction.pointerId) return;

    const dx = e.clientX - activeInteraction.startX;
    const dy = e.clientY - activeInteraction.startY;
    const now = performance.now();
    const stepDt = Math.max(0.004, (now - activeInteraction.lastMs) / 1000);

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
        pulseJelly(activeInteraction.body, 0.25);
        ensureSimLoop();
      }
    }

    if (!activeInteraction.moved) return;

    const stepDx = e.clientX - activeInteraction.lastX;
    const stepDy = e.clientY - activeInteraction.lastY;
    activeInteraction.lastX = e.clientX;
    activeInteraction.lastY = e.clientY;
    activeInteraction.lastMs = now;

    // Exponentially smoothed velocity (feels responsive, filters out mouse spikes).
    const instVx = stepDx / stepDt;
    const instVy = stepDy / stepDt;
    activeInteraction.velX = activeInteraction.velX * 0.55 + instVx * 0.45;
    activeInteraction.velY = activeInteraction.velY * 0.55 + instVy * 0.45;

    if (activeInteraction.type === "pan") {
      state.panX = activeInteraction.origPanX + dx;
      state.panY = activeInteraction.origPanY + dy;
      state.targetPanX = state.panX;
      state.targetPanY = state.panY;
      applyWorldTransform();
    } else if (activeInteraction.type === "orb") {
      const b = activeInteraction.body;
      b.x = activeInteraction.origX + dx / state.zoom;
      b.y = activeInteraction.origY + dy / state.zoom;
      constrainToBounds(b, false);
      b.vx = 0;
      b.vy = 0;
      applyBodyVisual(b);
      drawConnectors();
      ensureSimLoop();
    }
  }

  function handlePointerUp(e) {
    activePointers.delete(e.pointerId);
    if (pinchState && activePointers.size < 2) {
      pinchState = null;
      suppressClickUntil = Date.now() + 220;
      if (!activeInteraction) {
        window.dispatchEvent(new CustomEvent("kubenotes:interactionEnd"));
      }
    }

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

    // If user paused their pointer briefly before releasing, zero out release flick cleanly.
    const idleMs = performance.now() - activeInteraction.lastMs;
    const releaseFactor = idleMs > 90 ? 0 : 0.65;

    if (activeInteraction.type === "pan" && activeInteraction.moved) {
      const [pvx, pvy] = clampVec(
        activeInteraction.velX * releaseFactor,
        activeInteraction.velY * releaseFactor,
        MAX_PAN_SPEED
      );
      state.panVx = pvx;
      state.panVy = pvy;
      if (Math.hypot(pvx, pvy) > 10) {
        ensureSimLoop();
      }
    } else if (activeInteraction.type === "orb") {
      activeInteraction.el.classList.remove("is-dragging");
      if (activeInteraction.moved) {
        const b = activeInteraction.body;
        const [ovx, ovy] = clampVec(
          (activeInteraction.velX / state.zoom) * releaseFactor,
          (activeInteraction.velY / state.zoom) * releaseFactor,
          MAX_ORB_SPEED
        );
        b.vx = ovx;
        b.vy = ovy;
        // Subtle tactile settle bounce on drop!
        pulseJelly(b, -0.35);
        state.dirtySave = true;
        ensureSimLoop();
        suppressClickUntil = Date.now() + 260;
      }
    }

    activeInteraction = null;
    if (!pinchState) {
      window.dispatchEvent(new CustomEvent("kubenotes:interactionEnd"));
    }
  }

  function handleWheel(e) {
    const { viewport } = getEls();
    if (!viewport || !viewport.contains(e.target)) return;
    e.preventDefault();

    const baseZoom = state.zoomAnimating ? state.targetZoom : state.zoom;
    const intensity = e.ctrlKey ? 0.01 : 0.0018;
    const factor = Math.exp(-e.deltaY * intensity);
    zoomAroundPoint(baseZoom * factor, e.clientX, e.clientY);
  }

  function handleClickCapture(e) {
    if (Date.now() < suppressClickUntil) {
      e.stopPropagation();
      e.preventDefault();
    }
  }

  function handleKeyDown(e) {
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

    if (state.rafId) {
      window.cancelAnimationFrame(state.rafId);
      state.rafId = 0;
    }

    const nextScope = viewport.getAttribute("data-map-scope") || "cluster";
    const scopeChanged = nextScope !== state.scope;
    state.scope = nextScope;
    state.positions = loadPositions(nextScope);
    state.panVx = 0;
    state.panVy = 0;
    state.zoomAnimating = false;

    if (!isSwap || scopeChanged) {
      state.zoom = 1;
      state.panX = 0;
      state.panY = 0;
      state.targetZoom = 1;
      state.targetPanX = 0;
      state.targetPanY = 0;
      applyWorldTransform();
      window.requestAnimationFrame(() => {
        rebuildBodies();
        fitToView(false);
        // Gentle entrance bounce for fresh subtrees!
        state.bodies.forEach((b) => pulseJelly(b, 0.22));
        ensureSimLoop();
      });
    } else {
      // Same-scope refresh (e.g. live cluster update or note edit):
      // Re-apply camera transform and orb offsets synchronously before paint so the
      // camera never jumps and bubbles never shake or trigger collision bounce.
      applyWorldTransform();
      rebuildBodies();
      drawConnectors();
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

    window.addEventListener("resize", () => {
      rebuildBodies();
      drawConnectors();
    });

    const btnIn = document.getElementById("btn-zoom-in");
    const btnOut = document.getElementById("btn-zoom-out");
    const btnFit = document.getElementById("btn-zoom-fit");
    const btnReset = document.getElementById("btn-layout-reset");

    if (btnIn) btnIn.addEventListener("click", () => zoomCenter(1.25));
    if (btnOut) btnOut.addEventListener("click", () => zoomCenter(1 / 1.25));
    if (btnFit) btnFit.addEventListener("click", () => fitToView(true));
    if (btnReset) btnReset.addEventListener("click", () => resetLayout());

    document.body.addEventListener("click", (e) => {
      const chip = e.target && e.target.closest && e.target.closest(".issue-chip[data-open-drawer]");
      if (chip && window.htmx) {
        const drawerUrl = chip.getAttribute("data-open-drawer");
        if (drawerUrl) {
          window.htmx.ajax("GET", drawerUrl, { target: "#inspector-drawer", swap: "innerHTML" });
        }
      }
    });

    let savedIssuesScroll = 0;

    document.body.addEventListener("htmx:beforeSwap", (e) => {
      if (e.detail && e.detail.target && e.detail.target.id === "bubble-stage") {
        const scroller = e.detail.target.querySelector(".issues-pills-scroll");
        savedIssuesScroll = scroller ? scroller.scrollLeft : 0;
      }
    });

    // Apply camera transform & orb offsets on htmx:afterSettle (NOT htmx:afterSwap):
    // HTMX settles `style` attributes by removing inline styles absent from server HTML,
    // which would wipe #map-world's transform 20ms after afterSwap and reset the camera.
    document.body.addEventListener("htmx:afterSettle", (e) => {
      if (e.detail && e.detail.target && e.detail.target.id === "bubble-stage") {
        initStage(true);
        if (savedIssuesScroll > 0) {
          const scroller = e.detail.target.querySelector(".issues-pills-scroll");
          if (scroller) scroller.scrollLeft = savedIssuesScroll;
        }
      }
    });
  }

  window.KubeNotesMap = {
    zoomIn: () => zoomCenter(1.25),
    zoomOut: () => zoomCenter(1 / 1.25),
    fit: () => fitToView(true),
    resetLayout,
    reinit: () => initStage(true),
    isInteracting: () => Boolean(activeInteraction || pinchState),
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
