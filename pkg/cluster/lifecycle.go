package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	appsv1 "k8s.io/api/apps/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	lifecyclePreviousInstancesAnnotation = "cpo.opensource.cybertec.at/previous-number-of-instances"
	lifecycleLeaderWaitTimeout           = 60 * time.Second
)

// LifecycleAction represents the detected lifecycle transition for a cluster.
type LifecycleAction int

const (
	LifecycleActionNone LifecycleAction = iota
	LifecycleActionHibernate
	LifecycleActionWakeUp
)

// detectLifecycleTransition is a pure function that examines the current and
// proposed specs and determines what lifecycle action should be taken.
func detectLifecycleTransition(
	currentStatus *cpov1.PostgresStatus,
	newSpecLifecycle *cpov1.LifecycleSpec,
	newSpecNumberOfInstances int32,
	previousNumberOfInstances int32,
) LifecycleAction {
	wantsStopped := newSpecLifecycle != nil && newSpecLifecycle.Phase.Stopped()

	// Do not cancel an in-flight stop. It must reach Stopped first so the
	// previous replica counts cannot be lost half-way through.
	if !currentStatus.Stopping() {
		if !wantsStopped && previousNumberOfInstances > 0 && newSpecNumberOfInstances == 0 {
			return LifecycleActionWakeUp
		}
		if currentStatus.Stopped() && !wantsStopped && newSpecNumberOfInstances > 0 {
			return LifecycleActionWakeUp
		}
	}

	if wantsStopped && !currentStatus.Stopping() && !currentStatus.Stopped() {
		return LifecycleActionHibernate
	}

	return LifecycleActionNone
}

// shouldBlockLifecycleUpdate reports whether a normal spec update must be
// rejected because the cluster is stopping or stopped.
func (c *Cluster) shouldBlockLifecycleUpdate(newSpec *cpov1.Postgresql) (bool, error) {
	if !c.Status.Stopped() && !c.Status.Stopping() {
		return false, nil
	}

	var phase cpov1.LifecyclePhase
	if newSpec.Spec.Lifecycle != nil {
		phase = newSpec.Spec.Lifecycle.Phase
	}

	if c.Status.Stopping() {
		return true, fmt.Errorf("cannot update cluster while it is stopping. Wait for it to fully stop first")
	}
	if phase == cpov1.LifecyclePhaseStopped {
		return true, fmt.Errorf("cannot update cluster while stopped. Remove lifecycle.phase or set it to an empty string to wake up the cluster")
	}
	return false, nil
}

// handleHibernateAndWakeUp handles a lifecycle transition detected in Update.
// It returns (true, nil) when the transition was handled and Update should
// return early.
func (c *Cluster) handleHibernateAndWakeUp(newSpec *cpov1.Postgresql) (bool, error) {
	previous := c.Status.PreviousNumberOfInstances
	if previous == 0 {
		previous = getPreviousInstancesAnnotation(newSpec)
	}

	action := detectLifecycleTransition(
		&c.Status,
		newSpec.Spec.Lifecycle,
		newSpec.Spec.NumberOfInstances,
		previous,
	)
	if action == LifecycleActionNone {
		return false, nil
	}

	var syncedAction LifecycleAction
	if err := c.syncStateLocked(newSpec, &syncedAction); err != nil {
		return true, fmt.Errorf("could not sync after lifecycle transition: %w", err)
	}

	switch syncedAction {
	case LifecycleActionHibernate:
		if err := c.completeStoppingTransition(newSpec); err != nil {
			return true, fmt.Errorf("hibernate failed: %w", err)
		}
	case LifecycleActionWakeUp:
		if err := c.completeWakeUp(newSpec); err != nil {
			return true, fmt.Errorf("wake-up failed: %w", err)
		}
	}

	return true, nil
}

