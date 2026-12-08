/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1beta1

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// nolint:unused
// log is for logging in this package.
var previewenvlog = logf.Log.WithName("previewenv-resource")

// SetupPreviewEnvWebhookWithManager registers the webhook for PreviewEnv in the manager.
func SetupPreviewEnvWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &appsv1beta1.PreviewEnv{}).
		WithValidator(&PreviewEnvValidator{}).
		WithDefaulter(&PreviewEnvDefaulter{}).
		Complete()
}

// TODO(user): EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!

// +kubebuilder:webhook:path=/mutate-apps-portfolio-dev-v1beta1-previewenv,mutating=true,failurePolicy=fail,sideEffects=None,groups=apps.portfolio.dev,resources=previewenvs,verbs=create;update,versions=v1beta1,name=mpreviewenv-v1beta1.kb.io,admissionReviewVersions=v1

// PreviewEnvDefaulter struct is responsible for setting default values on the custom resource of the
// Kind PreviewEnv when those are created or updated.
//
// NOTE: The +kubebuilder:object:generate=false marker prevents controller-gen from generating DeepCopy methods,
// as it is used only for temporary operations and does not need to be deeply copied.
type PreviewEnvDefaulter struct {
	// TODO(user): Add more fields as needed for defaulting
}

// Default implements admission.Defaulter so a webhook will be registered for the Kind PreviewEnv.
func (d *PreviewEnvDefaulter) Default(_ context.Context, obj *appsv1beta1.PreviewEnv) error {
	previewenvlog.Info("Defaulting for PreviewEnv", "name", obj.GetName())

	// TODO(user): fill in your defaulting logic.

	return nil
}

// TODO(user): change verbs to "verbs=create;update;delete" if you want to enable deletion validation.
// NOTE: If you want to customise the 'path', use the flags '--defaulting-path' or '--validation-path'.
// +kubebuilder:webhook:path=/validate-apps-portfolio-dev-v1beta1-previewenv,mutating=false,failurePolicy=fail,sideEffects=None,groups=apps.portfolio.dev,resources=previewenvs,verbs=create;update,versions=v1beta1,name=vpreviewenv-v1beta1.kb.io,admissionReviewVersions=v1

// PreviewEnvValidator struct is responsible for validating the PreviewEnv resource
// when it is created, updated, or deleted.
//
// NOTE: The +kubebuilder:object:generate=false marker prevents controller-gen from generating DeepCopy methods,
// as this struct is used only for temporary operations and does not need to be deeply copied.
type PreviewEnvValidator struct {
	// TODO(user): Add more fields as needed for validation
}

// ValidateCreate implements admission.Validator so a webhook will be registered for the type PreviewEnv.
func (v *PreviewEnvValidator) ValidateCreate(_ context.Context, obj *appsv1beta1.PreviewEnv) (admission.Warnings, error) {
	previewenvlog.Info("Validation for PreviewEnv upon creation", "name", obj.GetName())

	// TODO(user): fill in your validation logic upon object creation.

	return nil, nil
}

// ValidateUpdate implements admission.Validator so a webhook will be registered for the type PreviewEnv.
func (v *PreviewEnvValidator) ValidateUpdate(_ context.Context, oldObj, newObj *appsv1beta1.PreviewEnv) (admission.Warnings, error) {
	previewenvlog.Info("Validation for PreviewEnv upon update", "name", newObj.GetName())

	// TODO(user): fill in your validation logic upon object update.

	return nil, nil
}

// ValidateDelete implements admission.Validator so a webhook will be registered for the type PreviewEnv.
func (v *PreviewEnvValidator) ValidateDelete(_ context.Context, obj *appsv1beta1.PreviewEnv) (admission.Warnings, error) {
	previewenvlog.Info("Validation for PreviewEnv upon deletion", "name", obj.GetName())

	// TODO(user): fill in your validation logic upon object deletion.

	return nil, nil
}
