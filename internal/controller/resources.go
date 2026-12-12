package controller

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1ac "sigs.k8s.io/gateway-api/applyconfiguration/apis/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// Fixed limits for every preview. They can become configurable later.
var (
	quotaHard = corev1.ResourceList{
		corev1.ResourceRequestsCPU:    resource.MustParse("2"),
		corev1.ResourceRequestsMemory: resource.MustParse("4Gi"),
		corev1.ResourceLimitsCPU:      resource.MustParse("4"),
		corev1.ResourceLimitsMemory:   resource.MustParse("8Gi"),
		corev1.ResourcePods:           resource.MustParse("20"),
	}
	containerRequests = corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("100m"),
		corev1.ResourceMemory: resource.MustParse("128Mi"),
	}
	containerLimits = corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("500m"),
		corev1.ResourceMemory: resource.MustParse("512Mi"),
	}
)

// podSecurityLabels make the API server enforce the "restricted" Pod Security Standard.
const podSecurityLevel = "restricted"

var podSecurityLabels = map[string]string{
	"pod-security.kubernetes.io/enforce": podSecurityLevel,
	"pod-security.kubernetes.io/warn":    podSecurityLevel,
	"pod-security.kubernetes.io/audit":   podSecurityLevel,
}

// desiredNamespace returns the preview namespace.
func desiredNamespace(pe *appsv1beta1.PreviewEnv) *corev1ac.NamespaceApplyConfiguration {
	return corev1ac.Namespace(NamespaceName(pe)).
		WithLabels(ownerLabels(pe)).
		WithLabels(podSecurityLabels).
		WithLabels(map[string]string{LabelPreview: "true"}).
		WithAnnotations(ownerAnnotations(pe))
}

// desiredResourceQuota caps what the preview namespace can use in total.
func desiredResourceQuota(pe *appsv1beta1.PreviewEnv) *corev1ac.ResourceQuotaApplyConfiguration {
	return corev1ac.ResourceQuota(quotaName, NamespaceName(pe)).
		WithLabels(ownerLabels(pe)).
		WithAnnotations(ownerAnnotations(pe)).
		WithSpec(corev1ac.ResourceQuotaSpec().WithHard(quotaHard))
}

// desiredNetworkPolicy allows ingress only from the preview's own namespace, from the
// Gateway's namespace and from the extra namespaces the operator was configured with
// (--allowed-ingress-namespaces), for Gateways whose proxies run elsewhere. Egress is
// not restricted.
func desiredNetworkPolicy(pe *appsv1beta1.PreviewEnv, extra []string) *networkingv1ac.NetworkPolicyApplyConfiguration {
	namespaces := make([]string, 0, 1+len(extra))
	if gw := pe.Spec.Routing.GatewayRef; gw != nil && gw.Namespace != "" {
		namespaces = append(namespaces, gw.Namespace)
	}
	for _, ns := range extra {
		if !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
	}
	rules := make([]*networkingv1ac.NetworkPolicyIngressRuleApplyConfiguration, 0, 1+len(namespaces))
	rules = append(rules, networkingv1ac.NetworkPolicyIngressRule().WithFrom(
		networkingv1ac.NetworkPolicyPeer().WithPodSelector(metav1ac.LabelSelector())))
	for _, ns := range namespaces {
		rules = append(rules, networkingv1ac.NetworkPolicyIngressRule().WithFrom(
			networkingv1ac.NetworkPolicyPeer().WithNamespaceSelector(
				metav1ac.LabelSelector().WithMatchLabels(map[string]string{
					corev1.LabelMetadataName: ns,
				}))))
	}
	return networkingv1ac.NetworkPolicy(networkPolicyName, NamespaceName(pe)).
		WithLabels(ownerLabels(pe)).
		WithAnnotations(ownerAnnotations(pe)).
		WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector()).
			WithPolicyTypes(networkingv1.PolicyTypeIngress).
			WithIngress(rules...))
}

