package kubernetes

import (
	"context"
	"errors"
	"testing"

	"github.com/lunarway/release-manager/internal/http"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
)

const testRollout = `{"service":"payments","workloads":["Deployment/api","StatefulSet/worker"]}`

func rolloutFixtures() (*appsv1.Deployment, *appsv1.StatefulSet) {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "api", Namespace: "payments", Generation: 2, ResourceVersion: "2",
			Annotations: map[string]string{
				rolloutAnnotation: testRollout, artifactIDAnnotationKey: "artifact-2",
				controlledAnnotationKey: "true", authorAnnotationKey: "author@example.com",
			},
		},
		Spec: appsv1.DeploymentSpec{Replicas: new(int32(1))},
		Status: appsv1.DeploymentStatus{
			Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1, ObservedGeneration: 2,
		},
	}, &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "worker", Namespace: "payments", Generation: 2,
			Annotations: map[string]string{artifactIDAnnotationKey: "artifact-2", controlledAnnotationKey: "true"},
		},
		Spec: appsv1.StatefulSetSpec{Replicas: new(int32(1))},
		Status: appsv1.StatefulSetStatus{
			Replicas: 1, ReadyReplicas: 1, CurrentReplicas: 1, UpdatedReplicas: 1, ObservedGeneration: 2,
		},
	}
}

func TestCompletedRollout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*appsv1.Deployment, *appsv1.StatefulSet) bool
		wantEvent bool
		wantError bool
	}{
		{name: "all expected workloads ready", wantEvent: true},
		{name: "missing worker", change: func(_ *appsv1.Deployment, _ *appsv1.StatefulSet) bool { return false }},
		{name: "old artifact", change: func(_ *appsv1.Deployment, worker *appsv1.StatefulSet) bool {
			worker.Annotations[artifactIDAnnotationKey] = "artifact-1"
			return true
		}},
		{name: "superseded anchor", change: func(anchor *appsv1.Deployment, _ *appsv1.StatefulSet) bool {
			anchor.Annotations[artifactIDAnnotationKey] = "artifact-3"
			return true
		}},
		{name: "latest generation not observed", change: func(_ *appsv1.Deployment, worker *appsv1.StatefulSet) bool {
			worker.Generation++
			return true
		}},
		{name: "worker terminating", change: func(_ *appsv1.Deployment, worker *appsv1.StatefulSet) bool {
			now := metav1.Now()
			worker.DeletionTimestamp = &now
			return true
		}},
		{name: "anchor unavailable", change: func(anchor *appsv1.Deployment, _ *appsv1.StatefulSet) bool {
			anchor.Status.AvailableReplicas = 0
			return true
		}},
		{name: "already notified", change: func(anchor *appsv1.Deployment, _ *appsv1.StatefulSet) bool {
			anchor.Annotations[rolloutObserved] = "artifact-2"
			return true
		}},
		{name: "invalid inventory", wantError: true, change: func(anchor *appsv1.Deployment, _ *appsv1.StatefulSet) bool {
			anchor.Annotations[rolloutAnnotation] = `{"service":"payments","workloads":["StatefulSet/worker"]}`
			return true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			anchor, worker := rolloutFixtures()
			exists := tc.change == nil || tc.change(anchor, worker)
			event, err := completedRollout(anchor, func(namespace, kind, name string) rolloutWorkload {
				require.Equal(t, "payments", namespace)
				require.Equal(t, "StatefulSet", kind)
				require.Equal(t, "worker", name)
				if exists {
					return rolloutWorkload{worker, isStatefulSetSuccessful(worker)}
				}
				return rolloutWorkload{}
			})
			if tc.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if !tc.wantEvent {
				require.Nil(t, event)
				return
			}
			require.NotNil(t, event)
			require.Equal(t, "payments", event.Name)
			require.Equal(t, "artifact-2", event.ArtifactID)
			require.Equal(t, []string{"Deployment/api", "StatefulSet/worker"}, event.RolloutWorkloads)
		})
	}
}

type rolloutExporter struct {
	Exporter
	err   error
	calls int
}

func (e *rolloutExporter) SendSuccessfulReleaseEvent(_ context.Context, _ http.ReleaseEvent) error {
	e.calls++
	return e.err
}

func TestNotifyRolloutRecordsOnlyAcceptedEvent(t *testing.T) {
	anchor, worker := rolloutFixtures()
	client := fake.NewClientset(anchor)
	factory := informers.NewSharedInformerFactory(client, 0)
	exporter := &rolloutExporter{err: errors.New("webhook unavailable")}
	rollouts, err := NewEnvironmentRollouts(factory, client, exporter)
	require.NoError(t, err)
	require.NoError(t, factory.Apps().V1().StatefulSets().Informer().GetStore().Add(worker))
	deployments := client.AppsV1().Deployments(anchor.Namespace)

	require.ErrorIs(t, rollouts.notify(t.Context(), anchor), exporter.err)
	latest, err := deployments.Get(t.Context(), anchor.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Empty(t, latest.Annotations[rolloutObserved])

	exporter.err = nil
	require.NoError(t, rollouts.notify(t.Context(), anchor))
	latest, err = deployments.Get(t.Context(), anchor.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "artifact-2", latest.Annotations[rolloutObserved])
	require.Empty(t, anchor.Annotations[rolloutObserved])
	require.NoError(t, rollouts.notify(t.Context(), latest))
	require.NoError(t, rollouts.notify(t.Context(), anchor)) // cache has not seen the marker yet
	require.Equal(t, 2, exporter.calls)
}
