package cluster

import (
	"context"
	"fmt"
	"testing"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
)

var lifecycleLogger = logrus.New().WithField("test", "lifecycle")
var lifecycleEventRecorder = record.NewFakeRecorder(10)

func int32Ptr(i int32) *int32 { return &i }

func newFakeK8sClientForLifecycle() (*k8sutil.KubernetesClient, *fake.Clientset, *fakecpov1.Clientset) {
	clientSet := fake.NewSimpleClientset()
	cpoClientSet := fakecpov1.NewSimpleClientset()

	client := &k8sutil.KubernetesClient{
		DeploymentsGetter:  clientSet.AppsV1(),
		PostgresqlsGetter:  cpoClientSet.CpoV1(),
		StatefulSetsGetter: clientSet.AppsV1(),
		ServicesGetter:     clientSet.CoreV1(),
		SecretsGetter:      clientSet.CoreV1(),
		ConfigMapsGetter:   clientSet.CoreV1(),
		PodsGetter:         clientSet.CoreV1(),
		EndpointsGetter:    clientSet.CoreV1(),
		CronJobsGetter:     clientSet.BatchV1(),
	}

	return client, clientSet, cpoClientSet
}

func lifecycleTestConfig() config.Config {
	return config.Config{
		PodManagementPolicy:     "ordered_ready",
		PodTerminateGracePeriod: 200 * time.Millisecond,
		Resources: config.Resources{
			MinInstances:          -1,
			MaxInstances:          -1,
			ResourceCheckInterval: 10 * time.Millisecond,
		},
		LogicalBackup: config.LogicalBackup{
			LogicalBackupJobPrefix: "logical-backup-",
		},
		PersistentVolumeClaimRetentionPolicy: map[string]string{
			"when_deleted": "retain",
			"when_scaled":  "retain",
		},
	}
}

func newLifecycleCluster(
	client *k8sutil.KubernetesClient,
	status string,
	numberOfInstances int32,
	lifecyclePhase cpov1.LifecyclePhase,
	previousNumberOfInstances int32,
	previousPoolerInstances map[string]int32,
) *Cluster {
	pg := &cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
		Spec: cpov1.PostgresSpec{
			TeamID:            "test-team",
			NumberOfInstances: numberOfInstances,
			Volume:            cpov1.Volume{Size: "1Gi"},
		},
		Status: cpov1.PostgresStatus{
			PostgresClusterStatus:     status,
			PreviousNumberOfInstances: previousNumberOfInstances,
			PreviousPoolerInstances:   previousPoolerInstances,
		},
	}
	if lifecyclePhase != "" {
		pg.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: lifecyclePhase}
	}

	created, err := client.Postgresqls("default").Create(context.TODO(), pg, metav1.CreateOptions{})
	if err != nil {
		panic(fmt.Sprintf("failed to pre-create Postgresql: %v", err))
	}

	return &Cluster{
		Config: Config{
			OpConfig: lifecycleTestConfig(),
		},
		Postgresql:    *created,
		KubeClient:    *client,
		logger:        lifecycleLogger,
		eventRecorder: lifecycleEventRecorder,
	}
}

func TestDetectLifecycleTransition(t *testing.T) {
	tests := []struct {
		name              string
		currentStatus     string
		lifecyclePhase    cpov1.LifecyclePhase
		numberOfInstances int32
		previous          int32
		want              LifecycleAction
	}{
		{"running + stopped -> hibernate", cpov1.ClusterStatusRunning, cpov1.LifecyclePhaseStopped, 3, 0, LifecycleActionHibernate},
		{"updating + stopped -> hibernate", cpov1.ClusterStatusUpdating, cpov1.LifecyclePhaseStopped, 3, 0, LifecycleActionHibernate},
		{"running + cleared -> none", cpov1.ClusterStatusRunning, "", 3, 0, LifecycleActionNone},
		{"stopping + stopped -> none", cpov1.ClusterStatusStopping, cpov1.LifecyclePhaseStopped, 0, 3, LifecycleActionNone},
		{"stopped + stopped -> none", cpov1.ClusterStatusStopped, cpov1.LifecyclePhaseStopped, 0, 3, LifecycleActionNone},
		{"stopped + cleared + previous -> wake", cpov1.ClusterStatusStopped, "", 0, 3, LifecycleActionWakeUp},
		{"stopped + cleared + explicit replicas -> wake", cpov1.ClusterStatusStopped, "", 3, 0, LifecycleActionWakeUp},
		{"running + cleared + previous + zero replicas -> wake", cpov1.ClusterStatusRunning, "", 0, 3, LifecycleActionWakeUp},
		{"running + cleared + replicas -> none", cpov1.ClusterStatusRunning, "", 3, 3, LifecycleActionNone},
		{"stopping + cleared -> no cancellation", cpov1.ClusterStatusStopping, "", 0, 3, LifecycleActionNone},
		{"stopped + cleared without counts -> none", cpov1.ClusterStatusStopped, "", 0, 0, LifecycleActionNone},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var lifecycle *cpov1.LifecycleSpec
			if tt.lifecyclePhase != "" {
				lifecycle = &cpov1.LifecycleSpec{Phase: tt.lifecyclePhase}
			}
			got := detectLifecycleTransition(
				&cpov1.PostgresStatus{PostgresClusterStatus: tt.currentStatus},
				lifecycle,
				tt.numberOfInstances,
				tt.previous,
			)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestInitiateHibernate(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "", 0, nil)

	_, err := clientSet.AppsV1().Deployments("default").Create(context.TODO(), &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: c.connectionPoolerName(Master), Namespace: "default"},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(2)},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	newSpec := c.Postgresql.DeepCopy()
	require.NoError(t, c.initiateHibernate(newSpec))

	assert.Equal(t, int32(0), newSpec.Spec.NumberOfInstances)
	assert.Equal(t, int32(3), newSpec.Status.PreviousNumberOfInstances)
	assert.Equal(t, cpov1.ClusterStatusStopping, newSpec.Status.PostgresClusterStatus)
	assert.Equal(t, "3", newSpec.Annotations[lifecyclePreviousInstancesAnnotation])
	assert.Equal(t, int32(2), newSpec.Status.PreviousPoolerInstances[string(Master)])

	deployment, err := clientSet.AppsV1().Deployments("default").Get(context.TODO(), c.connectionPoolerName(Master), metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, int32(0), *deployment.Spec.Replicas)
}

