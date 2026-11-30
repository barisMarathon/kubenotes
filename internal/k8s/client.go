package k8s

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

// Client implements the strictly read-only Inspector (and Watcher) interface against a Kubernetes API server.
type Client struct {
	cs          kubernetes.Interface
	clusterName string
	mode        string

	mu           sync.RWMutex
	watchStarted bool
	cacheSynced  bool
	nsLister     corelisters.NamespaceLister
	depLister    appslisters.DeploymentLister
	podLister    corelisters.PodLister

	versionMu     sync.RWMutex
	cachedVersion string

	subsMu      sync.RWMutex
	subscribers map[chan WatchEvent]struct{}
}

// NewClient wraps an existing kubernetes.Interface (useful for tests with fake clientset).
func NewClient(cs kubernetes.Interface, clusterName, mode string) *Client {
	if clusterName == "" {
		clusterName = "kubernetes"
	}
	if mode == "" {
		mode = "in-cluster"
	}
	return &Client{
		cs:          cs,
		clusterName: clusterName,
		mode:        mode,
		subscribers: make(map[chan WatchEvent]struct{}),
	}
}

// Connect builds a read-only Kubernetes client using in-cluster config first,
// falling back to kubeconfigPath if provided (for local development).
func Connect(kubeconfigPath, clusterName string) (*Client, error) {
	var (
		cfg  *rest.Config
		mode string
		err  error
	)

	if kubeconfigPath == "" {
		cfg, err = rest.InClusterConfig()
		if err == nil {
			mode = "in-cluster"
		}
	}

	if cfg == nil {
		loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
		if kubeconfigPath != "" {
			loadingRules.ExplicitPath = kubeconfigPath
		}
		clientCfg := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			loadingRules,
			&clientcmd.ConfigOverrides{},
		)
		cfg, err = clientCfg.ClientConfig()
		if err != nil {
			return nil, fmt.Errorf("load kubernetes config (in-cluster or kubeconfig): %w", err)
		}
		mode = "kubeconfig"
		if clusterName == "" {
			if rawCfg, rawErr := clientCfg.RawConfig(); rawErr == nil && rawCfg.CurrentContext != "" {
				clusterName = rawCfg.CurrentContext
			}
		}
	}

	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes clientset: %w", err)
	}
	if clusterName == "" {
		clusterName = "in-cluster"
	}
	return NewClient(cs, clusterName, mode), nil
}

func (c *Client) serverVersion() string {
	c.versionMu.RLock()
	v := c.cachedVersion
	c.versionMu.RUnlock()
	if v != "" {
		return v
	}
	if ver, err := c.cs.Discovery().ServerVersion(); err == nil && ver != nil && ver.GitVersion != "" {
		c.versionMu.Lock()
		c.cachedVersion = ver.GitVersion
		c.versionMu.Unlock()
		return ver.GitVersion
	}
	return ""
}

func (c *Client) ClusterInfo(ctx context.Context) domain.ClusterInfo {
	info := domain.ClusterInfo{
		Name:     c.clusterName,
		Mode:     c.mode,
		ReadOnly: true,
	}

	if v := c.serverVersion(); v != "" {
		info.Version = v
		info.Connected = true
	}

	if nsLister, _, _, ok := c.listers(); ok {
		if items, err := nsLister.List(labels.Everything()); err == nil {
			info.Connected = true
			info.Namespaces = len(items)
			return info
		}
	}

	nsList, err := c.cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		info.LastError = err.Error()
		return info
	}
	info.Connected = true
	info.Namespaces = len(nsList.Items)
	return info
}

func (c *Client) ListNamespaces(ctx context.Context) ([]string, error) {
	if nsLister, _, _, ok := c.listers(); ok {
		items, err := nsLister.List(labels.Everything())
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(items))
		for _, ns := range items {
			names = append(names, ns.Name)
		}
		sort.Strings(names)
		return names, nil
	}

	list, err := c.cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(list.Items))
	for _, ns := range list.Items {
		names = append(names, ns.Name)
	}
	sort.Strings(names)
	return names, nil
}

