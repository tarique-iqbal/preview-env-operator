package controller

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// preview returns a PreviewEnv created at t0+age. provisioned sets status.namespace.
func preview(ns, name string, age time.Duration, provisioned bool) appsv1beta1.PreviewEnv {
	pe := appsv1beta1.PreviewEnv{ObjectMeta: metav1.ObjectMeta{
		Namespace:         ns,
		Name:              name,
		UID:               types.UID(ns + "/" + name),
		CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(age)),
	}}
	if provisioned {
		pe.Status.Namespace = NamespaceName(&pe)
	}
	return pe
}

func TestAdmitted(t *testing.T) {
	running1 := preview("a", "running-1", 0, true)
	running2 := preview("a", "running-2", time.Minute, true)
	older := preview("a", "older", 2*time.Minute, false)
	newer := preview("a", "newer", 3*time.Minute, false)
	sameTimeB := preview("a", "b", 2*time.Minute, false)
	deleting := preview("a", "deleting", 0, true)
	deleting.DeletionTimestamp = new(metav1.Now())

	all := []appsv1beta1.PreviewEnv{running1, running2, older, newer, deleting}
	tests := []struct {
		name       string
		pe         appsv1beta1.PreviewEnv
		candidates []appsv1beta1.PreviewEnv
		limit      int
		want       bool
		wantActive int
	}{
		{"no limit", newer, all, 0, true, 2},
		{"running stays even above the cap", running2, all, 1, true, 2},
		{"cap full", older, all, 2, false, 2},
		{"one free slot goes to the oldest", older, all, 3, true, 2},
		{"newer waits behind older", newer, all, 3, false, 2},
		{"both fit", newer, all, 4, true, 2},
		{"previews being deleted free their slot", older, []appsv1beta1.PreviewEnv{running1, deleting, older}, 2, true, 1},
		{"same age: name breaks the tie", sameTimeB, []appsv1beta1.PreviewEnv{running1, older, sameTimeB}, 2, true, 1},
		{"same age: the other waits", older, []appsv1beta1.PreviewEnv{running1, older, sameTimeB}, 2, false, 1},
		{"not in the cache yet", newer, []appsv1beta1.PreviewEnv{running1}, 2, true, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, active := admitted(&tt.pe, tt.candidates, tt.limit)
			if got != tt.want || active != tt.wantActive {
				t.Errorf("admitted = %v, active = %d; want %v, %d", got, active, tt.want, tt.wantActive)
			}
		})
	}
}

func TestLimitWaiters(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	running := preview("a", "running", 0, true)
	waiting := preview("b", "waiting", time.Minute, false)
	waiting.Status.Conditions = []metav1.Condition{{
		Type: appsv1beta1.ConditionReady, Status: metav1.ConditionFalse, Reason: ReasonLimitReached,
	}}
	other := preview("b", "other", time.Minute, true)
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&running, &waiting, &other).Build()
	h := limitWaiters(reader)
	ctx := context.Background()

	drain := func(q workqueue.TypedRateLimitingInterface[reconcile.Request]) []string {
		var got []string
		for q.Len() > 0 {
			item, _ := q.Get()
			got = append(got, item.Name)
			q.Done(item)
		}
		return got
	}
	newQueue := func() workqueue.TypedRateLimitingInterface[reconcile.Request] {
		return workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	}

	q := newQueue()
	h.Update(ctx, event.UpdateEvent{ObjectOld: &running, ObjectNew: running.DeepCopy()}, q)
	if got := drain(q); len(got) != 0 {
		t.Errorf("plain update enqueued %v", got)
	}

	deleting := running.DeepCopy()
	deleting.DeletionTimestamp = new(metav1.Now())
	q = newQueue()
	h.Update(ctx, event.UpdateEvent{ObjectOld: &running, ObjectNew: deleting}, q)
	if got := drain(q); len(got) != 1 || got[0] != "waiting" {
		t.Errorf("start of deletion enqueued %v, want [waiting]", got)
	}

	q = newQueue()
	h.Delete(ctx, event.DeleteEvent{Object: &running}, q)
	if got := drain(q); len(got) != 1 || got[0] != "waiting" {
		t.Errorf("delete enqueued %v, want [waiting]", got)
	}
}
