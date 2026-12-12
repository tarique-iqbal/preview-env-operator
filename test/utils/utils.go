package utils

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" // nolint:revive,staticcheck
	"sigs.k8s.io/yaml"
)

const (
	certmanagerVersion = "v1.21.1"
	certmanagerURLTmpl = "https://github.com/cert-manager/cert-manager/releases/download/%s/cert-manager.yaml"

	// gatewayAPIVersion must match sigs.k8s.io/gateway-api in go.mod.
	gatewayAPIVersion  = "v1.6.3"
	gatewayAPIURLTmpl  = "https://github.com/kubernetes-sigs/gateway-api/releases/download/%s/standard-install.yaml"
	gatewayAPIRouteCRD = "httproutes.gateway.networking.k8s.io"

	// envoyGatewayVersion is built against Gateway API v1.6.x, like the operator.
	envoyGatewayVersion = "v1.10.1"
	envoyGatewayURLTmpl = "https://github.com/envoyproxy/gateway/releases/download/%s/install.yaml"
	// EnvoyGatewayNamespace is where Envoy Gateway runs its controller and its proxies.
	EnvoyGatewayNamespace = "envoy-gateway-system"

	defaultKindBinary  = "kind"
	defaultKindCluster = "kind"
)

func warnError(err error) {
	_, _ = fmt.Fprintf(GinkgoWriter, "warning: %v\n", err)
}

// Run executes the provided command within this context
func Run(cmd *exec.Cmd) (string, error) {
	dir, _ := GetProjectDir()
	cmd.Dir = dir

	if err := os.Chdir(cmd.Dir); err != nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "chdir dir: %q\n", err)
	}

	cmd.Env = append(os.Environ(), "GO111MODULE=on")
	command := strings.Join(cmd.Args, " ")
	_, _ = fmt.Fprintf(GinkgoWriter, "running: %q\n", command)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("%q failed with error %q: %w", command, string(output), err)
	}

	return string(output), nil
}

// UninstallCertManager uninstalls the cert manager
func UninstallCertManager() {
	url := fmt.Sprintf(certmanagerURLTmpl, certmanagerVersion)
	cmd := exec.Command("kubectl", "delete", "-f", url)
	if _, err := Run(cmd); err != nil {
		warnError(err)
	}

	// Delete leftover leases in kube-system (not cleaned by default)
	kubeSystemLeases := []string{
		"cert-manager-cainjector-leader-election",
		"cert-manager-controller",
	}
	for _, lease := range kubeSystemLeases {
		cmd = exec.Command("kubectl", "delete", "lease", lease,
			"-n", "kube-system", "--ignore-not-found", "--force", "--grace-period=0")
		if _, err := Run(cmd); err != nil {
			warnError(err)
		}
	}
}

// InstallCertManager installs the cert manager bundle.
func InstallCertManager() error {
	url := fmt.Sprintf(certmanagerURLTmpl, certmanagerVersion)
	cmd := exec.Command("kubectl", "apply", "-f", url)
	if _, err := Run(cmd); err != nil {
		return err
	}
	// Wait for cert-manager-webhook to be ready, which can take time if cert-manager
	// was re-installed after uninstalling on a cluster.
	cmd = exec.Command("kubectl", "wait", "deployment.apps/cert-manager-webhook",
		"--for", "condition=Available",
		"--namespace", "cert-manager",
		"--timeout", "5m",
	)

	_, err := Run(cmd)
	return err
}

// InstallGatewayAPICRDs installs the standard-channel Gateway API CRDs. The operator
// refuses to start without them.
func InstallGatewayAPICRDs() error {
	url := fmt.Sprintf(gatewayAPIURLTmpl, gatewayAPIVersion)
	// Server-side apply: the CRDs are too large for the last-applied annotation.
	cmd := exec.Command("kubectl", "apply", "--server-side", "-f", url)
	if _, err := Run(cmd); err != nil {
		return err
	}
	cmd = exec.Command("kubectl", "wait", "crd/"+gatewayAPIRouteCRD,
		"--for", "condition=Established", "--timeout", "1m")
	_, err := Run(cmd)
	return err
}

// UninstallGatewayAPICRDs removes the Gateway API CRDs.
func UninstallGatewayAPICRDs() {
	url := fmt.Sprintf(gatewayAPIURLTmpl, gatewayAPIVersion)
	cmd := exec.Command("kubectl", "delete", "--ignore-not-found", "-f", url)
	if _, err := Run(cmd); err != nil {
		warnError(err)
	}
}

// IsGatewayAPICRDsInstalled reports whether the HTTPRoute CRD exists.
func IsGatewayAPICRDsInstalled() bool {
	cmd := exec.Command("kubectl", "get", "crd", gatewayAPIRouteCRD)
	_, err := Run(cmd)
	return err == nil
}

// InstallEnvoyGateway installs the Envoy Gateway controller, which serves the e2e
// Gateway. Its install manifest also bundles experimental-channel Gateway API CRDs; they
// are left out, so the standard-channel CRDs from InstallGatewayAPICRDs stay in place,
// as the operator's README tells users to install them.
func InstallEnvoyGateway() error {
	manifest, err := envoyGatewayManifest()
	if err != nil {
		return err
	}
	cmd := exec.Command("kubectl", "apply", "--server-side", "-f", manifest)
	if _, err := Run(cmd); err != nil {
		return err
	}
	cmd = exec.Command("kubectl", "wait", "deployment/envoy-gateway",
		"--for", "condition=Available", "--namespace", EnvoyGatewayNamespace, "--timeout", "5m")
	_, err = Run(cmd)
	return err
}

