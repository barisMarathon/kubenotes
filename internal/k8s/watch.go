package k8s

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/informers"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

const informerSyncTimeout = 15 * time.Second

// Start launches strictly read-only SharedInformers for Namespaces, Deployments,
// and Pods. Once synced, reads are served directly from the in-memory informer cache
// (avoiding per-request List calls to kube-apiserver) and live changes are broadcast
// to subscribers. Safe to call once; subsequent calls are no-ops.
func (c *Client) Start(ctx context.Context) error {
	c.mu.Lock()
	if c.watchStarted {
		c.mu.Unlock()
		return nil
	}
	c.watchStarted = true
	c.mu.Unlock()

	// Resync period 0 avoids periodic no-op UpdateFunc storms on large clusters;
	// the watch stream keeps the in-memory cache continuously up to date.
	factory := informers.NewSharedInformerFactory(c.cs, 0)

	nsInformer := factory.Core().V1().Namespaces()
	depInformer := factory.Apps().V1().Deployments()
	podInformer := factory.Core().V1().Pods()

	var synced atomic.Bool

	_, err := nsInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if !synced.Load() {
				return
			}
			if ns, ok := obj.(*corev1.Namespace); ok {
				c.emit(WatchEvent{Kind: domain.KindNamespace, Name: ns.Name, Action: "add"})
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			if !synced.Load() {
				return
			}
			oldNS, ok1 := oldObj.(*corev1.Namespace)
			newNS, ok2 := newObj.(*corev1.Namespace)
			if ok1 && ok2 && namespaceVisiblyChanged(oldNS, newNS) {
				c.emit(WatchEvent{Kind: domain.KindNamespace, Name: newNS.Name, Action: "update"})
			}
		},
		DeleteFunc: func(obj any) {
			if !synced.Load() {
				return
			}
			if ns, ok := unwrapObject[*corev1.Namespace](obj); ok {
				c.emit(WatchEvent{Kind: domain.KindNamespace, Name: ns.Name, Action: "delete"})
			}
		},
	})
	if err != nil {
		return fmt.Errorf("register namespace informer handler: %w", err)
	}

	_, err = depInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if !synced.Load() {
				return
			}
			if d, ok := obj.(*appsv1.Deployment); ok {
				c.emit(WatchEvent{Kind: domain.KindDeployment, Namespace: d.Namespace, Name: d.Name, Action: "add"})
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			if !synced.Load() {
				return
			}
			oldDep, ok1 := oldObj.(*appsv1.Deployment)
			newDep, ok2 := newObj.(*appsv1.Deployment)
			if ok1 && ok2 && deploymentVisiblyChanged(oldDep, newDep) {
				c.emit(WatchEvent{Kind: domain.KindDeployment, Namespace: newDep.Namespace, Name: newDep.Name, Action: "update"})
			}
		},
		DeleteFunc: func(obj any) {
			if !synced.Load() {
				return
			}
			if d, ok := unwrapObject[*appsv1.Deployment](obj); ok {
				c.emit(WatchEvent{Kind: domain.KindDeployment, Namespace: d.Namespace, Name: d.Name, Action: "delete"})
			}
		},
	})
	if err != nil {
		return fmt.Errorf("register deployment informer handler: %w", err)
	}

	_, err = podInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if !synced.Load() {
				return
			}
			if p, ok := obj.(*corev1.Pod); ok {
				c.emit(WatchEvent{Kind: domain.KindPod, Namespace: p.Namespace, Name: p.Name, Action: "add"})
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			if !synced.Load() {
				return
			}
			oldPod, ok1 := oldObj.(*corev1.Pod)
			newPod, ok2 := newObj.(*corev1.Pod)
			if ok1 && ok2 && podVisiblyChanged(oldPod, newPod) {
				c.emit(WatchEvent{Kind: domain.KindPod, Namespace: newPod.Namespace, Name: newPod.Name, Action: "update"})
			}
		},
		DeleteFunc: func(obj any) {
			if !synced.Load() {
				return
			}
			if p, ok := unwrapObject[*corev1.Pod](obj); ok {
				c.emit(WatchEvent{Kind: domain.KindPod, Namespace: p.Namespace, Name: p.Name, Action: "delete"})
			}
		},
	})
	if err != nil {
		return fmt.Errorf("register pod informer handler: %w", err)
	}

	nsLister := nsInformer.Lister()
	depLister := depInformer.Lister()
	podLister := podInformer.Lister()

	factory.Start(ctx.Done())

	syncCtx, cancel := context.WithTimeout(ctx, informerSyncTimeout)
	defer cancel()

	ok := cache.WaitForCacheSync(
		syncCtx.Done(),
		nsInformer.Informer().HasSynced,
		depInformer.Informer().HasSynced,
		podInformer.Informer().HasSynced,
	)

	if ok {
		c.mu.Lock()
		c.nsLister = nsLister
		c.depLister = depLister
		c.podLister = podLister
		c.cacheSynced = true
		c.mu.Unlock()
		synced.Store(true)
		return nil
	}

	// If initial sync timed out (e.g., slow API server), continue syncing in background
	// while falling back to direct read-only queries until ready.
	go func() {
		if cache.WaitForCacheSync(
			ctx.Done(),
			nsInformer.Informer().HasSynced,
			depInformer.Informer().HasSynced,
			podInformer.Informer().HasSynced,
		) {
			c.mu.Lock()
			c.nsLister = nsLister
			c.depLister = depLister
			c.podLister = podLister
			c.cacheSynced = true
			c.mu.Unlock()
			synced.Store(true)
			c.emit(WatchEvent{Kind: domain.KindPod, Action: "update"})
		}
	}()

	return fmt.Errorf("timed out waiting for kubernetes informer cache sync after %s (continuing in background)", informerSyncTimeout)
}