func (c *Client) ResourceCounts(ctx context.Context, namespace string) (map[domain.ResourceKind]int, error) {
	counts := make(map[domain.ResourceKind]int, 3)

	if nsLister, depLister, podLister, ok := c.listers(); ok {
		nsItems, err := nsLister.List(labels.Everything())
		if err != nil {
			return nil, err
		}
		counts[domain.KindNamespace] = len(nsItems)

		var depItems []*appsv1.Deployment
		if namespace == "" {
			depItems, err = depLister.List(labels.Everything())
		} else {
			depItems, err = depLister.Deployments(namespace).List(labels.Everything())
		}
		if err != nil {
			return nil, err
		}
		counts[domain.KindDeployment] = len(depItems)

		var podItems []*corev1.Pod
		if namespace == "" {
			podItems, err = podLister.List(labels.Everything())
		} else {
			podItems, err = podLister.Pods(namespace).List(labels.Everything())
		}
		if err != nil {
			return nil, err
		}
		counts[domain.KindPod] = len(podItems)
		return counts, nil
	}

	nsList, err := c.cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	counts[domain.KindNamespace] = len(nsList.Items)

	depList, err := c.cs.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	counts[domain.KindDeployment] = len(depList.Items)

	podList, err := c.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	counts[domain.KindPod] = len(podList.Items)

	return counts, nil
}

func (c *Client) ListResources(ctx context.Context, kind domain.ResourceKind, namespace string) ([]domain.ResourceSummary, error) {
	switch kind {
	case domain.KindNamespace:
		return c.listNamespaces(ctx)
	case domain.KindDeployment:
		return c.listDeployments(ctx, namespace)
	case domain.KindPod:
		return c.listPods(ctx, namespace)
	default:
		return nil, fmt.Errorf("unsupported resource kind: %s", kind)
	}
}

func (c *Client) GetResource(ctx context.Context, ref domain.ResourceRef) (domain.ResourceDetail, error) {
	norm, err := ref.Normalize()
	if err != nil {
		return domain.ResourceDetail{}, err
	}
	switch norm.Kind {
	case domain.KindNamespace:
		return c.getNamespace(ctx, norm.Name)
	case domain.KindDeployment:
		return c.getDeployment(ctx, norm.Namespace, norm.Name)
	case domain.KindPod:
		return c.getPod(ctx, norm.Namespace, norm.Name)
	default:
		return domain.ResourceDetail{}, fmt.Errorf("unsupported resource kind: %s", norm.Kind)
	}
}

func (c *Client) listNamespaces(ctx context.Context) ([]domain.ResourceSummary, error) {
	if nsLister, _, _, ok := c.listers(); ok {
		items, err := nsLister.List(labels.Everything())
		if err != nil {
			return nil, err
		}
		out := make([]domain.ResourceSummary, 0, len(items))
		for _, ns := range items {
			out = append(out, summarizeNamespace(ns))
		}
		sortSummaries(out)
		return out, nil
	}

	list, err := c.cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]domain.ResourceSummary, 0, len(list.Items))
	for _, ns := range list.Items {
		out = append(out, summarizeNamespace(&ns))
	}
	sortSummaries(out)
	return out, nil
}

func (c *Client) listDeployments(ctx context.Context, namespace string) ([]domain.ResourceSummary, error) {
	if _, depLister, _, ok := c.listers(); ok {
		var (
			items []*appsv1.Deployment
			err   error
		)
		if namespace == "" {
			items, err = depLister.List(labels.Everything())
		} else {
			items, err = depLister.Deployments(namespace).List(labels.Everything())
		}
		if err != nil {
			return nil, err
		}
		out := make([]domain.ResourceSummary, 0, len(items))
		for _, d := range items {
			out = append(out, summarizeDeployment(d))
		}
		sortSummaries(out)
		return out, nil
	}

	list, err := c.cs.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]domain.ResourceSummary, 0, len(list.Items))
	for _, d := range list.Items {
		out = append(out, summarizeDeployment(&d))
	}
	sortSummaries(out)
	return out, nil
}

func (c *Client) listPods(ctx context.Context, namespace string) ([]domain.ResourceSummary, error) {
	if _, depLister, podLister, ok := c.listers(); ok {
		var (
			pods []*corev1.Pod
			deps []*appsv1.Deployment
			err  error
		)
		if namespace == "" {
			pods, err = podLister.List(labels.Everything())
		} else {
			pods, err = podLister.Pods(namespace).List(labels.Everything())
		}
		if err != nil {
			return nil, err
		}
		if namespace == "" {
			deps, _ = depLister.List(labels.Everything())
		} else {
			deps, _ = depLister.Deployments(namespace).List(labels.Everything())
		}

		out := make([]domain.ResourceSummary, 0, len(pods))
		for _, p := range pods {
			s := summarizePod(p)
			s.OwnerRef = inferOwningDeploymentPtrs(p, deps)
			out = append(out, s)
		}
		sortSummaries(out)
		return out, nil
	}

	list, err := c.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	// Best-effort fetch of deployments in scope so pods link to their owning deployment.
	var deployments []appsv1.Deployment
	if depList, depErr := c.cs.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{}); depErr == nil {
		deployments = depList.Items
	}

	out := make([]domain.ResourceSummary, 0, len(list.Items))
	for _, p := range list.Items {
		s := summarizePod(&p)
		s.OwnerRef = inferOwningDeployment(&p, deployments)
		out = append(out, s)
	}
	sortSummaries(out)
	return out, nil
}

