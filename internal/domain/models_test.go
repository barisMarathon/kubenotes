package domain

import (
	"testing"
	"time"
)

func TestLookupKind(t *testing.T) {
	cases := []struct {
		in   string
		want ResourceKind
		ok   bool
	}{
		{"namespaces", KindNamespace, true},
		{"Namespace", KindNamespace, true},
		{"ns", KindNamespace, true},
		{"deployments", KindDeployment, true},
		{"deploy", KindDeployment, true},
		{"pods", KindPod, true},
		{"po", KindPod, true},
		{"secrets", "", false},
	}

	for _, tc := range cases {
		spec, ok := LookupKind(tc.in)
		if ok != tc.ok {
			t.Fatalf("LookupKind(%q) ok = %v, want %v", tc.in, ok, tc.ok)
		}
		if ok && spec.Kind != tc.want {
			t.Fatalf("LookupKind(%q) kind = %q, want %q", tc.in, spec.Kind, tc.want)
		}
	}
}

func TestResourceRefNormalize(t *testing.T) {
	nsRef, err := (ResourceRef{Kind: "ns", Namespace: "ignored", Name: "kube-system"}).Normalize()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if nsRef.Namespace != "" || nsRef.Kind != KindNamespace || nsRef.Key() != "namespaces/_cluster/kube-system" {
		t.Fatalf("unexpected normalized namespace ref: %+v", nsRef)
	}

	if _, err := (ResourceRef{Kind: KindPod, Name: "web-1"}).Normalize(); err == nil {
		t.Fatal("expected error when namespace missing for pod")
	}

	podRef, err := (ResourceRef{Kind: "pod", Namespace: "prod", Name: "web-1"}).Normalize()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if podRef.Key() != "pods/prod/web-1" {
		t.Fatalf("unexpected pod key: %s", podRef.Key())
	}
}

func TestParseTags(t *testing.T) {
	got := ParseTags(" OnCall, memory-leak , oncall, , db ")
	if len(got) != 3 || got[0] != "oncall" || got[1] != "memory-leak" || got[2] != "db" {
		t.Fatalf("unexpected parsed tags: %#v", got)
	}
}

func TestFormatAge(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if got := FormatAge(now.Add(-45*time.Second), now); got != "45s" {
		t.Fatalf("got %q, want 45s", got)
	}
	if got := FormatAge(now.Add(-15*time.Minute), now); got != "15m" {
		t.Fatalf("got %q, want 15m", got)
	}
	if got := FormatAge(now.Add(-5*time.Hour), now); got != "5h" {
		t.Fatalf("got %q, want 5h", got)
	}
	if got := FormatAge(now.Add(-72*time.Hour), now); got != "3d" {
		t.Fatalf("got %q, want 3d", got)
	}
}
