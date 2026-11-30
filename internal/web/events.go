package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/k8s"
)

const (
	sseDebounceWindow  = 350 * time.Millisecond
	sseMaxCoalesceWait = 1200 * time.Millisecond
	sseKeepalivePeriod = 25 * time.Second
)

// liveEvent is a lightweight, non-confidential notification pushed to browser tabs over SSE.
// Actual HTML/data is always fetched through the role-enforced HTMX endpoints so no
// namespace names, pod details, or notes are ever leaked in the event stream.
type liveEvent struct {
	Type       string `json:"type"`                 // "clusterChanged" or "notesChanged"
	Kind       string `json:"kind,omitempty"`       // optional resource kind hint
	SystemOnly bool   `json:"systemOnly,omitempty"` // true if all coalesced K8s events were in system namespaces
	DemoHidden bool   `json:"-"`                    // internal flag: true if all coalesced K8s events were demo-hidden
}

type eventHub struct {
	mu      sync.RWMutex
	clients map[chan liveEvent]struct{}
	done    chan struct{}
	once    sync.Once
}

func newEventHub() *eventHub {
	return &eventHub{
		clients: make(map[chan liveEvent]struct{}),
		done:    make(chan struct{}),
	}
}

func (h *eventHub) subscribe() (<-chan liveEvent, func()) {
	ch := make(chan liveEvent, 16)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		if _, ok := h.clients[ch]; ok {
			delete(h.clients, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

func (h *eventHub) publish(ev liveEvent) {
	h.mu.RLock()
	for ch := range h.clients {
		select {
		case ch <- ev:
		default:
			// Slow browser tab — drop coalesced nudge rather than blocking broadcaster.
		}
	}
	h.mu.RUnlock()
}

func (h *eventHub) close() {
	h.once.Do(func() {
		close(h.done)
	})
}

// Start launches background Kubernetes watch informers (when supported by the Inspector)
// and bridges live cluster events into the debounced SSE hub until ctx is canceled.
func (s *Server) Start(ctx context.Context) {
	go func() {
		<-ctx.Done()
		s.events.close()
	}()

	watcher, ok := s.inspector.(k8s.Watcher)
	if !ok {
		return
	}

	if err := watcher.Start(ctx); err != nil {
		s.logger.Warn("kubernetes informer initial sync warning", "err", err)
	} else {
		s.logger.Info("kubernetes live watch informers synced (strictly read-only)")
	}

	watchCh, unsub := watcher.Subscribe()
	go s.runWatchBroadcaster(ctx, watchCh, unsub)
}

func (s *Server) runWatchBroadcaster(ctx context.Context, watchCh <-chan k8s.WatchEvent, unsub func()) {
	defer unsub()

	var (
		pending    bool
		allSystem  bool
		allHidden  bool
		lastKind   domain.ResourceKind
		multiKind  bool
		debounceT  *time.Timer
		maxWaitT   *time.Timer
		debounceCh <-chan time.Time
		maxWaitCh  <-chan time.Time
	)

	stopTimers := func() {
		if debounceT != nil {
			if !debounceT.Stop() {
				select {
				case <-debounceT.C:
				default:
				}
			}
			debounceT = nil
			debounceCh = nil
		}
		if maxWaitT != nil {
			if !maxWaitT.Stop() {
				select {
				case <-maxWaitT.C:
				default:
				}
			}
			maxWaitT = nil
			maxWaitCh = nil
		}
	}
	defer stopTimers()

	flush := func() {
		if !pending {
			return
		}
		kindStr := string(lastKind)
		if multiKind {
			kindStr = ""
		}
		s.events.publish(liveEvent{
			Type:       "clusterChanged",
			Kind:       kindStr,
			SystemOnly: allSystem,
			DemoHidden: allHidden,
		})
		pending = false
		allSystem = false
		allHidden = false
		lastKind = ""
		multiKind = false
		stopTimers()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-watchCh:
			if !ok {
				return
			}
			ns := ev.Namespace
			if ev.Kind == domain.KindNamespace {
				ns = ev.Name
			}
			isSys := domain.IsSystemNamespace(ns)
			isHid := isDemoHiddenNamespace(ns)

			if !pending {
				pending = true
				allSystem = isSys
				allHidden = isHid
				lastKind = ev.Kind
				multiKind = false
				maxWaitT = time.NewTimer(sseMaxCoalesceWait)
				maxWaitCh = maxWaitT.C
			} else {
				if !isSys {
					allSystem = false
				}
				if !isHid {
					allHidden = false
				}
				if ev.Kind != lastKind {
					multiKind = true
				}
			}

			if debounceT == nil {
				debounceT = time.NewTimer(sseDebounceWindow)
				debounceCh = debounceT.C
			} else {
				if !debounceT.Stop() {
					select {
					case <-debounceT.C:
					default:
					}
				}
				debounceT.Reset(sseDebounceWindow)
			}
		case <-debounceCh:
			flush()
		case <-maxWaitCh:
			flush()
		}
	}
}

func (s *Server) notifyNotesChanged() {
	if s.events != nil {
		s.events.publish(liveEvent{Type: "notesChanged"})
	}
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	s.serveSSE(w, r, false)
}

func (s *Server) handleDemoEventsSSE(w http.ResponseWriter, r *http.Request) {
	s.serveSSE(w, r, true)
}

func (s *Server) serveSSE(w http.ResponseWriter, r *http.Request, publicDemo bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	_, _ = fmt.Fprint(w, "event: connected\ndata: {\"live\":true}\n\n")
	flusher.Flush()

	ch, unsub := s.events.subscribe()
	defer unsub()

	keepalive := time.NewTicker(sseKeepalivePeriod)
	defer keepalive.Stop()

	reqDone := r.Context().Done()
	for {
		select {
		case <-reqDone:
			return
		case <-s.events.done:
			return
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			if publicDemo {
				// Public preview only receives non-hidden cluster updates, never team note events.
				if ev.Type != "clusterChanged" || ev.DemoHidden {
					continue
				}
				_, _ = fmt.Fprint(w, "event: clusterChanged\ndata: {}\n\n")
				flusher.Flush()
				continue
			}

			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload)
			flusher.Flush()
		}
	}
}