func (c *Client) getNamespace(ctx context.Context, name string) (domain.ResourceDetail, error) {
	var (
		ns  *corev1.Namespace
		err error
	)
	nsLister, depLister, podLister, synced := c.listers()
	if synced {
		ns, err = nsLister.Get(name)
	} else {
		ns, err = c.cs.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			return domain.ResourceDetail{}, ErrResourceNotFound
		}
		return domain.ResourceDetail{}, err
	}

	detail := domain.ResourceDetail{
		Summary: summarizeNamespace(ns),
		Extra: map[string]string{
			"Phase": string(ns.Status.Phase),
		},
	}

	for _, cond := range ns.Status.Conditions {
		detail.Conditions = append(detail.Conditions, domain.ResourceCondition{
			Type:    string(cond.Type),
			Status:  string(cond.Status),
			Reason:  cond.Reason,
			Message: cond.Message,
		})
	}

	if synced {
		if deps, dErr := depLister.Deployments(name).List(labels.Everything()); dErr == nil {
			detail.Extra["Deployments"] = fmt.Sprintf("%d", len(deps))
		}
		if pods, pErr := podLister.Pods(name).List(labels.Everything()); pErr == nil {
			detail.Extra["Pods"] = fmt.Sprintf("%d", len(pods))
			for _, p := range pods {
				detail.ChildPods = append(detail.ChildPods, summarizePod(p))
			}
			sortSummaries(detail.ChildPods)
		}
		return detail, nil
	}

	if deps, err := c.cs.AppsV1().Deployments(name).List(ctx, metav1.ListOptions{}); err == nil {
		detail.Extra["Deployments"] = fmt.Sprintf("%d", len(deps.Items))
	}
	if pods, err := c.cs.CoreV1().Pods(name).List(ctx, metav1.ListOptions{}); err == nil {
		detail.Extra["Pods"] = fmt.Sprintf("%d", len(pods.Items))
		for _, p := range pods.Items {
			detail.ChildPods = append(detail.ChildPods, summarizePod(&p))
		}
		sortSummaries(detail.ChildPods)
	}

	return detail, nil
}

func (c *Client) getDeployment(ctx context.Context, namespace, name string) (domain.ResourceDetail, error) {
	var (
		dep *appsv1.Deployment
		err error
	)
	_, depLister, podLister, synced := c.listers()
	if synced {
		dep, err = depLister.Deployments(namespace).Get(name)
	} else {
		dep, err = c.cs.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			return domain.ResourceDetail{}, ErrResourceNotFound
		}
		return domain.ResourceDetail{}, err
	}

	desired := int32(1)
	if dep.Spec.Replicas != nil {
		desired = *dep.Spec.Replicas
	}

	extra := map[string]string{
		"Replicas":  fmt.Sprintf("%d desired / %d updated / %d ready / %d available", desired, dep.Status.UpdatedReplicas, dep.Status.ReadyReplicas, dep.Status.AvailableReplicas),
		"Strategy":  string(dep.Spec.Strategy.Type),
		"Selector":  metav1.FormatLabelSelector(dep.Spec.Selector),
		"Namespace": dep.Namespace,
	}

	detail := domain.ResourceDetail{
		Summary: summarizeDeployment(dep),
		Extra:   extra,
	}

	for _, cSpec := range dep.Spec.Template.Spec.Containers {
		detail.Containers = append(detail.Containers, domain.ContainerInfo{
			Name:  cSpec.Name,
			Image: cSpec.Image,
			State: "Template",
			Ready: true,
		})
	}

	for _, cond := range dep.Status.Conditions {
		detail.Conditions = append(detail.Conditions, domain.ResourceCondition{
			Type:    string(cond.Type),
			Status:  string(cond.Status),
			Reason:  cond.Reason,
			Message: cond.Message,
		})
	}

	if selector, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector); err == nil {
		if synced {
			if pods, pErr := podLister.Pods(namespace).List(selector); pErr == nil {
				for _, p := range pods {
					detail.ChildPods = append(detail.ChildPods, summarizePod(p))
				}
				sortSummaries(detail.ChildPods)
			}
		} else if pods, err := c.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: selector.String(),
		}); err == nil {
			for _, p := range pods.Items {
				detail.ChildPods = append(detail.ChildPods, summarizePod(&p))
			}
			sortSummaries(detail.ChildPods)
		}
	}

	return detail, nil
}