func TestInitiateWakeUp(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopped, 0, "", 3, map[string]int32{string(Master): 2})
	c.Annotations = map[string]string{lifecyclePreviousInstancesAnnotation: "3"}

	_, err := clientSet.AppsV1().Deployments("default").Create(context.TODO(), &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: c.connectionPoolerName(Master), Namespace: "default"},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(0)},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	newSpec := c.Postgresql.DeepCopy()
	require.NoError(t, c.initiateWakeUp(newSpec))

	assert.Equal(t, int32(3), newSpec.Spec.NumberOfInstances)
	assert.Equal(t, cpov1.ClusterStatusUpdating, newSpec.Status.PostgresClusterStatus)
	assert.Equal(t, int32(0), newSpec.Status.PreviousNumberOfInstances)
	assert.Nil(t, newSpec.Status.PreviousPoolerInstances)
	assert.Empty(t, newSpec.Annotations[lifecyclePreviousInstancesAnnotation])

	deployment, err := clientSet.AppsV1().Deployments("default").Get(context.TODO(), c.connectionPoolerName(Master), metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, int32(2), *deployment.Spec.Replicas)
}

func TestPrepareLifecycleTransitionHibernatePersistsState(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "", 0, nil)

	newSpec := c.Postgresql.DeepCopy()
	newSpec.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	oldSpec := c.Postgresql

	proceed, action, err := c.prepareLifecycleTransition(&newSpec, oldSpec)
	require.NoError(t, err)
	assert.True(t, proceed)
	assert.Equal(t, LifecycleActionHibernate, action)
	assert.Equal(t, cpov1.ClusterStatusStopping, newSpec.Status.PostgresClusterStatus)
	assert.Equal(t, int32(0), newSpec.Spec.NumberOfInstances)
	assert.Equal(t, int32(3), newSpec.Status.PreviousNumberOfInstances)

	persisted, err := client.Postgresqls("default").Get(context.TODO(), "test-cluster", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, cpov1.ClusterStatusStopping, persisted.Status.PostgresClusterStatus)
	assert.Equal(t, int32(3), persisted.Status.PreviousNumberOfInstances)
	assert.Equal(t, int32(0), persisted.Spec.NumberOfInstances)
	assert.Equal(t, "3", persisted.Annotations[lifecyclePreviousInstancesAnnotation])
}

func TestPrepareLifecycleTransitionWakeUpPersistsState(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopped, 0, "", 3, nil)

	newSpec := c.Postgresql.DeepCopy()
	oldSpec := c.Postgresql

	proceed, action, err := c.prepareLifecycleTransition(&newSpec, oldSpec)
	require.NoError(t, err)
	assert.True(t, proceed)
	assert.Equal(t, LifecycleActionWakeUp, action)
	assert.Equal(t, int32(3), newSpec.Spec.NumberOfInstances)
	assert.Equal(t, cpov1.ClusterStatusUpdating, newSpec.Status.PostgresClusterStatus)
	assert.Equal(t, int32(0), newSpec.Status.PreviousNumberOfInstances)
	assert.Nil(t, newSpec.Status.PreviousPoolerInstances)

	persisted, err := client.Postgresqls("default").Get(context.TODO(), "test-cluster", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, int32(3), persisted.Spec.NumberOfInstances)
	assert.Equal(t, cpov1.ClusterStatusUpdating, persisted.Status.PostgresClusterStatus)
	assert.Equal(t, int32(0), persisted.Status.PreviousNumberOfInstances)
	assert.Nil(t, persisted.Status.PreviousPoolerInstances)
}

