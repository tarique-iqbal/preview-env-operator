package controller

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

func testPreviewEnv() *appsv1beta1.PreviewEnv {
	return &appsv1beta1.PreviewEnv{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "team-a", UID: types.UID("uid-1")},
		Spec: appsv1beta1.PreviewEnvSpec{
			Source:   appsv1beta1.Source{PRNumber: 1},
			Image:    "ghcr.io/example/app:sha-1",
			Replicas: ptr.To[int32](2),
			Port:     8080,
			Routing: appsv1beta1.Routing{
				Host:       "pr-1.preview.example.com",
				GatewayRef: &appsv1beta1.GatewayReference{Name: "preview", Namespace: "gateway-system"},
			},
			Env:           []appsv1beta1.EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2"}},
			ConfigMapRefs: []appsv1beta1.ConfigMapReference{{Name: "settings"}},
		},
	}
}

func TestNamespaceName(t *testing.T) {
	cases := []struct {
		namespace, name string
		want            string // empty: only check validity and the hash suffix
	}{
		{namespace: "team-a", name: "pr-1", want: "preview-team-a-pr-1"},
		{namespace: "team-a", name: "pr.1"},
		{namespace: "team-a", name: strings.Repeat("x", 100)},
		{namespace: strings.Repeat("n", 63), name: strings.Repeat("y", 253)},
	}
	for _, tc := range cases {
		pe := &appsv1beta1.PreviewEnv{ObjectMeta: metav1.ObjectMeta{Namespace: tc.namespace, Name: tc.name}}
		got := NamespaceName(pe)
		if errs := validation.IsDNS1123Label(got); len(errs) > 0 {
			t.Errorf("NamespaceName(%s/%s) = %q is not a DNS label: %v", tc.namespace, tc.name, got, errs)
		}
		if got != NamespaceName(pe) {
			t.Errorf("NamespaceName(%s/%s) is not deterministic", tc.namespace, tc.name)
		}
		if tc.want != "" && got != tc.want {
			t.Errorf("NamespaceName(%s/%s) = %q, want %q", tc.namespace, tc.name, got, tc.want)
		}
		if tc.want == "" && got[len(got)-hashLength-1] != '-' {
			t.Errorf("NamespaceName(%s/%s) = %q has no hash suffix", tc.namespace, tc.name, got)
		}
	}

	// "pr.1" and "pr-1" must not share a namespace.
	a := &appsv1beta1.PreviewEnv{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "pr.1"}}
	b := &appsv1beta1.PreviewEnv{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "pr-1"}}
	if NamespaceName(a) == NamespaceName(b) {
		t.Errorf("pr.1 and pr-1 map to the same namespace %q", NamespaceName(a))
	}
}

func TestOwnerRequest(t *testing.T) {
	pe := testPreviewEnv()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Labels: ownerLabels(pe), Annotations: ownerAnnotations(pe),
	}}
	got := ownerRequest(context.Background(), ns)
	if len(got) != 1 || got[0].Namespace != "team-a" || got[0].Name != "pr-1" {
		t.Errorf("ownerRequest = %v, want team-a/pr-1", got)
	}
	if !isOwnedBy(ns, pe) {
		t.Error("isOwnedBy = false for the owner")
	}

	other := testPreviewEnv()
	other.UID = "uid-2"
	if isOwnedBy(ns, other) {
		t.Error("isOwnedBy = true for a PreviewEnv with another UID")
	}

	unmanaged := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Annotations: ownerAnnotations(pe)}}
	if got := ownerRequest(context.Background(), unmanaged); got != nil {
		t.Errorf("ownerRequest(unmanaged) = %v, want nil", got)
	}
	broken := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Labels: ownerLabels(pe), Annotations: map[string]string{AnnotationOwner: "no-slash"},
	}}
	if got := ownerRequest(context.Background(), broken); got != nil {
		t.Errorf("ownerRequest(broken annotation) = %v, want nil", got)
	}
}

func TestDesiredNamespace(t *testing.T) {
	ns := desiredNamespace(testPreviewEnv())
	want := map[string]string{
		LabelManagedBy:                       ManagedByValue,
		LabelOwnerUID:                        "uid-1",
		LabelPreview:                         "true",
		"pod-security.kubernetes.io/enforce": "restricted",
	}
	for k, v := range want {
		if ns.Labels[k] != v {
			t.Errorf("label %s = %q, want %q", k, ns.Labels[k], v)
		}
	}
	if ns.Annotations[AnnotationOwner] != "team-a/pr-1" {
		t.Errorf("owner annotation = %q", ns.Annotations[AnnotationOwner])
	}
}

