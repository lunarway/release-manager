package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lunarway/release-manager/internal/http"
	"github.com/lunarway/release-manager/internal/log"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
)

const (
	rolloutAnnotation = "lunarway.com/environment-rollout"
	rolloutObserved   = "lunarway.com/observed-environment-rollout"
)

type rolloutSpec struct {
	Service   string   `json:"service"`
	Workloads []string `json:"workloads"`
}

type rolloutWorkload struct {
	metav1.Object
	ready bool
}

// EnvironmentRollouts uses the existing workload informer caches. One Deployment
// per release declares the complete workload set and stores the notification marker.
type EnvironmentRollouts struct {
	factory  informers.SharedInformerFactory
	client   kubernetes.Interface
	exporter Exporter
}

func NewEnvironmentRollouts(factory informers.SharedInformerFactory, client kubernetes.Interface, exporter Exporter) (*EnvironmentRollouts, error) {
	// Register before starting the factory so its initial cache sync includes this index.
	indexer := factory.Apps().V1().Deployments().Informer().GetIndexer()
	if err := indexer.AddIndexers(cache.Indexers{rolloutAnnotation: rolloutIndex}); err != nil {
		return nil, err
	}
	return &EnvironmentRollouts{factory: factory, client: client, exporter: exporter}, nil
}

func rolloutIndex(obj interface{}) ([]string, error) {
	if obj.(*appsv1.Deployment).Annotations[rolloutAnnotation] != "" {
		return []string{rolloutAnnotation}, nil
	}
	return nil, nil
}

// Run must start after the informer caches have synced. Periodic reconciliation
// also retries failures without relying on another workload status change.
func (r *EnvironmentRollouts) Run(ctx context.Context) {
	wait.UntilWithContext(ctx, r.reconcile, 15*time.Second)
}

func (r *EnvironmentRollouts) reconcile(ctx context.Context) {
	anchors, err := r.factory.Apps().V1().Deployments().Informer().GetIndexer().ByIndex(rolloutAnnotation, rolloutAnnotation)
	if err != nil {
		log.WithContext(ctx).Errorf("list environment rollouts: %v", err)
		return
	}
	for _, obj := range anchors {
		if ctx.Err() != nil {
			return
		}
		anchor := obj.(*appsv1.Deployment)
		if err := r.notify(ctx, anchor); err != nil {
			log.WithContext(ctx).WithFields("namespace", anchor.Namespace, "deployment", anchor.Name).Errorf("reconcile environment rollout: %v", err)
		}
	}
}

func (r *EnvironmentRollouts) notify(ctx context.Context, anchor *appsv1.Deployment) error {
	event, err := completedRollout(anchor, r.lookup)
	if err != nil || event == nil {
		return err
	}
	// Check the persisted anchor before sending: the cache may still contain a
	// superseded release or may not yet reflect our previous notification marker.
	deployments := r.client.AppsV1().Deployments(anchor.Namespace)
	latest, err := deployments.Get(ctx, anchor.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if latest.UID != anchor.UID || latest.ResourceVersion != anchor.ResourceVersion ||
		latest.Annotations[rolloutObserved] == event.ArtifactID {
		return nil
	}
	if err := r.exporter.SendSuccessfulReleaseEvent(ctx, *event); err != nil {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := deployments.Get(ctx, anchor.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.UID != anchor.UID || current.Annotations[artifactIDAnnotationKey] != event.ArtifactID ||
			current.Annotations[rolloutAnnotation] != anchor.Annotations[rolloutAnnotation] ||
			current.Annotations[rolloutObserved] == event.ArtifactID {
			return nil
		}
		current.Annotations[rolloutObserved] = event.ArtifactID
		_, err = deployments.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
}

func completedRollout(anchor *appsv1.Deployment, lookup func(namespace, kind, name string) rolloutWorkload) (*http.ReleaseEvent, error) {
	annotations := anchor.Annotations
	artifact := annotations[artifactIDAnnotationKey]
	if !isCorrectlyAnnotated(annotations) || anchor.DeletionTimestamp != nil || annotations[rolloutObserved] == artifact {
		return nil, nil
	}
	var spec rolloutSpec
	if err := json.Unmarshal([]byte(annotations[rolloutAnnotation]), &spec); err != nil {
		return nil, fmt.Errorf("parse %s: %w", rolloutAnnotation, err)
	}
	if len(validation.IsDNS1123Subdomain(spec.Service)) != 0 {
		return nil, fmt.Errorf("%s requires a valid service name", rolloutAnnotation)
	}
	seen := make(map[string]bool, len(spec.Workloads))
	for _, ref := range spec.Workloads {
		kind, name, _ := strings.Cut(ref, "/")
		if (kind != "Deployment" && kind != "DaemonSet" && kind != "StatefulSet") || len(validation.IsDNS1123Subdomain(name)) != 0 || seen[ref] {
			return nil, fmt.Errorf("invalid or duplicate rollout workload %q", ref)
		}
		seen[ref] = true
	}
	if !seen["Deployment/"+anchor.Name] {
		return nil, fmt.Errorf("rollout workloads must include the declaring Deployment")
	}
	for _, ref := range spec.Workloads {
		kind, name, _ := strings.Cut(ref, "/")
		var workload rolloutWorkload
		if kind == "Deployment" && name == anchor.Name {
			workload = rolloutWorkload{anchor, anchor.Spec.Replicas != nil && isDeploymentSuccessful(anchor)}
		} else {
			workload = lookup(anchor.Namespace, kind, name)
		}
		if !workload.ready || workload.GetDeletionTimestamp() != nil ||
			workload.GetAnnotations()[controlledAnnotationKey] != "true" ||
			workload.GetAnnotations()[artifactIDAnnotationKey] != artifact {
			return nil, nil
		}
	}
	return &http.ReleaseEvent{
		Name:             spec.Service,
		Namespace:        anchor.Namespace,
		ArtifactID:       artifact,
		AuthorEmail:      annotations[authorAnnotationKey],
		Squad:            firstNonEmpty(getSquadLabel(anchor.Labels), getSquadLabel(anchor.Spec.Template.Labels)),
		RolloutWorkloads: spec.Workloads,
	}, nil
}

func (r *EnvironmentRollouts) lookup(namespace, kind, name string) rolloutWorkload {
	apps := r.factory.Apps().V1()
	switch kind {
	case "Deployment":
		obj, err := apps.Deployments().Lister().Deployments(namespace).Get(name)
		if err == nil {
			return rolloutWorkload{obj, obj.Spec.Replicas != nil && isDeploymentSuccessful(obj)}
		}
	case "DaemonSet":
		obj, err := apps.DaemonSets().Lister().DaemonSets(namespace).Get(name)
		if err == nil {
			return rolloutWorkload{obj, isDaemonSetSuccessful(obj)}
		}
	case "StatefulSet":
		obj, err := apps.StatefulSets().Lister().StatefulSets(namespace).Get(name)
		if err == nil {
			return rolloutWorkload{obj, obj.Spec.Replicas != nil && obj.Status.Replicas == *obj.Spec.Replicas && isStatefulSetSuccessful(obj)}
		}
	}
	return rolloutWorkload{}
}