func TestPrepareLifecycleTransitionStoppedNoOp(t *testing.T) {
	client, _, acidClientSet := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopped, 0, cpov1.LifecyclePhaseStopped, 3, nil)

	writeCalled := false
	acidClientSet.PrependReactor("patch", "postgresqls", func(action k8stesting.Action) (bool, runtime.Object, error) {
		writeCalled = true
		return false, nil, nil
	})

	newSpec := c.Postgresql.DeepCopy()
	oldSpec := c.Postgresql

	proceed, action, err := c.prepareLifecycleTransition(&newSpec, oldSpec)
	require.NoError(t, err)
	assert.False(t, proceed)
	assert.Equal(t, LifecycleActionNone, action)
	assert.False(t, writeCalled)
}

func TestPrepareLifecycleTransitionSpecPatchFails(t *testing.T) {
	client, _, acidClientSet := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "", 0, nil)

	acidClientSet.PrependReactor("patch", "postgresqls", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("api server unavailable")
	})

	newSpec := c.Postgresql.DeepCopy()
	newSpec.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	oldSpec := c.Postgresql

	proceed, action, err := c.prepareLifecycleTransition(&newSpec, oldSpec)
	require.Error(t, err)
	assert.False(t, proceed)
	assert.Equal(t, LifecycleActionHibernate, action)
}

func TestPrepareLifecycleTransitionRecoversLostPreviousCount(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 0, cpov1.LifecyclePhaseStopped, 0, nil)
	c.Annotations = map[string]string{lifecyclePreviousInstancesAnnotation: "3"}

	newSpec := c.Postgresql.DeepCopy()
	oldSpec := c.Postgresql

	proceed, action, err := c.prepareLifecycleTransition(&newSpec, oldSpec)
	require.NoError(t, err)
	assert.True(t, proceed)
	assert.Equal(t, LifecycleActionHibernate, action)
	assert.Equal(t, int32(3), newSpec.Status.PreviousNumberOfInstances)
	assert.Equal(t, "3", newSpec.Annotations[lifecyclePreviousInstancesAnnotation])
}

func TestPrepareLifecycleTransitionRestartsIncompleteStop(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopping, 3, cpov1.LifecyclePhaseStopped, 0, nil)
	c.Annotations = map[string]string{lifecyclePreviousInstancesAnnotation: "3"}

	newSpec := c.Postgresql.DeepCopy()
	oldSpec := c.Postgresql

	proceed, action, err := c.prepareLifecycleTransition(&newSpec, oldSpec)
	require.NoError(t, err)
	assert.True(t, proceed)
	assert.Equal(t, LifecycleActionNone, action)
	assert.Equal(t, int32(0), newSpec.Spec.NumberOfInstances)
	assert.Equal(t, cpov1.ClusterStatusStopping, newSpec.Status.PostgresClusterStatus)
}

func TestShouldBlockLifecycleUpdate(t *testing.T) {
	tests := []struct {
		name          string
		currentStatus string
		phase         cpov1.LifecyclePhase
		wantBlocked   bool
		wantErr       bool
	}{
		{"running allows update", cpov1.ClusterStatusRunning, "", false, false},
		{"stopping blocks update", cpov1.ClusterStatusStopping, cpov1.LifecyclePhaseStopped, true, true},
		{"stopped with phase blocks update", cpov1.ClusterStatusStopped, cpov1.LifecyclePhaseStopped, true, true},
		{"stopped without phase allows wake", cpov1.ClusterStatusStopped, "", false, false},
		{"update failed allows update", cpov1.ClusterStatusUpdateFailed, "", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, _, _ := newFakeK8sClientForLifecycle()
			c := newLifecycleCluster(client, tt.currentStatus, 3, tt.phase, 0, nil)
			newSpec := c.Postgresql.DeepCopy()

			blocked, err := c.shouldBlockLifecycleUpdate(newSpec)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.wantBlocked, blocked)
		})
	}
}

func TestGetNumberOfInstancesAllowsHibernateZero(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 0, cpov1.LifecyclePhaseStopped, 3, nil)
	c.OpConfig.MinInstances = 3

	assert.Equal(t, int32(0), c.getNumberOfInstances(&c.Postgresql.Spec))

	normalSpec := c.Postgresql.Spec.DeepCopy()
	normalSpec.Lifecycle = nil
	normalSpec.NumberOfInstances = 1
	assert.Equal(t, int32(3), c.getNumberOfInstances(normalSpec))
}

