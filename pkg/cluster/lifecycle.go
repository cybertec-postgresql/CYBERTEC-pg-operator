package cluster

import (
	"context"
	"fmt"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// isHibernationRequested reports whether the cluster is configured to be
// hibernated.
func isHibernationRequested(spec *cpov1.PostgresSpec) bool {
	return spec != nil && spec.Lifecycle != nil && spec.Lifecycle.Phase.Stopped()
}

// isWakeInProgress reports whether a cluster that is not hibernated is still
// coming back from a stopped state.
func isWakeInProgress(previousStatus string, oldHibernated bool, spec *cpov1.PostgresSpec) bool {
	if isHibernationRequested(spec) {
		return false
	}
	return oldHibernated ||
		previousStatus == cpov1.ClusterStatusStopped ||
		previousStatus == cpov1.ClusterStatusStopping ||
		previousStatus == cpov1.ClusterStatusUpdating
}

// postgresPodsGone reports whether the PostgreSQL StatefulSet is scaled to zero
// (or absent) and no PostgreSQL pods remain.
func (c *Cluster) postgresPodsGone() (bool, error) {
	sts, err := c.KubeClient.StatefulSets(c.Namespace).Get(context.TODO(), c.statefulSetName(), metav1.GetOptions{})
	if err != nil {
		if !k8sutil.ResourceNotFound(err) {
			return false, fmt.Errorf("could not get statefulset: %w", err)
		}
		c.Statefulset = nil
	} else {
		c.Statefulset = sts
		if sts.Spec.Replicas == nil || *sts.Spec.Replicas != 0 || sts.Status.Replicas != 0 {
			return false, nil
		}
	}

	pods, err := c.listPodsOfType(TYPE_POSTGRESQL)
	if err != nil {
		return false, err
	}
	return len(pods) == 0, nil
}

// postgresStatefulSetReady reports whether the PostgreSQL StatefulSet has the
// desired number of ready replicas.
func (c *Cluster) postgresStatefulSetReady(spec *cpov1.PostgresSpec) (bool, error) {
	desired := c.getNumberOfInstances(spec)
	if desired <= 0 {
		return true, nil
	}

	sts, err := c.KubeClient.StatefulSets(c.Namespace).Get(context.TODO(), c.statefulSetName(), metav1.GetOptions{})
	if err != nil {
		if k8sutil.ResourceNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("could not get statefulset: %w", err)
	}
	c.Statefulset = sts
	if sts.Spec.Replicas == nil || *sts.Spec.Replicas < desired {
		return false, nil
	}
	return sts.Status.ReadyReplicas >= desired, nil
}

// derivedHibernationStatus derives Stopped once the StatefulSet is scaled down
// and all PostgreSQL pods are gone, and Stopping otherwise.
func (c *Cluster) derivedHibernationStatus() string {
	gone, err := c.postgresPodsGone()
	if err != nil {
		c.logger.Warningf("could not determine hibernation status: %v", err)
		return cpov1.ClusterStatusStopping
	}
	if gone {
		return cpov1.ClusterStatusStopped
	}
	return cpov1.ClusterStatusStopping
}

// wakeStatus derives the status of a cluster that is waking up. It returns
// false when wake-up status handling does not apply.
func (c *Cluster) wakeStatus(
	previousStatus string,
	oldHibernated bool,
	spec *cpov1.PostgresSpec,
	failureStatus string,
	failed bool,
) (string, bool) {
	if !isWakeInProgress(previousStatus, oldHibernated, spec) {
		return "", false
	}

	ready, err := c.postgresStatefulSetReady(spec)
	if err != nil {
		c.logger.Warningf("could not determine wake-up status: %v", err)
		ready = false
	}
	if !ready {
		return cpov1.ClusterStatusUpdating, true
	}
	if failed {
		return failureStatus, true
	}
	return cpov1.ClusterStatusRunning, true
}
