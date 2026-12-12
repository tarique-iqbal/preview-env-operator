// Package metrics defines the operator's own Prometheus metrics. They are registered
// on controller-runtime's registry, so the manager serves them on its /metrics endpoint
// next to the built-in controller_runtime_* and workqueue_* metrics.
//
// None of them has a per-preview label: a label per name or host would create a time
// series for every preview, and those pile up in Prometheus as previews come and go.
package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

const namespace = "previewenv"

// Label values.
const (
	CleanupCompleted = "Completed"
	CleanupTimedOut  = "TimedOut"
)

var (
	// TimeToReady is how long a developer waits for a preview: from creation to the
	// first time it is Ready.
	TimeToReady = prometheus.NewHistogram(prometheus.HistogramOpts{
		Namespace: namespace,
		Name:      "time_to_ready_seconds",
		Help:      "Seconds from a PreviewEnv's creation to the first time it is Ready.",
		Buckets:   []float64{5, 10, 30, 60, 120, 300, 600, 1800},
	})

	// Expirations counts TTL expiries by action (Delete, ScaleToZero).
	Expirations = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "expirations_total",
		Help:      "PreviewEnvs whose TTL ran out, by expiry action.",
	}, []string{"action"})

	// Cleanups counts finished cleanups by result (Completed, TimedOut).
	Cleanups = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "cleanups_total",
		Help:      "Finished PreviewEnv cleanups, by result.",
	}, []string{"result"})

	// Conflicts counts transitions into a conflict by reason (NamespaceConflict, HostConflict).
	Conflicts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "conflicts_total",
		Help:      "PreviewEnvs that entered a namespace or host conflict, by reason.",
	}, []string{"reason"})

	previewsDesc = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "", "previews"),
		"PreviewEnvs by phase, counted when scraped.",
		[]string{"phase"}, nil,
	)
)

func init() {
	ctrlmetrics.Registry.MustRegister(TimeToReady, Expirations, Cleanups, Conflicts)
}

// readyObserved remembers which PreviewEnvs already reported TimeToReady, so a preview
// that drops out of Ready and comes back is not counted twice. It is in memory: after a
// restart, a preview that flaps again may be counted once more, which is accepted.
var readyObserved sync.Map

// ObserveFirstReady records the time to Ready once per PreviewEnv.
func ObserveFirstReady(uid types.UID, created, now time.Time) {
	if _, seen := readyObserved.LoadOrStore(uid, struct{}{}); seen {
		return
	}
	TimeToReady.Observe(now.Sub(created).Seconds())
}

// Forget drops the per-PreviewEnv memory once the PreviewEnv is gone.
func Forget(uid types.UID) {
	readyObserved.Delete(uid)
}

// PhaseCollector reports previewenv_previews by counting PreviewEnvs in a cache at
// scrape time. Unlike a gauge that the reconciler moves up and down, it cannot drift
// after restarts or missed events.
type PhaseCollector struct {
	Reader client.Reader
}

// RegisterPhaseCollector registers a PhaseCollector that reads from reader, normally
// the manager's cache.
func RegisterPhaseCollector(reader client.Reader) error {
	return ctrlmetrics.Registry.Register(&PhaseCollector{Reader: reader})
}

// Describe implements prometheus.Collector.
func (c *PhaseCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- previewsDesc
}

// Collect implements prometheus.Collector.
func (c *PhaseCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var list appsv1beta1.PreviewEnvList
	if err := c.Reader.List(ctx, &list); err != nil {
		ch <- prometheus.NewInvalidMetric(previewsDesc, err)
		return
	}

	// Every phase is reported, with 0 where there are none, so a dashboard sees a
	// series drop to 0 instead of disappearing.
	counts := map[appsv1beta1.Phase]int{
		appsv1beta1.PhasePending:      0,
		appsv1beta1.PhaseProvisioning: 0,
		appsv1beta1.PhaseReady:        0,
		appsv1beta1.PhaseExpired:      0,
		appsv1beta1.PhaseFailed:       0,
	}
	for i := range list.Items {
		phase := list.Items[i].Status.Phase
		if phase == "" {
			// Not reconciled yet.
			phase = appsv1beta1.PhasePending
		}
		counts[phase]++
	}
	for phase, n := range counts {
		ch <- prometheus.MustNewConstMetric(previewsDesc, prometheus.GaugeValue, float64(n), string(phase))
	}
}