// prepareLifecycleTransition inspects the new spec for a lifecycle transition.
// On detection it mutates the in-memory spec, persists the spec and status, and
// returns the detected action so the caller can complete the transition.
func (c *Cluster) prepareLifecycleTransition(
	newSpec **cpov1.Postgresql,
	oldSpec cpov1.Postgresql,
) (bool, LifecycleAction, error) {
	spec := *newSpec

	previous := oldSpec.Status.PreviousNumberOfInstances
	if previous == 0 && spec.Status.PreviousNumberOfInstances > 0 {
		previous = spec.Status.PreviousNumberOfInstances
	}
	if previous == 0 {
		previous = getPreviousInstancesAnnotation(spec)
	}

	action := detectLifecycleTransition(
		&oldSpec.Status,
		spec.Spec.Lifecycle,
		spec.Spec.NumberOfInstances,
		previous,
	)

	// A stopped cluster with lifecycle.phase=stopped has no reconciliation work.
	if action == LifecycleActionNone && c.Status.Stopped() {
		return false, LifecycleActionNone, nil
	}

	// A cluster already in Stopping must finish the stop even if the previous
	// spec write had not reached the API server before an operator restart.
	if action == LifecycleActionNone && c.Status.Stopping() {
		spec.Status = *oldSpec.Status.DeepCopy()
		if previous > 0 {
			spec.Status.PreviousNumberOfInstances = previous
			setPreviousInstancesAnnotation(spec, previous)
		}
		if spec.Spec.NumberOfInstances != 0 {
			spec.Spec.NumberOfInstances = 0
		}
		updated, err := c.persistLifecycleTransition(spec)
		if err != nil {
			return false, LifecycleActionNone, err
		}
		*newSpec = updated
		return true, LifecycleActionNone, nil
	}

	if action == LifecycleActionNone {
		return true, LifecycleActionNone, nil
	}

	// Preserve the authoritative status (notably RestoreID and previous counts)
	// instead of trusting the watch-delivered status.
	spec.Status = *oldSpec.Status.DeepCopy()
	if previous > 0 {
		spec.Status.PreviousNumberOfInstances = previous
	}

	switch action {
	case LifecycleActionHibernate:
		if err := c.initiateHibernate(spec); err != nil {
			return false, action, err
		}
	case LifecycleActionWakeUp:
		if err := c.initiateWakeUp(spec); err != nil {
			return false, action, err
		}
	}

	updated, err := c.persistLifecycleTransition(spec)
	if err != nil {
		return false, action, err
	}
	*newSpec = updated
	c.setSpec(updated)

	return true, action, nil
}

func (c *Cluster) persistLifecycleTransition(spec *cpov1.Postgresql) (*cpov1.Postgresql, error) {
	annotations := map[string]any{
		lifecyclePreviousInstancesAnnotation: nil,
	}
	if previous, ok := spec.Annotations[lifecyclePreviousInstancesAnnotation]; ok && previous != "" {
		annotations[lifecyclePreviousInstancesAnnotation] = previous
	}

	patch := map[string]any{
		"metadata": map[string]any{
			"annotations": annotations,
		},
		"spec": map[string]any{
			"numberOfInstances": spec.Spec.NumberOfInstances,
			"lifecycle":         spec.Spec.Lifecycle,
		},
	}
	patchBytes, err := json.Marshal(patch)
	if err != nil {
		return nil, fmt.Errorf("could not marshal lifecycle spec patch: %w", err)
	}

	updated, err := c.KubeClient.PatchPostgresCR(c.clusterName(), patchBytes)
	if err != nil {
		return nil, fmt.Errorf("could not update spec for lifecycle action: %w", err)
	}

	updated, err = c.updateLifecycleStatus(updated, spec.Status.PostgresClusterStatus,
		spec.Status.PreviousNumberOfInstances, spec.Status.PreviousPoolerInstances)
	if err != nil {
		return nil, fmt.Errorf("could not set status for lifecycle action: %w", err)
	}

	c.setSpec(updated)
	return updated, nil
}