func (c *Client) getPod(ctx context.Context, namespace, name string) (domain.ResourceDetail, error) {
	var (
		pod *corev1.Pod
		err error
	)
	_, depLister, podLister, synced := c.listers()
	if synced {
		pod, err = podLister.Pods(namespace).Get(name)
	} else {
		pod, err = c.cs.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			return domain.ResourceDetail{}, ErrResourceNotFound
		}
		return domain.ResourceDetail{}, err
	}

	summary := summarizePod(pod)
	if synced {
		if deps, dErr := depLister.Deployments(namespace).List(labels.Everything()); dErr == nil {
			summary.OwnerRef = inferOwningDeploymentPtrs(pod, deps)
		}
	} else if depList, depErr := c.cs.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{}); depErr == nil {
		summary.OwnerRef = inferOwningDeployment(pod, depList.Items)
	}

	extra := map[string]string{
		"Phase":           string(pod.Status.Phase),
		"Node":            valueOrDash(pod.Spec.NodeName),
		"Pod IP":          valueOrDash(pod.Status.PodIP),
		"QoS Class":       valueOrDash(string(pod.Status.QOSClass)),
		"Service Account": valueOrDash(pod.Spec.ServiceAccountName),
		"Restart Policy":  valueOrDash(string(pod.Spec.RestartPolicy)),
	}

	detail := domain.ResourceDetail{
		Summary: summary,
		Extra:   extra,
	}

	statusByName := make(map[string]corev1.ContainerStatus, len(pod.Status.ContainerStatuses))
	for _, cs := range pod.Status.ContainerStatuses {
		statusByName[cs.Name] = cs
	}

	for _, cSpec := range pod.Spec.Containers {
		ci := domain.ContainerInfo{
			Name:  cSpec.Name,
			Image: cSpec.Image,
			State: "Pending",
		}
		if cs, ok := statusByName[cSpec.Name]; ok {
			ci.Ready = cs.Ready
			ci.Restarts = cs.RestartCount
			ci.State = containerStateString(cs.State)
		}
		detail.Containers = append(detail.Containers, ci)
	}

	for _, cond := range pod.Status.Conditions {
		detail.Conditions = append(detail.Conditions, domain.ResourceCondition{
			Type:    string(cond.Type),
			Status:  string(cond.Status),
			Reason:  cond.Reason,
			Message: cond.Message,
		})
	}

	return detail, nil
}

func summarizeNamespace(ns *corev1.Namespace) domain.ResourceSummary {
	status := string(ns.Status.Phase)
	if status == "" {
		status = "Active"
	}
	tone := "ok"
	if ns.DeletionTimestamp != nil || status == string(corev1.NamespaceTerminating) {
		status = "Terminating"
		tone = "warn"
	}
	return domain.ResourceSummary{
		Ref: domain.ResourceRef{
			Kind: domain.KindNamespace,
			Name: ns.Name,
		},
		UID:         string(ns.UID),
		Status:      status,
		StatusTone:  tone,
		Labels:      copyMap(ns.Labels),
		Annotations: copyMap(ns.Annotations),
		CreatedAt:   ns.CreationTimestamp.Time,
	}
}

func summarizeDeployment(d *appsv1.Deployment) domain.ResourceSummary {
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	ready := d.Status.ReadyReplicas
	avail := d.Status.AvailableReplicas

	status := "Available"
	tone := "ok"

	switch {
	case desired == 0:
		status = "Scaled to 0"
		tone = "muted"
	case ready < desired || avail < desired:
		status = "Progressing"
		tone = "warn"
		for _, cond := range d.Status.Conditions {
			if cond.Type == appsv1.DeploymentReplicaFailure && cond.Status == corev1.ConditionTrue {
				status = "Degraded"
				tone = "error"
				break
			}
			if cond.Type == appsv1.DeploymentAvailable && cond.Status == corev1.ConditionFalse && cond.Reason == "MinimumReplicasUnavailable" {
				status = "Degraded"
				tone = "error"
			}
		}
	}

	images := make([]string, 0, len(d.Spec.Template.Spec.Containers))
	for _, c := range d.Spec.Template.Spec.Containers {
		images = append(images, c.Image)
	}

	return domain.ResourceSummary{
		Ref: domain.ResourceRef{
			Kind:      domain.KindDeployment,
			Namespace: d.Namespace,
			Name:      d.Name,
		},
		UID:         string(d.UID),
		Status:      status,
		StatusTone:  tone,
		Ready:       fmt.Sprintf("%d/%d", ready, desired),
		Images:      images,
		Labels:      copyMap(d.Labels),
		Annotations: copyMap(d.Annotations),
		CreatedAt:   d.CreationTimestamp.Time,
	}
}

