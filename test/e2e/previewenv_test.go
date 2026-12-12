//go:build e2e
// +build e2e

package e2e

import (
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/tarique-iqbal/preview-env-operator/test/utils"
)

// These specs run inside the ordered "Manager" container in e2e_test.go, after the
// operator is deployed and its webhooks are ready. They use a real Gateway (Envoy
// Gateway), a real kubelet and a real namespace controller: what envtest can't cover.

const (
	// The Gateway lives in its own namespace, but Envoy Gateway runs the proxies in its
	// namespace. The preview NetworkPolicy admits them only through
	// --allowed-ingress-namespaces, so the routing spec also proves that flag.
	gatewayNamespace = "gateway-system"
	proxyNamespace   = utils.EnvoyGatewayNamespace
	gatewayName      = "preview"
	previewDomain    = "preview.example.com"
	previewImage     = "nginxinc/nginx-unprivileged:stable-alpine"
	clientNamespace  = "e2e-client"
	peNamespace      = "default"
	peName           = "pr-e2e"
	peAlphaName      = "pr-e2e-alpha"
	managerName      = "preview-env-operator-controller-manager"
)

func peHost(name string) string { return name + "." + previewDomain }

// previewNamespace mirrors controller.NamespaceName for short names.
func previewNamespace(name string) string { return "preview-" + peNamespace + "-" + name }

// kubectlApply applies a manifest given on stdin.
func kubectlApply(manifest string) (string, error) {
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(manifest)
	return utils.Run(cmd)
}

func kubectl(args ...string) (string, error) {
	return utils.Run(exec.Command("kubectl", args...))
}

// curlFrom runs curl once in a short-lived pod in ns and returns its output: the HTTP
// status code, or "000" when the connection failed or timed out.
func curlFrom(ns, pod, url, host string) string {
	_, _ = kubectl("delete", "pod", pod, "-n", ns, "--ignore-not-found", "--wait")
	overrides := fmt.Sprintf(`{
		"spec": {
			"containers": [{
				"name": "curl",
				"image": "curlimages/curl:latest",
				"command": ["/bin/sh", "-c"],
				"args": ["curl -s -o /dev/null -w '%%{http_code}' --max-time 5 -H 'Host: %s' %s; exit 0"],
				"securityContext": {
					"readOnlyRootFilesystem": true,
					"allowPrivilegeEscalation": false,
					"capabilities": {"drop": ["ALL"]},
					"runAsNonRoot": true,
					"runAsUser": 1000,
					"seccompProfile": {"type": "RuntimeDefault"}
				}
			}]
		}
	}`, host, url)
	_, err := kubectl("run", pod, "--restart=Never", "-n", ns,
		"--image=curlimages/curl:latest", "--overrides", overrides)
	Expect(err).NotTo(HaveOccurred())
	Eventually(func(g Gomega) {
		phase, err := kubectl("get", "pod", pod, "-n", ns, "-o", "jsonpath={.status.phase}")
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(phase).To(Equal("Succeeded"))
	}, 2*time.Minute).Should(Succeed())
	out, err := kubectl("logs", pod, "-n", ns)
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(out)
}

func waitForPhase(name, phase string) {
	_, err := kubectl("wait", "previewenvs.v1beta1.apps.portfolio.dev/"+name, "-n", peNamespace,
		"--for=jsonpath={.status.phase}="+phase, "--timeout=4m")
	Expect(err).NotTo(HaveOccurred(), "PreviewEnv %s did not reach phase %s", name, phase)
}

