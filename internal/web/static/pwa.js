// KubeNotes PWA install, dismissible welcome banner, and minimalistic mobile panels.
(() => {
  const HERO_KEY = "kubenotes_demo_hero_dismissed";
  let deferredInstallPrompt = null;

  function isStandalone() {
    return (
      (window.matchMedia && window.matchMedia("(display-mode: standalone)").matches) ||
      window.navigator.standalone === true
    );
  }

  function isIOS() {
    const ua = window.navigator.userAgent || "";
    return /iPhone|iPad|iPod/i.test(ua) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  }

  function showInstallToast(message) {
    let toast = document.getElementById("pwa-install-toast");
    if (!toast) {
      toast = document.createElement("div");
      toast.id = "pwa-install-toast";
      toast.className = "pwa-toast";
      document.body.appendChild(toast);
    }
    toast.textContent = message;
    toast.classList.add("is-visible");
    window.clearTimeout(toast._hideTimer);
    toast._hideTimer = window.setTimeout(() => {
      toast.classList.remove("is-visible");
    }, 5200);
  }

  function updateInstallButtons() {
    const btns = document.querySelectorAll("[data-pwa-install]");
    const show = !isStandalone() && (deferredInstallPrompt !== null || isIOS());
    btns.forEach((btn) => {
      btn.hidden = !show;
    });
  }

  async function triggerInstall() {
    if (deferredInstallPrompt) {
      const promptEvent = deferredInstallPrompt;
      deferredInstallPrompt = null;
      promptEvent.prompt();
      try {
        await promptEvent.userChoice;
      } catch {
        // Ignore user dismiss.
      }
      updateInstallButtons();
      return;
    }
    if (isIOS() && !isStandalone()) {
      showInstallToast("Safari: tap Share (⎋) then 'Add to Home Screen' to install KubeNotes.");
    }
  }

  function initServiceWorker() {
    if ("serviceWorker" in navigator) {
      window.addEventListener("load", () => {
        navigator.serviceWorker.register("/sw.js", { scope: "/" }).catch(() => {
          // Ignore registration failures on insecure dev hosts.
        });
      });
    }

    window.addEventListener("beforeinstallprompt", (e) => {
      e.preventDefault();
      deferredInstallPrompt = e;
      updateInstallButtons();
    });

    window.addEventListener("appinstalled", () => {
      deferredInstallPrompt = null;
      updateInstallButtons();
      showInstallToast("KubeNotes installed on your device.");
    });
  }

  function initDismissibleHero() {
    const hero = document.getElementById("demo-hero-strip");
    if (!hero) return;

    try {
      if (window.localStorage.getItem(HERO_KEY) === "1") {
        hero.classList.add("is-dismissed");
      }
    } catch {
      // Ignore storage errors.
    }

    const closeBtn = document.getElementById("btn-dismiss-hero");
    if (closeBtn) {
      closeBtn.addEventListener("click", () => {
        hero.classList.add("is-dismissed");
        try {
          window.localStorage.setItem(HERO_KEY, "1");
        } catch {
          // Ignore storage errors.
        }
        window.requestAnimationFrame(() => {
          if (window.KubeNotesMap && typeof window.KubeNotesMap.fit === "function") {
            window.KubeNotesMap.fit();
          }
        });
      });
    }
  }

  function closeMobilePanels() {
    document.body.classList.remove("mobile-filter-open", "mobile-menu-open");
    document.querySelectorAll("[data-toggle-panel]").forEach((btn) => {
      btn.setAttribute("aria-expanded", "false");
    });
  }

  function initMobilePanels() {
    document.addEventListener("click", (e) => {
      const installBtn = e.target.closest && e.target.closest("[data-pwa-install]");
      if (installBtn) {
        e.preventDefault();
        closeMobilePanels();
        triggerInstall();
        return;
      }

      const toggleBtn = e.target.closest && e.target.closest("[data-toggle-panel]");
      if (toggleBtn) {
        e.preventDefault();
        const kind = toggleBtn.getAttribute("data-toggle-panel");
        const cls = kind === "filter" ? "mobile-filter-open" : "mobile-menu-open";
        const wasOpen = document.body.classList.contains(cls);
        closeMobilePanels();
        if (!wasOpen) {
          document.body.classList.add(cls);
          toggleBtn.setAttribute("aria-expanded", "true");
          if (kind === "filter") {
            const input = document.querySelector(".hud-controls input[type='search']");
            if (input) window.setTimeout(() => input.focus(), 60);
          }
        }
        return;
      }

      // Close open mobile dropdowns when tapping on the map canvas or outside the HUD.
      if (
        (document.body.classList.contains("mobile-filter-open") ||
          document.body.classList.contains("mobile-menu-open")) &&
        !e.target.closest(".map-hud")
      ) {
        closeMobilePanels();
      }
    });

    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") closeMobilePanels();
    });

    // Auto-collapse mobile filter tray after choosing a namespace so bubbles are immediately visible.
    document.addEventListener("change", (e) => {
      if (e.target && e.target.matches && e.target.matches(".hud-select")) {
        closeMobilePanels();
      }
    });

    // Refit bubble map smoothly on phone rotation between portrait and landscape.
    let orientTimer = null;
    const handleOrientation = () => {
      closeMobilePanels();
      window.clearTimeout(orientTimer);
      orientTimer = window.setTimeout(() => {
        if (window.KubeNotesMap && typeof window.KubeNotesMap.fit === "function") {
          window.KubeNotesMap.fit();
        }
      }, 180);
    };
    window.addEventListener("orientationchange", handleOrientation);
  }

  function boot() {
    initServiceWorker();
    initDismissibleHero();
    initMobilePanels();
    updateInstallButtons();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", boot);
  } else {
    boot();
  }
})();