// UninstallEnvoyGateway removes what InstallEnvoyGateway installed.
func UninstallEnvoyGateway() {
	manifest, err := envoyGatewayManifest()
	if err != nil {
		warnError(err)
		return
	}
	cmd := exec.Command("kubectl", "delete", "--ignore-not-found", "-f", manifest)
	if _, err := Run(cmd); err != nil {
		warnError(err)
	}
}

// IsEnvoyGatewayInstalled reports whether the Envoy Gateway controller is deployed.
func IsEnvoyGatewayInstalled() bool {
	cmd := exec.Command("kubectl", "get", "deployment", "envoy-gateway", "-n", EnvoyGatewayNamespace)
	_, err := Run(cmd)
	return err == nil
}

// envoyGatewayManifest downloads the Envoy Gateway install manifest once and writes a
// copy without the Gateway API CRDs and their safe-upgrades policy.
func envoyGatewayManifest() (string, error) {
	path := filepath.Join(os.TempDir(), "envoy-gateway-"+envoyGatewayVersion+".yaml")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}

	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(fmt.Sprintf(envoyGatewayURLTmpl, envoyGatewayVersion))
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading Envoy Gateway %s: %s", envoyGatewayVersion, resp.Status)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	var kept []string
	for doc := range strings.SplitSeq(string(raw), "\n---\n") {
		var meta struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
			return "", fmt.Errorf("parsing Envoy Gateway manifest: %w", err)
		}
		if meta.Kind == "" {
			continue
		}
		gatewayAPI := strings.HasSuffix(meta.Metadata.Name, ".gateway.networking.k8s.io")
		if gatewayAPI && (meta.Kind == "CustomResourceDefinition" ||
			strings.HasPrefix(meta.Kind, "ValidatingAdmissionPolicy")) {
			continue
		}
		kept = append(kept, doc)
	}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n---\n")), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// IsCertManagerCRDsInstalled checks if any Cert Manager CRDs are installed
// by verifying the existence of key CRDs related to Cert Manager.
func IsCertManagerCRDsInstalled() bool {
	// List of common Cert Manager CRDs
	certManagerCRDs := []string{
		"certificates.cert-manager.io",
		"issuers.cert-manager.io",
		"clusterissuers.cert-manager.io",
		"certificaterequests.cert-manager.io",
		"orders.acme.cert-manager.io",
		"challenges.acme.cert-manager.io",
	}

	// Execute the kubectl command to get all CRDs
	cmd := exec.Command("kubectl", "get", "crds")
	output, err := Run(cmd)
	if err != nil {
		return false
	}

	// Check if any of the Cert Manager CRDs are present
	crdList := GetNonEmptyLines(output)
	for _, crd := range certManagerCRDs {
		for _, line := range crdList {
			if strings.Contains(line, crd) {
				return true
			}
		}
	}

	return false
}

// LoadImageToKindClusterWithName loads a local docker image to the kind cluster
func LoadImageToKindClusterWithName(name string) error {
	cluster := defaultKindCluster
	if v, ok := os.LookupEnv("KIND_CLUSTER"); ok {
		cluster = v
	}
	kindOptions := []string{"load", "docker-image", name, "--name", cluster}
	kindBinary := defaultKindBinary
	if v, ok := os.LookupEnv("KIND"); ok {
		kindBinary = v
	}
	cmd := exec.Command(kindBinary, kindOptions...)
	_, err := Run(cmd)
	return err
}

// GetNonEmptyLines converts given command output string into individual objects
// according to line breakers, and ignores the empty elements in it.
func GetNonEmptyLines(output string) []string {
	var res []string
	elements := strings.SplitSeq(output, "\n")
	for element := range elements {
		if element != "" {
			res = append(res, element)
		}
	}

	return res
}

// GetProjectDir will return the directory where the project is
func GetProjectDir() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return wd, fmt.Errorf("failed to get current working directory: %w", err)
	}
	wd = strings.ReplaceAll(wd, "/test/e2e", "")
	return wd, nil
}

// UncommentCode searches for target in the file and remove the comment prefix
// of the target content. The target content may span multiple lines.
func UncommentCode(filename, target, prefix string) error {
	// false positive
	// nolint:gosec
	content, err := os.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("failed to read file %q: %w", filename, err)
	}
	strContent := string(content)

	idx := strings.Index(strContent, target)
	if idx < 0 {
		return fmt.Errorf("unable to find the code %q to be uncommented", target)
	}

	out := new(bytes.Buffer)
	_, err = out.Write(content[:idx])
	if err != nil {
		return fmt.Errorf("failed to write to output: %w", err)
	}

	scanner := bufio.NewScanner(bytes.NewBufferString(target))
	if !scanner.Scan() {
		return nil
	}
	for {
		if _, err = out.WriteString(strings.TrimPrefix(scanner.Text(), prefix)); err != nil {
			return fmt.Errorf("failed to write to output: %w", err)
		}
		// Avoid writing a newline in case the previous line was the last in target.
		if !scanner.Scan() {
			break
		}
		if _, err = out.WriteString("\n"); err != nil {
			return fmt.Errorf("failed to write to output: %w", err)
		}
	}

	if _, err = out.Write(content[idx+len(target):]); err != nil {
		return fmt.Errorf("failed to write to output: %w", err)
	}

	// false positive
	// nolint:gosec
	if err = os.WriteFile(filename, out.Bytes(), 0644); err != nil {
		return fmt.Errorf("failed to write file %q: %w", filename, err)
	}

	return nil
}