// desiredDeployment runs the preview image with hardened defaults that pass the
// "restricted" Pod Security Standard. replicas is passed in, because an expired
// preview with action ScaleToZero runs no pods whatever the spec says.
func desiredDeployment(pe *appsv1beta1.PreviewEnv, replicas int32) *appsv1ac.DeploymentApplyConfiguration {
	container := corev1ac.Container().
		WithName(containerName).
		WithImage(pe.Spec.Image).
		WithPorts(corev1ac.ContainerPort().
			WithName(portName).
			WithContainerPort(pe.Spec.Port).
			WithProtocol(corev1.ProtocolTCP)).
		WithResources(corev1ac.ResourceRequirements().
			WithRequests(containerRequests).
			WithLimits(containerLimits)).
		WithReadinessProbe(corev1ac.Probe().
			WithTCPSocket(corev1ac.TCPSocketAction().WithPort(intstr.FromString(portName)))).
		WithSecurityContext(corev1ac.SecurityContext().
			WithAllowPrivilegeEscalation(false).
			WithCapabilities(corev1ac.Capabilities().WithDrop("ALL")))
	for _, e := range pe.Spec.Env {
		container.WithEnv(corev1ac.EnvVar().WithName(e.Name).WithValue(e.Value))
	}
	for _, ref := range pe.Spec.ConfigMapRefs {
		container.WithEnvFrom(corev1ac.EnvFromSource().
			WithConfigMapRef(corev1ac.ConfigMapEnvSource().WithName(ref.Name)))
	}

	return appsv1ac.Deployment(appName, NamespaceName(pe)).
		WithLabels(ownerLabels(pe)).
		WithAnnotations(ownerAnnotations(pe)).
		WithSpec(appsv1ac.DeploymentSpec().
			WithReplicas(replicas).
			WithSelector(metav1ac.LabelSelector().WithMatchLabels(selectorLabels)).
			WithTemplate(corev1ac.PodTemplateSpec().
				WithLabels(selectorLabels).
				WithSpec(corev1ac.PodSpec().
					WithAutomountServiceAccountToken(false).
					WithSecurityContext(corev1ac.PodSecurityContext().
						WithRunAsNonRoot(true).
						WithSeccompProfile(corev1ac.SeccompProfile().
							WithType(corev1.SeccompProfileTypeRuntimeDefault))).
					WithContainers(container))))
}

// desiredService exposes the preview's pods inside the cluster on spec.port.
func desiredService(pe *appsv1beta1.PreviewEnv) *corev1ac.ServiceApplyConfiguration {
	return corev1ac.Service(appName, NamespaceName(pe)).
		WithLabels(ownerLabels(pe)).
		WithAnnotations(ownerAnnotations(pe)).
		WithSpec(corev1ac.ServiceSpec().
			WithType(corev1.ServiceTypeClusterIP).
			WithSelector(selectorLabels).
			WithPorts(corev1ac.ServicePort().
				WithName(portName).
				WithPort(pe.Spec.Port).
				WithTargetPort(intstr.FromString(portName)).
				WithProtocol(corev1.ProtocolTCP)))
}

// desiredHTTPRoute attaches the preview's host to the shared Gateway and sends its
// traffic to the Service. The caller makes sure spec.routing.gatewayRef is set.
func desiredHTTPRoute(pe *appsv1beta1.PreviewEnv) *gatewayv1ac.HTTPRouteApplyConfiguration {
	gw := pe.Spec.Routing.GatewayRef
	parent := gatewayv1ac.ParentReference().
		WithGroup(gatewayv1.GroupName).
		WithKind("Gateway").
		WithName(gatewayv1.ObjectName(gw.Name))
	if gw.Namespace != "" {
		parent.WithNamespace(gatewayv1.Namespace(gw.Namespace))
	}
	return gatewayv1ac.HTTPRoute(appName, NamespaceName(pe)).
		WithLabels(ownerLabels(pe)).
		WithAnnotations(ownerAnnotations(pe)).
		WithSpec(gatewayv1ac.HTTPRouteSpec().
			WithParentRefs(parent).
			WithHostnames(gatewayv1.Hostname(pe.Spec.Routing.Host)).
			WithRules(gatewayv1ac.HTTPRouteRule().
				WithBackendRefs(gatewayv1ac.HTTPBackendRef().
					WithName(appName).
					WithPort(pe.Spec.Port))))
}
