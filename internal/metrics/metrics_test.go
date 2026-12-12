package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

func preview(name string, phase appsv1beta1.Phase) *appsv1beta1.PreviewEnv {
	return &appsv1beta1.PreviewEnv{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
		Status:     appsv1beta1.PreviewEnvStatus{Phase: phase},
	}
}

func TestPhaseCollector(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		preview("a", appsv1beta1.PhaseReady),
		preview("b", appsv1beta1.PhaseReady),
		preview("c", appsv1beta1.PhaseFailed),
		preview("d", ""), // not reconciled yet: counted as Pending
	).Build()

	want := `
# HELP previewenv_previews PreviewEnvs by phase, counted when scraped.
# TYPE previewenv_previews gauge
previewenv_previews{phase="Expired"} 0
previewenv_previews{phase="Failed"} 1
previewenv_previews{phase="Pending"} 1
previewenv_previews{phase="Provisioning"} 0
previewenv_previews{phase="Ready"} 2
`
	if err := testutil.CollectAndCompare(&PhaseCollector{Reader: reader}, strings.NewReader(want)); err != nil {
		t.Error(err)
	}
}

func sampleCount(t *testing.T) uint64 {
	t.Helper()
	m := &dto.Metric{}
	if err := TimeToReady.Write(m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram().GetSampleCount()
}

func TestObserveFirstReady(t *testing.T) {
	uid := types.UID("first-ready-test")
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	before := sampleCount(t)

	ObserveFirstReady(uid, created, created.Add(time.Minute))
	ObserveFirstReady(uid, created, created.Add(time.Hour)) // flapped back to Ready: ignored
	if got := sampleCount(t) - before; got != 1 {
		t.Errorf("observations = %d, want 1", got)
	}

	Forget(uid)
	ObserveFirstReady(uid, created, created.Add(time.Minute))
	if got := sampleCount(t) - before; got != 2 {
		t.Errorf("observations after Forget = %d, want 2", got)
	}
	Forget(uid)
}