func TestDesiredDeployment(t *testing.T) {
	pe := testPreviewEnv()
	dep := desiredDeployment(pe, 2)

	if *dep.Namespace != "preview-team-a-pr-1" || dep.Labels[LabelOwnerUID] != "uid-1" {
		t.Errorf("namespace or owner label wrong: %s %v", *dep.Namespace, dep.Labels)
	}
	if *dep.Spec.Replicas != 2 {
		t.Errorf("replicas = %d, want 2", *dep.Spec.Replicas)
	}
	if got := desiredDeployment(pe, 0); *got.Spec.Replicas != 0 {
		t.Errorf("replicas override = %d, want 0", *got.Spec.Replicas)
	}

	pod := dep.Spec.Template.Spec
	if !*pod.SecurityContext.RunAsNonRoot || *pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Error("pod security context is not restricted")
	}
	if *pod.AutomountServiceAccountToken {
		t.Error("service account token is mounted")
	}

	c := pod.Containers[0]
	if *c.Image != pe.Spec.Image || *c.Ports[0].ContainerPort != 8080 {
		t.Errorf("image or port wrong: %s %d", *c.Image, *c.Ports[0].ContainerPort)
	}
	if *c.SecurityContext.AllowPrivilegeEscalation || c.SecurityContext.Capabilities.Drop[0] != "ALL" {
		t.Error("container security context is not restricted")
	}
	if c.Resources.Requests.Cpu().IsZero() || c.Resources.Limits.Memory().IsZero() {
		t.Error("container has no resources; the quota would reject its pods")
	}
	if len(c.Env) != 2 || *c.Env[0].Name != "A" || *c.Env[1].Value != "2" {
		t.Errorf("env = %v", c.Env)
	}
	if len(c.EnvFrom) != 1 || *c.EnvFrom[0].ConfigMapRef.Name != "settings" {
		t.Errorf("envFrom = %v", c.EnvFrom)
	}
	if c.ReadinessProbe.TCPSocket == nil {
		t.Error("no readiness probe")
	}
}

func TestDesiredService(t *testing.T) {
	svc := desiredService(testPreviewEnv())
	p := svc.Spec.Ports[0]
	if *p.Port != 8080 || p.TargetPort.StrVal != portName {
		t.Errorf("port = %d -> %v", *p.Port, p.TargetPort)
	}
	if svc.Spec.Selector["app.kubernetes.io/name"] != "preview-app" {
		t.Errorf("selector = %v", svc.Spec.Selector)
	}
}

func TestDesiredNetworkPolicy(t *testing.T) {
	pe := testPreviewEnv()
	np := desiredNetworkPolicy(pe, nil)
	if len(np.Spec.Ingress) != 2 {
		t.Fatalf("ingress rules = %d, want 2 (own namespace, gateway namespace)", len(np.Spec.Ingress))
	}
	gw := np.Spec.Ingress[1].From[0].NamespaceSelector.MatchLabels[corev1.LabelMetadataName]
	if gw != "gateway-system" {
		t.Errorf("gateway namespace = %q", gw)
	}

	// Extra namespaces get a rule each; the Gateway's namespace is not repeated.
	np = desiredNetworkPolicy(pe, []string{"envoy-gateway-system", "gateway-system", "monitoring"})
	namespaces := make([]string, 0, len(np.Spec.Ingress)-1)
	for _, rule := range np.Spec.Ingress[1:] {
		namespaces = append(namespaces, rule.From[0].NamespaceSelector.MatchLabels[corev1.LabelMetadataName])
	}
	if !slices.Equal(namespaces, []string{"gateway-system", "envoy-gateway-system", "monitoring"}) {
		t.Errorf("allowed namespaces = %v", namespaces)
	}

	pe.Spec.Routing.GatewayRef = nil
	if got := desiredNetworkPolicy(pe, nil); len(got.Spec.Ingress) != 1 {
		t.Errorf("ingress rules without gateway = %d, want 1", len(got.Spec.Ingress))
	}
}

func TestDesiredResourceQuota(t *testing.T) {
	q := desiredResourceQuota(testPreviewEnv())
	if q.Spec.Hard.Pods().Value() != 20 {
		t.Errorf("pods = %v", q.Spec.Hard.Pods())
	}
}

func TestDesiredHTTPRoute(t *testing.T) {
	pe := testPreviewEnv()
	route := desiredHTTPRoute(pe)
	if *route.Namespace != "preview-team-a-pr-1" || route.Labels[LabelOwnerUID] != "uid-1" {
		t.Errorf("namespace or owner label wrong: %s %v", *route.Namespace, route.Labels)
	}
	if len(route.Spec.Hostnames) != 1 || route.Spec.Hostnames[0] != "pr-1.preview.example.com" {
		t.Errorf("hostnames = %v", route.Spec.Hostnames)
	}
	parent := route.Spec.ParentRefs[0]
	if *parent.Group != gatewayv1.GroupName || *parent.Kind != "Gateway" ||
		*parent.Name != "preview" || *parent.Namespace != "gateway-system" {
		t.Errorf("parentRef = %+v", parent)
	}
	backend := route.Spec.Rules[0].BackendRefs[0]
	if *backend.Name != appName || *backend.Port != 8080 {
		t.Errorf("backendRef = %s:%d", *backend.Name, *backend.Port)
	}

	pe.Spec.Routing.GatewayRef.Namespace = ""
	if got := desiredHTTPRoute(pe).Spec.ParentRefs[0]; got.Namespace != nil {
		t.Errorf("parentRef namespace = %s, want unset", *got.Namespace)
	}
}
