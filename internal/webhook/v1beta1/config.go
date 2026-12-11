package v1beta1

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// Config holds the operator settings the PreviewEnv webhooks enforce. The zero
// value applies no defaults and allows everything.
type Config struct {
	// DefaultGateway is written into spec.routing.gatewayRef when it's unset.
	DefaultGateway *appsv1beta1.GatewayReference

	// AllowedImageRegistries are image prefixes, each ending in "/". When set,
	// spec.image must start with one of them.
	AllowedImageRegistries []string

	// AllowedHostSuffixes are DNS names. When set, spec.routing.host must be a
	// subdomain of one of them.
	AllowedHostSuffixes []string
}

// ParseGatewayRef parses "<namespace>/<name>". An empty string means no default.
func ParseGatewayRef(s string) (*appsv1beta1.GatewayReference, error) {
	if s == "" {
		return nil, nil
	}
	namespace, name, ok := strings.Cut(s, "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf("default gateway %q must have the form <namespace>/<name>", s)
	}
	if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
		return nil, fmt.Errorf("default gateway namespace %q: %s", namespace, strings.Join(errs, "; "))
	}
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return nil, fmt.Errorf("default gateway name %q: %s", name, strings.Join(errs, "; "))
	}
	return &appsv1beta1.GatewayReference{Namespace: namespace, Name: name}, nil
}

// SplitList splits a comma-separated flag value and drops empty entries.
func SplitList(s string) []string {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// Validate checks the config at startup, so mistakes fail fast instead of at admission time.
func (c Config) Validate() error {
	for _, prefix := range c.AllowedImageRegistries {
		if !strings.HasSuffix(prefix, "/") {
			return fmt.Errorf("allowed image registry %q must end with \"/\", "+
				"so it can't match a longer name such as %q", prefix, prefix+"-other/")
		}
	}
	for _, suffix := range c.AllowedHostSuffixes {
		if errs := validation.IsDNS1123Subdomain(suffix); len(errs) > 0 {
			return fmt.Errorf("allowed host suffix %q: %s", suffix, strings.Join(errs, "; "))
		}
	}
	return nil
}

func (c Config) registryAllowed(image string) bool {
	if len(c.AllowedImageRegistries) == 0 {
		return true
	}
	for _, prefix := range c.AllowedImageRegistries {
		if strings.HasPrefix(image, prefix) {
			return true
		}
	}
	return false
}

// hostAllowed reports whether host is a subdomain of an allowed suffix. The match
// is on a "." boundary, and the bare suffix itself is not allowed.
func (c Config) hostAllowed(host string) bool {
	if len(c.AllowedHostSuffixes) == 0 {
		return true
	}
	for _, suffix := range c.AllowedHostSuffixes {
		if strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}