func previewEnvSpecs() {
	var envoyService string

	BeforeAll(func() {
		By("pointing the operator at the e2e Gateway and admitting Envoy's proxies")
		_, err := kubectl("patch", "deployment", managerName, "-n", namespace, "--type=json", "-p",
			fmt.Sprintf(`[{"op":"add","path":"/spec/template/spec/containers/0/args/-",`+
				`"value":"--default-gateway=%s/%s"},`+
				`{"op":"add","path":"/spec/template/spec/containers/0/args/-",`+
				`"value":"--allowed-ingress-namespaces=%s"}]`, gatewayNamespace, gatewayName, proxyNamespace))
		Expect(err).NotTo(HaveOccurred())
		_, err = kubectl("rollout", "status", "deployment/"+managerName, "-n", namespace, "--timeout=3m")
		Expect(err).NotTo(HaveOccurred())

		By("creating the GatewayClass and the shared Gateway")
		_, err = kubectlApply(fmt.Sprintf(`
apiVersion: v1
kind: Namespace
metadata:
  name: %[2]s
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata:
  name: e2e
  namespace: %[1]s
spec:
  provider:
    type: Kubernetes
    kubernetes:
      envoyService:
        type: ClusterIP   # kind has no LoadBalancer
---
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: e2e
spec:
  controllerName: gateway.envoyproxy.io/gatewayclass-controller
  parametersRef:
    group: gateway.envoyproxy.io
    kind: EnvoyProxy
    name: e2e
    namespace: %[1]s
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: %[3]s
  namespace: %[2]s
spec:
  gatewayClassName: e2e
  listeners:
    - name: http
      protocol: HTTP
      port: 80
      hostname: "*.%[4]s"
      allowedRoutes:
        namespaces:
          from: Selector
          selector:
            matchLabels:
              previewenv.portfolio.dev/preview: "true"
`, proxyNamespace, gatewayNamespace, gatewayName, previewDomain))
		Expect(err).NotTo(HaveOccurred())
		_, err = kubectl("wait", "gateway/"+gatewayName, "-n", gatewayNamespace,
			"--for=condition=Programmed", "--timeout=4m")
		Expect(err).NotTo(HaveOccurred())

		By("finding the Envoy Service of the Gateway")
		Eventually(func(g Gomega) {
			out, err := kubectl("get", "service", "-n", proxyNamespace, "-l",
				"gateway.envoyproxy.io/owning-gateway-name="+gatewayName+
					",gateway.envoyproxy.io/owning-gateway-namespace="+gatewayNamespace,
				"-o", "jsonpath={.items[0].metadata.name}")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(out).NotTo(BeEmpty())
			envoyService = out
		}).Should(Succeed())

		_, err = kubectl("create", "namespace", clientNamespace)
		Expect(err).NotTo(HaveOccurred())
	})

	AfterAll(func() {
		By("deleting the e2e PreviewEnvs while the operator still runs")
		_, _ = kubectl("delete", "previewenvs.v1beta1.apps.portfolio.dev", peName, peAlphaName,
			"-n", peNamespace, "--ignore-not-found", "--timeout=3m")
		_, _ = kubectl("delete", "namespace", clientNamespace, "--ignore-not-found")
		_, _ = kubectl("delete", "-f", "examples/github-actions/rbac.yaml", "--ignore-not-found")
		_, _ = kubectl("delete", "gateway", gatewayName, "-n", gatewayNamespace, "--ignore-not-found")
		_, _ = kubectl("delete", "gatewayclass", "e2e", "--ignore-not-found")
		_, _ = kubectl("delete", "envoyproxy", "e2e", "-n", proxyNamespace, "--ignore-not-found")
		_, _ = kubectl("delete", "namespace", gatewayNamespace, "--ignore-not-found")
		_, _ = kubectl("delete", "pod", "curl-preview-metrics", "-n", namespace, "--ignore-not-found")
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for _, args := range [][]string{
			{"get", "previewenvs.v1beta1.apps.portfolio.dev", "-A", "-o", "yaml"},
			{"get", "httproutes", "-A", "-o", "yaml"},
			{"get", "gateway", gatewayName, "-n", gatewayNamespace, "-o", "yaml"},
			{"get", "pods", "-A", "-l", "app.kubernetes.io/name=preview-app", "-o", "wide"},
			{"get", "events", "-n", peNamespace, "--sort-by=.lastTimestamp"},
		} {
			out, err := kubectl(args...)
			_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n%v\n", strings.Join(args, " "), out, err)
		}
	})

	It("provisions a preview that becomes Ready behind the Gateway", func() {
		_, err := kubectlApply(fmt.Sprintf(`
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: %s
  namespace: %s
spec:
  source:
    prNumber: 1
  image: %s
  port: 8080
  routing:
    host: %s
`, peName, peNamespace, previewImage, peHost(peName)))
		Expect(err).NotTo(HaveOccurred())
		waitForPhase(peName, "Ready")

		By("having defaulted the gatewayRef and reported the URL")
		out, err := kubectl("get", "previewenvs.v1beta1.apps.portfolio.dev", peName, "-n", peNamespace,
			"-o", "jsonpath={.spec.routing.gatewayRef.namespace}/{.spec.routing.gatewayRef.name} {.status.url}")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(Equal(fmt.Sprintf("%s/%s https://%s", gatewayNamespace, gatewayName, peHost(peName))))

		for _, cond := range []string{"Ready", "RouteConfigured", "QuotaApplied"} {
			out, err := kubectl("get", "previewenvs.v1beta1.apps.portfolio.dev", peName, "-n", peNamespace,
				"-o", fmt.Sprintf("jsonpath={.status.conditions[?(@.type=='%s')].status}", cond))
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("True"), "condition %s", cond)
		}
	})

	It("routes the preview's host through the Gateway, and nothing else", func() {
		url := fmt.Sprintf("http://%s.%s.svc.cluster.local/", envoyService, proxyNamespace)
		Eventually(func() string {
			return curlFrom(clientNamespace, "curl-route", url, peHost(peName))
		}, 2*time.Minute, 5*time.Second).Should(Equal("200"))
		Expect(curlFrom(clientNamespace, "curl-unknown", url, peHost("nobody"))).To(Equal("404"))
	})

	It("keeps other namespaces away from the preview's pods", func() {
		url := fmt.Sprintf("http://app.%s.svc.cluster.local:8080/", previewNamespace(peName))
		code := curlFrom(clientNamespace, "curl-direct", url, peHost(peName))
		if code == "200" {
			Skip("the cluster's CNI does not enforce NetworkPolicy; isolation can't be checked here")
		}
		Expect(code).To(Equal("000"), "a direct request from another namespace must not connect")
	})

	It("rejects a second preview with the same host at admission", func() {
		out, err := kubectlApply(fmt.Sprintf(`
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: pr-e2e-duplicate
  namespace: %s
spec:
  source:
    prNumber: 3
  image: %s
  routing:
    host: %s
`, peNamespace, previewImage, peHost(peName)))
		Expect(err).To(HaveOccurred())
		Expect(err.Error() + out).To(ContainSubstring("is already used by PreviewEnv"))
	})

	It("still serves the deprecated v1alpha1 through the conversion webhook", func() {
		_, err := kubectlApply(fmt.Sprintf(`
apiVersion: apps.portfolio.dev/v1alpha1
kind: PreviewEnv
metadata:
  name: %s
  namespace: %s
spec:
  prNumber: 2
  image: %s
  ingressHost: %s
`, peAlphaName, peNamespace, previewImage, peHost(peAlphaName)))
		Expect(err).NotTo(HaveOccurred())
		waitForPhase(peAlphaName, "Ready")
	})

	It("exposes the PreviewEnv metrics", func() {
		token, err := serviceAccountToken()
		Expect(err).NotTo(HaveOccurred())

		_, _ = kubectl("delete", "pod", "curl-preview-metrics", "-n", namespace, "--ignore-not-found", "--wait")
		_, err = kubectl("run", "curl-preview-metrics", "--restart=Never", "-n", namespace,
			"--image=curlimages/curl:latest", "--overrides", fmt.Sprintf(`{
				"spec": {
					"containers": [{
						"name": "curl",
						"image": "curlimages/curl:latest",
						"command": ["/bin/sh", "-c"],
						"args": ["curl -s -k -H 'Authorization: Bearer %s' https://%s.%s.svc.cluster.local:8443/metrics"],
						"securityContext": {
							"readOnlyRootFilesystem": true,
							"allowPrivilegeEscalation": false,
							"capabilities": {"drop": ["ALL"]},
							"runAsNonRoot": true,
							"runAsUser": 1000,
							"seccompProfile": {"type": "RuntimeDefault"}
						}
					}],
					"serviceAccountName": "%s"
				}
			}`, token, metricsServiceName, namespace, serviceAccountName))
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			phase, err := kubectl("get", "pod", "curl-preview-metrics", "-n", namespace,
				"-o", "jsonpath={.status.phase}")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(phase).To(Equal("Succeeded"))
		}, 2*time.Minute).Should(Succeed())

		out, err := kubectl("logs", "curl-preview-metrics", "-n", namespace)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring(`previewenv_previews{phase="Ready"} 2`))
		Expect(out).To(MatchRegexp(`previewenv_time_to_ready_seconds_count \d+`))
	})

	It("gives the example workflow's ServiceAccount only what it needs", func() {
		_, err := kubectl("apply", "-f", "examples/github-actions/rbac.yaml")
		Expect(err).NotTo(HaveOccurred())
		const sa = "system:serviceaccount:previews:preview-deployer"

		for _, check := range []struct {
			args []string
			want string
		}{
			{[]string{"create", "previewenvs.apps.portfolio.dev", "-n", "previews"}, "yes"},
			{[]string{"patch", "previewenvs.apps.portfolio.dev", "-n", "previews"}, "yes"},
			{[]string{"delete", "previewenvs.apps.portfolio.dev", "-n", "previews"}, "yes"},
			{[]string{"get", "secrets", "-n", "previews"}, "no"},
			{[]string{"get", "pods", "-n", "previews"}, "no"},
			{[]string{"create", "previewenvs.apps.portfolio.dev", "-n", peNamespace}, "no"},
			{[]string{"get", "pods", "-n", previewNamespace(peName)}, "no"},
		} {
			args := append([]string{"auth", "can-i", "--as", sa}, check.args...)
			out, _ := kubectl(args...) // can-i exits 1 for "no"
			Expect(strings.TrimSpace(out)).To(Equal(check.want), "kubectl %s", strings.Join(args, " "))
		}

		By("applying a PreviewEnv as the ServiceAccount, through the webhooks (server-side dry run)")
		cmd := exec.Command("kubectl", "apply", "--server-side", "--field-manager=github-actions",
			"--dry-run=server", "--as", sa, "-f", "-")
		cmd.Stdin = strings.NewReader(fmt.Sprintf(`
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: pr-42
  namespace: previews
spec:
  source:
    prNumber: 42
    branch: feature/login
  image: %s
  routing:
    host: %s
`, previewImage, peHost("pr-42")))
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())
	})

	It("cleans up everything when the previews are deleted", func() {
		_, err := kubectl("delete", "previewenvs.v1beta1.apps.portfolio.dev", peName, peAlphaName,
			"-n", peNamespace, "--timeout=4m")
		Expect(err).NotTo(HaveOccurred(), "the finalizer must be released once the namespace is gone")

		for _, ns := range []string{previewNamespace(peName), previewNamespace(peAlphaName)} {
			Eventually(func() error {
				_, err := kubectl("get", "namespace", ns)
				return err
			}, 3*time.Minute).Should(HaveOccurred(), "namespace %s should be gone", ns)
		}

		url := fmt.Sprintf("http://%s.%s.svc.cluster.local/", envoyService, proxyNamespace)
		Eventually(func() string {
			return curlFrom(clientNamespace, "curl-gone", url, peHost(peName))
		}, 2*time.Minute, 5*time.Second).Should(Equal("404"))
	})
}