func summarizePod(p *corev1.Pod) domain.ResourceSummary {
	total := len(p.Spec.Containers)
	ready := 0
	var restarts int32
	status := string(p.Status.Phase)
	tone := "muted"

	if p.DeletionTimestamp != nil {
		status = "Terminating"
		tone = "warn"
	} else {
		switch p.Status.Phase {
		case corev1.PodRunning:
			tone = "ok"
		case corev1.PodSucceeded:
			tone = "muted"
		case corev1.PodPending:
			tone = "warn"
		case corev1.PodFailed:
			tone = "error"
		}
	}

	for _, cs := range p.Status.ContainerStatuses {
		if cs.Ready {
			ready++
		}
		restarts += cs.RestartCount
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			status = cs.State.Waiting.Reason
			tone = "error"
			if status == "ContainerCreating" || status == "PodInitializing" {
				tone = "warn"
			}
		} else if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" && p.Status.Phase != corev1.PodSucceeded {
			status = cs.State.Terminated.Reason
			if cs.State.Terminated.ExitCode != 0 {
				tone = "error"
			}
		}
	}
	if p.Status.Phase == corev1.PodRunning && ready < total && tone == "ok" {
		tone = "warn"
	}

	images := make([]string, 0, len(p.Spec.Containers))
	for _, c := range p.Spec.Containers {
		images = append(images, c.Image)
	}

	return domain.ResourceSummary{
		Ref: domain.ResourceRef{
			Kind:      domain.KindPod,
			Namespace: p.Namespace,
			Name:      p.Name,
		},
		UID:         string(p.UID),
		Status:      status,
		StatusTone:  tone,
		Ready:       fmt.Sprintf("%d/%d", ready, total),
		Restarts:    restarts,
		NodeName:    p.Spec.NodeName,
		PodIP:       p.Status.PodIP,
		Images:      images,
		Labels:      copyMap(p.Labels),
		Annotations: copyMap(p.Annotations),
		CreatedAt:   p.CreationTimestamp.Time,
	}
}

// inferOwningDeployment resolves a pod's parent Deployment without requiring ReplicaSet RBAC.
func inferOwningDeployment(p *corev1.Pod, deployments []appsv1.Deployment) *domain.ResourceRef {
	if len(deployments) == 0 {
		return nil
	}
	ptrs := make([]*appsv1.Deployment, len(deployments))
	for i := range deployments {
		ptrs[i] = &deployments[i]
	}
	return inferOwningDeploymentPtrs(p, ptrs)
}

func inferOwningDeploymentPtrs(p *corev1.Pod, deployments []*appsv1.Deployment) *domain.ResourceRef {
	var rsName string
	for _, owner := range p.OwnerReferences {
		if owner.Kind == "ReplicaSet" {
			rsName = owner.Name
			break
		}
	}
	if rsName == "" || len(deployments) == 0 {
		return nil
	}

	podLabels := labels.Set(p.Labels)
	for _, d := range deployments {
		if d.Namespace != p.Namespace {
			continue
		}
		if !strings.HasPrefix(rsName, d.Name+"-") {
			continue
		}
		if d.Spec.Selector != nil {
			sel, err := metav1.LabelSelectorAsSelector(d.Spec.Selector)
			if err == nil && !sel.Matches(podLabels) {
				continue
			}
		}
		return &domain.ResourceRef{
			Kind:      domain.KindDeployment,
			Namespace: d.Namespace,
			Name:      d.Name,
		}
	}
	return nil
}

func containerStateString(st corev1.ContainerState) string {
	switch {
	case st.Running != nil:
		return "Running"
	case st.Waiting != nil:
		if st.Waiting.Reason != "" {
			return "Waiting (" + st.Waiting.Reason + ")"
		}
		return "Waiting"
	case st.Terminated != nil:
		if st.Terminated.Reason != "" {
			return "Terminated (" + st.Terminated.Reason + ")"
		}
		return "Terminated"
	default:
		return "Unknown"
	}
}

func sortSummaries(items []domain.ResourceSummary) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Ref.Namespace != items[j].Ref.Namespace {
			return items[i].Ref.Namespace < items[j].Ref.Namespace
		}
		return items[i].Ref.Name < items[j].Ref.Name
	})
}

func copyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func valueOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}