func (c *Cluster) updateLifecycleStatus(
	pg *cpov1.Postgresql,
	status string,
	previousInstances int32,
	previousPoolers map[string]int32,
) (*cpov1.Postgresql, error) {
	pg.Status.PostgresClusterStatus = status
	pg.Status.PreviousNumberOfInstances = previousInstances
	pg.Status.PreviousPoolerInstances = cloneInt32Map(previousPoolers)

	updated, err := c.KubeClient.UpdatePostgresStatus(c.clusterName(), pg)
	if err == nil {
		return updated, nil
	}
	if !k8serrors.IsConflict(err) {
		return nil, err
	}

	// A concurrent status write changed the resourceVersion. Re-fetch and retry
	// once with the desired lifecycle fields.
	latest, getErr := c.getLatestPostgres()
	if getErr != nil {
		return nil, err
	}
	latest.Status.PostgresClusterStatus = status
	latest.Status.PreviousNumberOfInstances = previousInstances
	latest.Status.PreviousPoolerInstances = cloneInt32Map(previousPoolers)
	updated, err = c.KubeClient.UpdatePostgresStatus(c.clusterName(), latest)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (c *Cluster) getLatestPostgres() (*cpov1.Postgresql, error) {
	return c.KubeClient.PostgresqlsGetter.Postgresqls(c.Namespace).Get(
		context.TODO(), c.Name, metav1.GetOptions{})
}

// initiateHibernate prepares the cluster for hibernation. It returns an error
// only for conditions that would make the stop unsafe (for example a PVC
// retention policy that would delete data when scaling to zero).
func (c *Cluster) initiateHibernate(spec *cpov1.Postgresql) error {
	if err := c.ensureStatefulSetRetainsPVCs(); err != nil {
		return fmt.Errorf("refusing to hibernate: could not ensure statefulset retains PVCs: %w", err)
	}

	previous := spec.Status.PreviousNumberOfInstances
	if spec.Spec.NumberOfInstances > 0 {
		previous = spec.Spec.NumberOfInstances
	}
	if previous == 0 {
		previous = getPreviousInstancesAnnotation(spec)
	}

	if previous > 0 {
		spec.Status.PreviousNumberOfInstances = previous
		setPreviousInstancesAnnotation(spec, previous)
	} else {
		c.logger.Warningf("[lifecycle] initiating hibernate without a known previous replica count")
	}

	spec.Spec.NumberOfInstances = 0
	spec.Status.PostgresClusterStatus = cpov1.ClusterStatusStopping

	if err := c.scalePoolerDown(spec); err != nil {
		c.logger.Warningf("[lifecycle] failed to scale pooler during hibernate: %v", err)
	}
	if err := c.suspendBackupJobs(); err != nil {
		c.logger.Warningf("[lifecycle] failed to suspend backup jobs during hibernate: %v", err)
	}

	c.logger.Infof("[lifecycle] initiating hibernate: stored previousNumberOfInstances=%d", previous)
	return nil
}

// initiateWakeUp prepares the cluster for wake-up.
func (c *Cluster) initiateWakeUp(spec *cpov1.Postgresql) error {
	if spec.Status.PreviousNumberOfInstances > 0 {
		spec.Spec.NumberOfInstances = spec.Status.PreviousNumberOfInstances
	} else if previous := getPreviousInstancesAnnotation(spec); previous > 0 {
		spec.Spec.NumberOfInstances = previous
	} else if spec.Spec.NumberOfInstances <= 0 {
		c.logger.Warningf("[lifecycle] cluster is waking up but there is no previous replica count to restore")
	}

	spec.Status.PostgresClusterStatus = cpov1.ClusterStatusUpdating

	if err := c.scalePoolerUp(spec); err != nil {
		c.logger.Warningf("[lifecycle] failed to scale pooler during wake-up: %v", err)
	}
	if err := c.resumeBackupJobs(); err != nil {
		c.logger.Warningf("[lifecycle] failed to resume backup jobs during wake-up: %v", err)
	}

	clearPreviousInstancesAnnotation(spec)
	spec.Status.PreviousNumberOfInstances = 0
	spec.Status.PreviousPoolerInstances = nil
	c.logger.Infof("[lifecycle] initiating wake-up: restoring numberOfInstances=%d", spec.Spec.NumberOfInstances)
	return nil
}

// completeStoppingTransition waits for the StatefulSet pods to terminate and
// persists the Stopped status.
func (c *Cluster) completeStoppingTransition(_ *cpov1.Postgresql) error {
	latest, err := c.getLatestPostgres()
	if err != nil {
		return fmt.Errorf("could not refresh postgresql before completing stop: %w", err)
	}

	if err := c.ensureStatefulSetRetainsPVCs(); err != nil {
		c.logger.Warningf("[lifecycle] could not ensure PVC retention while stopping: %v", err)
	}
	if err := c.scalePoolerDown(latest); err != nil {
		c.logger.Warningf("[lifecycle] failed to scale pooler during stop completion: %v", err)
	}
	if err := c.suspendBackupJobs(); err != nil {
		c.logger.Warningf("[lifecycle] failed to suspend backup jobs during stop completion: %v", err)
	}

	if err := c.waitStatefulsetPodsGone(); err != nil {
		return fmt.Errorf("could not wait for pods to terminate: %w", err)
	}

	latest.Status.PostgresClusterStatus = cpov1.ClusterStatusStopped
	if latest.Status.PreviousNumberOfInstances == 0 {
		if previous := getPreviousInstancesAnnotation(latest); previous > 0 {
			latest.Status.PreviousNumberOfInstances = previous
		}
	}

	updated, err := c.updateLifecycleStatus(latest, cpov1.ClusterStatusStopped,
		latest.Status.PreviousNumberOfInstances, latest.Status.PreviousPoolerInstances)
	if err != nil {
		return fmt.Errorf("could not persist stopped status: %w", err)
	}

	c.setSpec(updated)
	c.logger.Info("[lifecycle] stopping completed: cluster is stopped")
	return nil
}

// completeWakeUp waits for the cluster to become ready and persists Running.
func (c *Cluster) completeWakeUp(_ *cpov1.Postgresql) error {
	if err := c.waitStatefulsetPodsReady(); err != nil {
		return fmt.Errorf("cluster did not become ready after wake-up: %w", err)
	}
	if err := c.waitForLeader(lifecycleLeaderWaitTimeout); err != nil {
		return fmt.Errorf("patroni leader did not become ready after wake-up: %w", err)
	}

	latest, err := c.getLatestPostgres()
	if err != nil {
		return fmt.Errorf("could not refresh postgresql before completing wake-up: %w", err)
	}

	if err := c.resumeBackupJobs(); err != nil {
		c.logger.Warningf("[lifecycle] failed to resume backup jobs during wake completion: %v", err)
	}
	if err := c.scalePoolerUp(latest); err != nil {
		c.logger.Warningf("[lifecycle] failed to scale pooler during wake completion: %v", err)
	}

	clearPreviousInstancesAnnotation(latest)
	latest.Status.PreviousPoolerInstances = nil
	latest.Status.PreviousNumberOfInstances = 0
	latest.Status.PostgresClusterStatus = cpov1.ClusterStatusRunning

	// Use a patch for the annotation removal, then write the status using the
	// returned object's fresh resourceVersion.
	annotationPatch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{%q:null}}}`, lifecyclePreviousInstancesAnnotation))
	patched, err := c.KubeClient.PatchPostgresCR(c.clusterName(), annotationPatch)
	if err != nil {
		return fmt.Errorf("could not clear previous-instances annotation: %w", err)
	}

	updated, err := c.updateLifecycleStatus(patched, cpov1.ClusterStatusRunning, 0, nil)
	if err != nil {
		return fmt.Errorf("could not persist running status after wake-up: %w", err)
	}

	c.setSpec(updated)
	c.logger.Info("[lifecycle] wake-up completed: cluster is running")
	return nil
}

// ensureStatefulSetRetainsPVCs protects data from a `when_scaled: delete`
// retention policy before the StatefulSet is scaled to zero.
func (c *Cluster) ensureStatefulSetRetainsPVCs() error {
	sts, err := c.KubeClient.StatefulSets(c.Namespace).Get(
		context.TODO(), c.statefulSetName(), metav1.GetOptions{})
	if err != nil {
		if k8sutil.ResourceNotFound(err) {
			return nil
		}
		return err
	}

	policy := sts.Spec.PersistentVolumeClaimRetentionPolicy
	if policy == nil || policy.WhenScaled == appsv1.RetainPersistentVolumeClaimRetentionPolicyType {
		return nil
	}

	patch := []byte(`{"spec":{"persistentVolumeClaimRetentionPolicy":{"whenScaled":"Retain"}}}`)
	if _, err := c.KubeClient.StatefulSets(c.Namespace).Patch(
		context.TODO(), c.statefulSetName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return err
	}
	c.Statefulset = nil
	return nil
}

func cloneInt32Map(src map[string]int32) map[string]int32 {
	if src == nil {
		return nil
	}
	dst := make(map[string]int32, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func getPreviousInstancesAnnotation(spec *cpov1.Postgresql) int32 {
	if spec.Annotations == nil {
		return 0
	}
	raw, ok := spec.Annotations[lifecyclePreviousInstancesAnnotation]
	if !ok || raw == "" {
		return 0
	}
	value, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || value <= 0 {
		return 0
	}
	return int32(value)
}

func setPreviousInstancesAnnotation(spec *cpov1.Postgresql, previous int32) {
	if previous <= 0 {
		return
	}
	if spec.Annotations == nil {
		spec.Annotations = make(map[string]string)
	}
	spec.Annotations[lifecyclePreviousInstancesAnnotation] = strconv.FormatInt(int64(previous), 10)
}

func clearPreviousInstancesAnnotation(spec *cpov1.Postgresql) {
	if spec.Annotations == nil {
		return
	}
	delete(spec.Annotations, lifecyclePreviousInstancesAnnotation)
}

// scalePoolerDown scales all pooler deployments to 0, storing their previous
// replica counts in status.PreviousPoolerInstances.
func (c *Cluster) scalePoolerDown(spec *cpov1.Postgresql) error {
	var errs []error
	for _, role := range []PostgresRole{Master, Replica} {
		replicas, found, err := c.getPoolerReplicas(role)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !found {
			continue
		}
		if replicas > 0 {
			if spec.Status.PreviousPoolerInstances == nil {
				spec.Status.PreviousPoolerInstances = make(map[string]int32)
			}
			spec.Status.PreviousPoolerInstances[string(role)] = replicas
			if err := c.patchPoolerReplicas(role, 0); err != nil {
				errs = append(errs, err)
				continue
			}
			c.logger.Infof("[lifecycle] pooler %s scaled to 0 (was %d)", role, replicas)
		}
	}
	return errors.Join(errs...)
}

// scalePoolerUp restores pooler deployments from status.PreviousPoolerInstances.
// If a previous count is missing (for example after an operator restart), the
// configured desired replica count is used as a fallback.
func (c *Cluster) scalePoolerUp(spec *cpov1.Postgresql) error {
	var errs []error
	for _, role := range []PostgresRole{Master, Replica} {
		replicas, hasPrevious := spec.Status.PreviousPoolerInstances[string(role)]
		if !hasPrevious {
			current, found, err := c.getPoolerReplicas(role)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !found || current > 0 {
				continue
			}
			replicas = c.desiredPoolerReplicas(role)
		}
		if replicas <= 0 {
			continue
		}
		if err := c.patchPoolerReplicas(role, replicas); err != nil {
			errs = append(errs, err)
			continue
		}
		c.logger.Infof("[lifecycle] pooler %s scaled to %d", role, replicas)
	}
	return errors.Join(errs...)
}

func (c *Cluster) getPoolerReplicas(role PostgresRole) (int32, bool, error) {
	deployment, err := c.KubeClient.Deployments(c.Namespace).Get(
		context.TODO(), c.connectionPoolerName(role), metav1.GetOptions{})
	if err != nil {
		if k8sutil.ResourceNotFound(err) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("could not get pooler deployment for %s: %w", role, err)
	}
	if deployment.Spec.Replicas == nil {
		return 0, true, nil
	}
	return *deployment.Spec.Replicas, true, nil
}

func (c *Cluster) desiredPoolerReplicas(role PostgresRole) int32 {
	if role == Master && !needMasterConnectionPoolerWorker(&c.Spec) {
		return 0
	}
	if role == Replica && !needReplicaConnectionPoolerWorker(&c.Spec) {
		return 0
	}
	if c.Spec.ConnectionPooler != nil && c.Spec.ConnectionPooler.NumberOfInstances != nil {
		return *c.Spec.ConnectionPooler.NumberOfInstances
	}
	if c.OpConfig.ConnectionPooler.NumberOfInstances != nil {
		return *c.OpConfig.ConnectionPooler.NumberOfInstances
	}
	return 1
}

func (c *Cluster) patchPoolerReplicas(role PostgresRole, replicas int32) error {
	_, err := c.KubeClient.Deployments(c.Namespace).Get(
		context.TODO(), c.connectionPoolerName(role), metav1.GetOptions{})
	if err != nil {
		if k8sutil.ResourceNotFound(err) {
			return nil
		}
		return fmt.Errorf("could not get pooler deployment for %s: %w", role, err)
	}

	patchData := fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas)
	_, err = c.KubeClient.Deployments(c.Namespace).Patch(
		context.TODO(), c.connectionPoolerName(role), types.MergePatchType, []byte(patchData), metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("could not patch pooler deployment %s replicas: %w", role, err)
	}
	return nil
}

// suspendBackupJobs suspends logical and pgBackRest backup CronJobs.
func (c *Cluster) suspendBackupJobs() error {
	return c.setBackupJobsSuspended(true)
}

// resumeBackupJobs resumes logical and pgBackRest backup CronJobs.
func (c *Cluster) resumeBackupJobs() error {
	return c.setBackupJobsSuspended(false)
}

func (c *Cluster) setBackupJobsSuspended(suspend bool) error {
	var errs []error
	if c.Spec.EnableLogicalBackup {
		if err := c.setCronJobSuspended(c.getLogicalBackupJobName(), suspend); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Spec.Backup != nil && c.Spec.Backup.Pgbackrest != nil {
		for _, repo := range c.Spec.Backup.Pgbackrest.Repos {
			for backupType := range repo.Schedule {
				if err := c.setCronJobSuspended(c.getPgbackrestJobName(repo.Name, backupType), suspend); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (c *Cluster) setCronJobSuspended(name string, suspend bool) error {
	_, err := c.KubeClient.CronJobsGetter.CronJobs(c.Namespace).Get(
		context.TODO(), name, metav1.GetOptions{})
	if err != nil {
		if k8sutil.ResourceNotFound(err) {
			return nil
		}
		return fmt.Errorf("could not get cronjob %s: %w", name, err)
	}

	patchData := fmt.Sprintf(`{"spec":{"suspend":%t}}`, suspend)
	_, err = c.KubeClient.CronJobsGetter.CronJobs(c.Namespace).Patch(
		context.TODO(), name, types.MergePatchType, []byte(patchData), metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("could not set cronjob %s suspend=%t: %w", name, suspend, err)
	}
	return nil
}