// Subscribe returns a channel that receives live Kubernetes watch events and an unsubscribe cleanup function.
func (c *Client) Subscribe() (<-chan WatchEvent, func()) {
	ch := make(chan WatchEvent, 32)
	c.subsMu.Lock()
	c.subscribers[ch] = struct{}{}
	c.subsMu.Unlock()

	unsub := func() {
		c.subsMu.Lock()
		if _, exists := c.subscribers[ch]; exists {
			delete(c.subscribers, ch)
			close(ch)
		}
		c.subsMu.Unlock()
	}
	return ch, unsub
}

func (c *Client) emit(ev WatchEvent) {
	c.subsMu.RLock()
	for ch := range c.subscribers {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber buffer is full so a slow consumer never stalls informers.
		}
	}
	c.subsMu.RUnlock()
}

func (c *Client) listers() (corelisters.NamespaceLister, appslisters.DeploymentLister, corelisters.PodLister, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.cacheSynced {
		return nil, nil, nil, false
	}
	return c.nsLister, c.depLister, c.podLister, true
}

func unwrapObject[T any](obj any) (T, bool) {
	if v, ok := obj.(T); ok {
		return v, true
	}
	if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		if v, ok := tombstone.Obj.(T); ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

func namespaceVisiblyChanged(oldNS, newNS *corev1.Namespace) bool {
	if oldNS.ResourceVersion == newNS.ResourceVersion {
		return false
	}
	a := summarizeNamespace(oldNS)
	b := summarizeNamespace(newNS)
	return a.Status != b.Status || a.StatusTone != b.StatusTone || len(a.Labels) != len(b.Labels)
}

func deploymentVisiblyChanged(oldDep, newDep *appsv1.Deployment) bool {
	if oldDep.ResourceVersion == newDep.ResourceVersion {
		return false
	}
	a := summarizeDeployment(oldDep)
	b := summarizeDeployment(newDep)
	return a.Status != b.Status ||
		a.StatusTone != b.StatusTone ||
		a.Ready != b.Ready ||
		!slices.Equal(a.Images, b.Images)
}

func podVisiblyChanged(oldPod, newPod *corev1.Pod) bool {
	if oldPod.ResourceVersion == newPod.ResourceVersion {
		return false
	}
	a := summarizePod(oldPod)
	b := summarizePod(newPod)
	return a.Status != b.Status ||
		a.StatusTone != b.StatusTone ||
		a.Ready != b.Ready ||
		a.Restarts != b.Restarts ||
		a.NodeName != b.NodeName ||
		!slices.Equal(a.Images, b.Images)
}
