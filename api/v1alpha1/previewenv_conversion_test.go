package v1alpha1

import (
	"testing"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/randfill"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

func fullSpoke() *PreviewEnv {
	return &PreviewEnv{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1234", Namespace: "default", Labels: map[string]string{"team": "web"}},
		Spec: PreviewEnvSpec{
			Branch:      "feature/login",
			PRNumber:    1234,
			Image:       "ghcr.io/example/app:sha-abc123",
			Replicas:    ptr.To[int32](2),
			TTLSeconds:  86400,
			IngressHost: "pr-1234.preview.example.com",
			EnvVars:     map[string]string{"B": "2", "A": "1"},
			ConfigMaps:  []string{"app-config", "feature-flags"},
		},
		Status: PreviewEnvStatus{
			Phase:              Phase(appsv1beta1.PhaseReady),
			URL:                "https://pr-1234.preview.example.com",
			Namespace:          "preview-pr-1234",
			ExpiresAt:          &metav1.Time{},
			ObservedGeneration: 3,
			Conditions:         []metav1.Condition{{Type: appsv1beta1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Available"}},
		},
	}
}

func fullHub() *appsv1beta1.PreviewEnv {
	return &appsv1beta1.PreviewEnv{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1234", Namespace: "default", Labels: map[string]string{"team": "web"}},
		Spec: appsv1beta1.PreviewEnvSpec{
			Source:   appsv1beta1.Source{Branch: "feature/login", PRNumber: 1234},
			Image:    "ghcr.io/example/app:sha-abc123",
			Replicas: ptr.To[int32](2),
			Expiration: appsv1beta1.Expiration{
				TTLSeconds: 86400,
			},
			Routing: appsv1beta1.Routing{Host: "pr-1234.preview.example.com"},
			Env: []appsv1beta1.EnvVar{
				{Name: "A", Value: "1"},
				{Name: "B", Value: "2"},
			},
			ConfigMapRefs: []appsv1beta1.ConfigMapReference{{Name: "app-config"}, {Name: "feature-flags"}},
		},
		Status: appsv1beta1.PreviewEnvStatus{
			Phase:              appsv1beta1.PhaseReady,
			URL:                "https://pr-1234.preview.example.com",
			Namespace:          "preview-pr-1234",
			ExpiresAt:          &metav1.Time{},
			ObservedGeneration: 3,
			Conditions:         []metav1.Condition{{Type: appsv1beta1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Available"}},
		},
	}
}

// withHubOnlyFields sets every field that v1alpha1 can't express.
func withHubOnlyFields(hub *appsv1beta1.PreviewEnv) *appsv1beta1.PreviewEnv {
	hub.Spec.Port = 9090
	hub.Spec.Expiration.Action = appsv1beta1.ExpiryActionScaleToZero
	hub.Spec.Routing.GatewayRef = &appsv1beta1.GatewayReference{Name: "preview", Namespace: "gateway-system"}
	hub.Spec.Env = []appsv1beta1.EnvVar{{Name: "B", Value: "2"}, {Name: "A", Value: "1"}} // not sorted
	return hub
}

func hubToSpoke(t *testing.T, hub *appsv1beta1.PreviewEnv) *PreviewEnv {
	t.Helper()
	spoke := &PreviewEnv{}
	if err := spoke.ConvertFrom(hub); err != nil {
		t.Fatalf("ConvertFrom: %v", err)
	}
	return spoke
}

func spokeToHub(t *testing.T, spoke *PreviewEnv) *appsv1beta1.PreviewEnv {
	t.Helper()
	hub := &appsv1beta1.PreviewEnv{}
	if err := spoke.ConvertTo(hub); err != nil {
		t.Fatalf("ConvertTo: %v", err)
	}
	return hub
}

func assertEqual(t *testing.T, want, got any) {
	t.Helper()
	if !apiequality.Semantic.DeepEqual(want, got) {
		t.Fatalf("objects differ:\nwant: %+v\ngot:  %+v", want, got)
	}
}

func TestConvertToMapsEveryField(t *testing.T) {
	assertEqual(t, fullHub(), spokeToHub(t, fullSpoke()))
}

func TestConvertFromMapsEveryField(t *testing.T) {
	spoke := hubToSpoke(t, fullHub())
	if _, ok := spoke.Annotations[ConversionDataAnnotation]; ok {
		t.Fatalf("no annotation expected when the hub has no v1alpha1-incompatible data, got %q",
			spoke.Annotations[ConversionDataAnnotation])
	}
	assertEqual(t, fullSpoke(), spoke)
}

func TestHubOnlyFieldsSurviveRoundTrip(t *testing.T) {
	hub := withHubOnlyFields(fullHub())

	spoke := hubToSpoke(t, hub)
	if _, ok := spoke.Annotations[ConversionDataAnnotation]; !ok {
		t.Fatal("expected the conversion annotation on the v1alpha1 object")
	}

	got := spokeToHub(t, spoke)
	assertEqual(t, hub, got)
	if _, ok := got.Annotations[ConversionDataAnnotation]; ok {
		t.Fatal("the conversion annotation must not appear on v1beta1 objects")
	}
}

func TestEditThroughSpokeWins(t *testing.T) {
	hub := withHubOnlyFields(fullHub())
	spoke := hubToSpoke(t, hub)

	spoke.Spec.Image = "ghcr.io/example/app:sha-def456"
	got := spokeToHub(t, spoke)

	if got.Spec.Image != "ghcr.io/example/app:sha-def456" {
		t.Errorf("image: want the v1alpha1 edit, got %q", got.Spec.Image)
	}
	if got.Spec.Port != 9090 || got.Spec.Expiration.Action != appsv1beta1.ExpiryActionScaleToZero ||
		got.Spec.Routing.GatewayRef == nil {
		t.Errorf("v1beta1-only fields were not restored: %+v", got.Spec)
	}
}

func TestEnvOrder(t *testing.T) {
	t.Run("unchanged envVars keep the original v1beta1 order", func(t *testing.T) {
		hub := withHubOnlyFields(fullHub())
		got := spokeToHub(t, hubToSpoke(t, hub))
		assertEqual(t, hub.Spec.Env, got.Spec.Env)
	})

	t.Run("edited envVars fall back to name order", func(t *testing.T) {
		spoke := hubToSpoke(t, withHubOnlyFields(fullHub()))
		spoke.Spec.EnvVars["C"] = "3"

		got := spokeToHub(t, spoke)
		want := []appsv1beta1.EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2"}, {Name: "C", Value: "3"}}
		assertEqual(t, want, got.Spec.Env)
	})

	t.Run("a changed value also falls back to name order", func(t *testing.T) {
		spoke := hubToSpoke(t, withHubOnlyFields(fullHub()))
		spoke.Spec.EnvVars["B"] = "changed"

		got := spokeToHub(t, spoke)
		want := []appsv1beta1.EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "changed"}}
		assertEqual(t, want, got.Spec.Env)
	})
}

func TestSpokeWithoutAnnotationLeavesHubOnlyFieldsEmpty(t *testing.T) {
	got := spokeToHub(t, fullSpoke())
	if got.Spec.Port != 0 || got.Spec.Expiration.Action != "" || got.Spec.Routing.GatewayRef != nil {
		t.Errorf("expected empty v1beta1-only fields (the API server applies defaults), got %+v", got.Spec)
	}
}

func TestCorruptAnnotationReturnsError(t *testing.T) {
	spoke := fullSpoke()
	spoke.Annotations = map[string]string{ConversionDataAnnotation: "{not json"}

	if err := spoke.ConvertTo(&appsv1beta1.PreviewEnv{}); err == nil {
		t.Fatal("expected an error for a corrupt conversion annotation")
	}
}

func TestConvertDoesNotMutateSource(t *testing.T) {
	spoke := hubToSpoke(t, withHubOnlyFields(fullHub()))
	before := spoke.DeepCopy()

	_ = spokeToHub(t, spoke)
	assertEqual(t, before, spoke)
}

// newFiller returns a randfill.Filler that produces objects the API server would accept
// structurally: TypeMeta is left to the webhook, the conversion annotation is reserved,
// and env names are unique (the schema rejects duplicates).
func newFiller(seed int64) *randfill.Filler {
	return randfill.NewWithSeed(seed).NilChance(0.2).NumElements(0, 4).Funcs(
		func(pe *PreviewEnv, c randfill.Continue) {
			c.FillNoCustom(pe)
			pe.TypeMeta = metav1.TypeMeta{}
			delete(pe.Annotations, ConversionDataAnnotation)
		},
		func(pe *appsv1beta1.PreviewEnv, c randfill.Continue) {
			c.FillNoCustom(pe)
			pe.TypeMeta = metav1.TypeMeta{}
			delete(pe.Annotations, ConversionDataAnnotation)
			seen := map[string]bool{}
			unique := pe.Spec.Env[:0]
			for _, e := range pe.Spec.Env {
				if !seen[e.Name] {
					seen[e.Name] = true
					unique = append(unique, e)
				}
			}
			pe.Spec.Env = unique
		},
	)
}

const fuzzIterations = 1000

func TestFuzzSpokeHubSpoke(t *testing.T) {
	f := newFiller(1)
	for i := range fuzzIterations {
		spoke := &PreviewEnv{}
		f.Fill(spoke)

		got := hubToSpoke(t, spokeToHub(t, spoke))
		if !apiequality.Semantic.DeepEqual(spoke, got) {
			t.Fatalf("iteration %d: v1alpha1 → v1beta1 → v1alpha1 lost data:\nwant: %+v\ngot:  %+v", i, spoke, got)
		}
	}
}

func TestFuzzHubSpokeHub(t *testing.T) {
	f := newFiller(2)
	for i := range fuzzIterations {
		hub := &appsv1beta1.PreviewEnv{}
		f.Fill(hub)

		got := spokeToHub(t, hubToSpoke(t, hub))
		if !apiequality.Semantic.DeepEqual(hub, got) {
			t.Fatalf("iteration %d: v1beta1 → v1alpha1 → v1beta1 lost data:\nwant: %+v\ngot:  %+v", i, hub, got)
		}
	}
}
