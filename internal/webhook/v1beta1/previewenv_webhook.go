package v1beta1

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
	"github.com/tarique-iqbal/preview-env-operator/internal/index"
)

// Labels the defaulting webhook manages on every PreviewEnv.
const (
	LabelPRNumber = "previewenv.portfolio.dev/pr-number"
	LabelBranch   = "previewenv.portfolio.dev/branch"
)

var previewenvlog = logf.Log.WithName("previewenv-resource")

// SetupPreviewEnvWebhookWithManager registers the PreviewEnv webhooks in the manager.
// The host index from package index must be registered with the manager first.
func SetupPreviewEnvWebhookWithManager(mgr ctrl.Manager, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	return ctrl.NewWebhookManagedBy(mgr, &appsv1beta1.PreviewEnv{}).
		WithValidator(&PreviewEnvValidator{Config: cfg, Reader: mgr.GetClient()}).
		WithDefaulter(&PreviewEnvDefaulter{Config: cfg}).
		Complete()
}

// +kubebuilder:webhook:path=/mutate-apps-portfolio-dev-v1beta1-previewenv,mutating=true,failurePolicy=fail,sideEffects=None,groups=apps.portfolio.dev,resources=previewenvs,verbs=create;update,versions=v1beta1,name=mpreviewenv-v1beta1.kb.io,admissionReviewVersions=v1

// PreviewEnvDefaulter sets defaults that depend on operator configuration or on
// other fields, which the CRD's static defaults can't express. It is idempotent.
type PreviewEnvDefaulter struct {
	Config Config
}

// Default implements admission.Defaulter.
func (d *PreviewEnvDefaulter) Default(_ context.Context, pe *appsv1beta1.PreviewEnv) error {
	previewenvlog.V(1).Info("Defaulting PreviewEnv", "namespace", pe.Namespace, "name", pe.Name)

	if gw := d.Config.DefaultGateway; gw != nil {
		switch ref := pe.Spec.Routing.GatewayRef; {
		case ref == nil:
			pe.Spec.Routing.GatewayRef = gw.DeepCopy()
		case ref.Namespace == "":
			ref.Namespace = gw.Namespace
		}
	}

	setOrDeleteLabel(pe, LabelPRNumber, prNumberLabelValue(pe.Spec.Source.PRNumber))
	setOrDeleteLabel(pe, LabelBranch, branchLabelValue(pe.Spec.Source.Branch))
	return nil
}

func prNumberLabelValue(n int32) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(int(n))
}

var invalidLabelChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// branchLabelValue turns a branch name into a valid label value: invalid characters
// become "-", the result is cut to 63 characters, and non-alphanumeric ends are trimmed.
func branchLabelValue(branch string) string {
	v := invalidLabelChars.ReplaceAllString(branch, "-")
	if len(v) > 63 {
		v = v[:63]
	}
	return strings.TrimFunc(v, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func setOrDeleteLabel(pe *appsv1beta1.PreviewEnv, key, value string) {
	if value == "" {
		delete(pe.Labels, key)
		return
	}
	if pe.Labels == nil {
		pe.Labels = map[string]string{}
	}
	pe.Labels[key] = value
}

// +kubebuilder:webhook:path=/validate-apps-portfolio-dev-v1beta1-previewenv,mutating=false,failurePolicy=fail,sideEffects=None,groups=apps.portfolio.dev,resources=previewenvs,verbs=create;update,versions=v1beta1,name=vpreviewenv-v1beta1.kb.io,admissionReviewVersions=v1

// PreviewEnvValidator enforces the rules CEL can't express: operator allowlists and
// host uniqueness across PreviewEnvs. On update, a check runs only if its field
// changed (ratcheting), so tightening an allowlist doesn't lock existing previews.
type PreviewEnvValidator struct {
	Config Config
	// Reader lists PreviewEnvs by host. In the manager it is the cached client,
	// so the collision check is best effort; the controller is the authority.
	Reader client.Reader
}

// ValidateCreate implements admission.Validator.
func (v *PreviewEnvValidator) ValidateCreate(ctx context.Context, pe *appsv1beta1.PreviewEnv) (admission.Warnings, error) {
	previewenvlog.V(1).Info("Validating PreviewEnv create", "namespace", pe.Namespace, "name", pe.Name)
	return v.validate(ctx, nil, pe)
}

// ValidateUpdate implements admission.Validator.
func (v *PreviewEnvValidator) ValidateUpdate(ctx context.Context, oldPE, newPE *appsv1beta1.PreviewEnv) (admission.Warnings, error) {
	previewenvlog.V(1).Info("Validating PreviewEnv update", "namespace", newPE.Namespace, "name", newPE.Name)
	return v.validate(ctx, oldPE, newPE)
}

// ValidateDelete implements admission.Validator. Deletes are not validated; the
// webhook is registered for create and update only.
func (v *PreviewEnvValidator) ValidateDelete(_ context.Context, _ *appsv1beta1.PreviewEnv) (admission.Warnings, error) {
	return nil, nil
}

// validate checks pe. oldPE is nil on create; on update, only changed fields are checked.
func (v *PreviewEnvValidator) validate(ctx context.Context, oldPE, pe *appsv1beta1.PreviewEnv) (admission.Warnings, error) {
	var errs field.ErrorList
	var warnings admission.Warnings

	imagePath := field.NewPath("spec", "image")
	hostPath := field.NewPath("spec", "routing", "host")
	image, host := pe.Spec.Image, pe.Spec.Routing.Host

	if oldPE == nil || oldPE.Spec.Image != image {
		if !v.Config.registryAllowed(image) {
			errs = append(errs, field.Forbidden(imagePath, fmt.Sprintf(
				"image %q is not from an allowed registry (allowed: %s)",
				image, strings.Join(v.Config.AllowedImageRegistries, ", "))))
		}
		if w := mutableTagWarning(image); w != "" {
			warnings = append(warnings, w)
		}
	}

	if oldPE == nil || oldPE.Spec.Routing.Host != host {
		if !v.Config.hostAllowed(host) {
			errs = append(errs, field.Forbidden(hostPath, fmt.Sprintf(
				"host %q is not a subdomain of an allowed domain (allowed: %s)",
				host, strings.Join(v.Config.AllowedHostSuffixes, ", "))))
		}
		owner, err := v.hostOwner(ctx, pe)
		if err != nil {
			return warnings, apierrors.NewInternalError(fmt.Errorf("checking host collisions: %w", err))
		}
		if owner != "" {
			errs = append(errs, field.Forbidden(hostPath, fmt.Sprintf(
				"host %q is already used by PreviewEnv %s", host, owner)))
		}
	}

	if len(errs) > 0 {
		return warnings, apierrors.NewInvalid(appsv1beta1.GroupVersion.WithKind("PreviewEnv").GroupKind(), pe.Name, errs)
	}
	return warnings, nil
}

// hostOwner returns "<namespace>/<name>" of another PreviewEnv that already uses
// pe's host, or "" if there is none.
func (v *PreviewEnvValidator) hostOwner(ctx context.Context, pe *appsv1beta1.PreviewEnv) (string, error) {
	if v.Reader == nil || pe.Spec.Routing.Host == "" {
		return "", nil
	}
	var list appsv1beta1.PreviewEnvList
	if err := v.Reader.List(ctx, &list, client.MatchingFields{index.PreviewEnvHost: pe.Spec.Routing.Host}); err != nil {
		return "", err
	}
	for _, other := range list.Items {
		if other.Namespace != pe.Namespace || other.Name != pe.Name {
			return other.Namespace + "/" + other.Name, nil
		}
	}
	return "", nil
}

// mutableTagWarning returns a warning when image has no digest and either no tag
// or the "latest" tag, so the preview might not be reproducible.
func mutableTagWarning(image string) string {
	if strings.Contains(image, "@") {
		return ""
	}
	name := image[strings.LastIndex(image, "/")+1:]
	_, tag, hasTag := strings.Cut(name, ":")
	switch {
	case !hasTag:
		return fmt.Sprintf("image %q has no tag, so it resolves to \"latest\"; pin a tag or digest for a reproducible preview", image)
	case tag == "latest":
		return fmt.Sprintf("image %q uses the mutable tag \"latest\"; pin a tag or digest for a reproducible preview", image)
	}
	return ""
}