func TestEnsureStatefulSetRetainsPVCs(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 1, "", 0, nil)

	_, err := clientSet.AppsV1().StatefulSets("default").Create(context.TODO(), &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
		Spec: appsv1.StatefulSetSpec{
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
				WhenScaled: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
			},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, c.ensureStatefulSetRetainsPVCs())

	sts, err := clientSet.AppsV1().StatefulSets("default").Get(context.TODO(), "test-cluster", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, appsv1.RetainPersistentVolumeClaimRetentionPolicyType, sts.Spec.PersistentVolumeClaimRetentionPolicy.WhenScaled)
}

func TestCompleteStoppingTransitionPersistsStopped(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopping, 0, cpov1.LifecyclePhaseStopped, 3, nil)

	_, err := clientSet.AppsV1().StatefulSets("default").Create(context.TODO(), &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
		Spec:       appsv1.StatefulSetSpec{Replicas: int32Ptr(0)},
		Status:     appsv1.StatefulSetStatus{Replicas: 0},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, c.completeStoppingTransition(nil))

	persisted, err := client.Postgresqls("default").Get(context.TODO(), "test-cluster", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, cpov1.ClusterStatusStopped, persisted.Status.PostgresClusterStatus)
	assert.Equal(t, int32(3), persisted.Status.PreviousNumberOfInstances)
}

func TestUpdateLifecycleStatusPreservesRestoreID(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopping, 0, cpov1.LifecyclePhaseStopped, 3, nil)
	c.Status.RestoreID = "restore-123"

	persisted, err := client.Postgresqls("default").Get(context.TODO(), "test-cluster", metav1.GetOptions{})
	require.NoError(t, err)
	persisted.Status.RestoreID = "restore-123"

	updated, err := c.updateLifecycleStatus(persisted, cpov1.ClusterStatusStopped, 3, nil)
	require.NoError(t, err)
	assert.Equal(t, "restore-123", updated.Status.RestoreID)
	assert.Equal(t, cpov1.ClusterStatusStopped, updated.Status.PostgresClusterStatus)
}

func TestSuspendAndResumeBackupJobs(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "", 0, nil)
	c.Spec.EnableLogicalBackup = true
	c.Spec.Backup = &cpov1.Backup{
		Pgbackrest: &cpov1.Pgbackrest{
			Repos: []cpov1.Repo{{
				Name:     "repo1",
				Schedule: map[string]string{"full": "0 1 * * *"},
			}},
		},
	}

	logicalName := c.getLogicalBackupJobName()
	pgbackrestName := c.getPgbackrestJobName("repo1", "full")
	for _, name := range []string{logicalName, pgbackrestName} {
		_, err := clientSet.BatchV1().CronJobs("default").Create(context.TODO(), &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec:       batchv1.CronJobSpec{Schedule: "0 1 * * *"},
		}, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	require.NoError(t, c.suspendBackupJobs())
	for _, name := range []string{logicalName, pgbackrestName} {
		job, err := clientSet.BatchV1().CronJobs("default").Get(context.TODO(), name, metav1.GetOptions{})
		require.NoError(t, err)
		require.NotNil(t, job.Spec.Suspend)
		assert.True(t, *job.Spec.Suspend)
	}

	require.NoError(t, c.resumeBackupJobs())
	for _, name := range []string{logicalName, pgbackrestName} {
		job, err := clientSet.BatchV1().CronJobs("default").Get(context.TODO(), name, metav1.GetOptions{})
		require.NoError(t, err)
		require.NotNil(t, job.Spec.Suspend)
		assert.False(t, *job.Spec.Suspend)
	}
}

func TestGenerateStatefulSetRetainsPVCsWhenHibernated(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 0, cpov1.LifecyclePhaseStopped, 3, nil)
	c.OpConfig.PersistentVolumeClaimRetentionPolicy["when_scaled"] = "delete"
	c.Spec.PostgresqlParam.PgVersion = "16"
	c.Spec.Resources = &cpov1.Resources{
		ResourceRequests: cpov1.ResourceDescription{CPU: "100m", Memory: "100Mi"},
		ResourceLimits:   cpov1.ResourceDescription{CPU: "100m", Memory: "100Mi"},
	}

	sts, err := c.generateStatefulSet(&c.Spec)
	require.NoError(t, err)
	require.NotNil(t, sts.Spec.PersistentVolumeClaimRetentionPolicy)
	assert.Equal(t, appsv1.RetainPersistentVolumeClaimRetentionPolicyType, sts.Spec.PersistentVolumeClaimRetentionPolicy.WhenScaled)
}

func TestPreScaleDownSkipsZeroReplicas(t *testing.T) {
	c := &Cluster{}
	err := c.preScaleDown(&appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: int32Ptr(0)}})
	require.NoError(t, err)
}
