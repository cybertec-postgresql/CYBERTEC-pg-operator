package cluster

import (
	"context"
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
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"
)

var lifecycleLogger = logrus.New().WithField("test", "lifecycle")
var lifecycleEventRecorder = record.NewFakeRecorder(10)

func newFakeK8sClientForLifecycle() (*k8sutil.KubernetesClient, *fake.Clientset, *fakecpov1.Clientset) {
	clientSet := fake.NewSimpleClientset()
	cpoClientSet := fakecpov1.NewSimpleClientset()

	client := &k8sutil.KubernetesClient{
		DeploymentsGetter:            clientSet.AppsV1(),
		PostgresqlsGetter:            cpoClientSet.CpoV1(),
		StatefulSetsGetter:           clientSet.AppsV1(),
		ServicesGetter:               clientSet.CoreV1(),
		SecretsGetter:                clientSet.CoreV1(),
		ConfigMapsGetter:             clientSet.CoreV1(),
		PodsGetter:                   clientSet.CoreV1(),
		EndpointsGetter:              clientSet.CoreV1(),
		CronJobsGetter:               clientSet.BatchV1(),
		PodDisruptionBudgetsGetter:   clientSet.PolicyV1(),
		PersistentVolumeClaimsGetter: clientSet.CoreV1(),
		PersistentVolumesGetter:      clientSet.CoreV1(),
	}

	return client, clientSet, cpoClientSet
}

func lifecycleTestConfig() config.Config {
	return config.Config{
		PodManagementPolicy:     "ordered_ready",
		PodTerminateGracePeriod: 200 * time.Millisecond,
		StorageResizeMode:       "off",
		EnableDBAccess:          false,
		Resources: config.Resources{
			MinInstances:          -1,
			MaxInstances:          -1,
			ResourceCheckInterval: 10 * time.Millisecond,
			ResourceCheckTimeout:  500 * time.Millisecond,
			ClusterLabels:         map[string]string{"application": "cpo"},
			ClusterNameLabel:      "cluster.cpo.opensource.cybertec.at/name",
			PodRoleLabel:          "member.cpo.opensource.cybertec.at/role",
			DefaultCPURequest:     "300m",
			DefaultCPULimit:       "300m",
			DefaultMemoryRequest:  "300Mi",
			DefaultMemoryLimit:    "300Mi",
		},
		LogicalBackup: config.LogicalBackup{
			LogicalBackupJobPrefix:   "logical-backup-",
			LogicalBackupSchedule:    "30 00 * * *",
			LogicalBackupDockerImage: "logical-backup:latest",
			LogicalBackupProvider:    "s3",
		},
		ConnectionPooler: config.ConnectionPooler{
			NumberOfInstances:                    k8sutil.Int32ToPointer(2),
			Schema:                               "pooler",
			User:                                 "pooler",
			Image:                                "pooler:latest",
			Mode:                                 "transaction",
			MaxDBConnections:                     k8sutil.Int32ToPointer(60),
			ConnectionPoolerDefaultCPURequest:    "100m",
			ConnectionPoolerDefaultCPULimit:      "100m",
			ConnectionPoolerDefaultMemoryRequest: "100Mi",
			ConnectionPoolerDefaultMemoryLimit:   "100Mi",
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
) *Cluster {
	pg := &cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "test-cluster",
			Namespace:   "default",
			Annotations: map[string]string{"customer/annotation": "keep"},
		},
		Spec: cpov1.PostgresSpec{
			TeamID:            "test-team",
			NumberOfInstances: numberOfInstances,
			PostgresqlParam:   cpov1.PostgresqlParam{PgVersion: "16"},
			Volume:            cpov1.Volume{Size: "1Gi"},
		},
		Status: cpov1.PostgresStatus{PostgresClusterStatus: status},
	}
	if lifecyclePhase != "" {
		pg.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: lifecyclePhase}
	}

	created, err := client.Postgresqls("default").Create(context.TODO(), pg, metav1.CreateOptions{})
	if err != nil {
		panic(err)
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

func applyManifestToFake(t *testing.T, client *k8sutil.KubernetesClient, pg *cpov1.Postgresql) {
	t.Helper()
	current, err := client.Postgresqls(pg.Namespace).Get(context.TODO(), pg.Name, metav1.GetOptions{})
	require.NoError(t, err)
	current.Spec = pg.Spec
	current.Annotations = pg.Annotations
	updated, err := client.Postgresqls(pg.Namespace).Update(context.TODO(), current, metav1.UpdateOptions{})
	require.NoError(t, err)
	pg.Status = updated.Status
}

func persistedPostgres(t *testing.T, client *k8sutil.KubernetesClient, c *Cluster) *cpov1.Postgresql {
	t.Helper()
	pg, err := client.Postgresqls(c.Namespace).Get(context.TODO(), c.Name, metav1.GetOptions{})
	require.NoError(t, err)
	return pg
}

func persistedStatus(t *testing.T, client *k8sutil.KubernetesClient, c *Cluster) string {
	t.Helper()
	return persistedPostgres(t, client, c).Status.PostgresClusterStatus
}

func seedStatefulSet(t *testing.T, clientSet *fake.Clientset, c *Cluster, replicas, ready int32) *appsv1.StatefulSet {
	t.Helper()
	sts, err := c.generateStatefulSet(&c.Spec)
	require.NoError(t, err)
	sts.Spec.Replicas = &replicas
	sts.Status = appsv1.StatefulSetStatus{Replicas: replicas, ReadyReplicas: ready}
	if _, err := clientSet.AppsV1().StatefulSets(c.Namespace).Create(context.TODO(), sts, metav1.CreateOptions{}); err != nil {
		existing, getErr := clientSet.AppsV1().StatefulSets(c.Namespace).Get(context.TODO(), sts.Name, metav1.GetOptions{})
		require.NoError(t, getErr)
		existing.Status = sts.Status
		_, updateErr := clientSet.AppsV1().StatefulSets(c.Namespace).Update(context.TODO(), existing, metav1.UpdateOptions{})
		require.NoError(t, updateErr)
		return existing
	}
	return sts
}

func updateStatefulSetStatus(t *testing.T, clientSet *fake.Clientset, c *Cluster, replicas, ready int32) {
	t.Helper()
	sts, err := clientSet.AppsV1().StatefulSets(c.Namespace).Get(context.TODO(), c.statefulSetName(), metav1.GetOptions{})
	require.NoError(t, err)
	sts.Spec.Replicas = &replicas
	sts.Status = appsv1.StatefulSetStatus{Replicas: replicas, ReadyReplicas: ready}
	_, err = clientSet.AppsV1().StatefulSets(c.Namespace).Update(context.TODO(), sts, metav1.UpdateOptions{})
	require.NoError(t, err)
}

func TestGetNumberOfInstancesHibernatedIgnoresMinInstances(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopped, 3, cpov1.LifecyclePhaseStopped)
	c.OpConfig.MinInstances = 5

	assert.Equal(t, int32(0), c.getNumberOfInstances(&c.Spec))

	normalSpec := c.Spec.DeepCopy()
	normalSpec.Lifecycle = nil
	assert.Equal(t, int32(5), c.getNumberOfInstances(normalSpec))
}

func TestGenerateStatefulSetHibernatedRetainsPVCsAndDerivedReplicas(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, cpov1.LifecyclePhaseStopped)
	c.OpConfig.PersistentVolumeClaimRetentionPolicy["when_scaled"] = "delete"
	c.OpConfig.MinInstances = 5

	sts, err := c.generateStatefulSet(&c.Spec)
	require.NoError(t, err)
	require.NotNil(t, sts.Spec.Replicas)
	assert.Equal(t, int32(0), *sts.Spec.Replicas)
	require.NotNil(t, sts.Spec.PersistentVolumeClaimRetentionPolicy)
	assert.Equal(t, appsv1.RetainPersistentVolumeClaimRetentionPolicyType, sts.Spec.PersistentVolumeClaimRetentionPolicy.WhenScaled)

	// Deriving the effective state must not mutate the manifest.
	assert.Equal(t, int32(3), c.Spec.NumberOfInstances)
	assert.Equal(t, cpov1.LifecyclePhaseStopped, c.Spec.Lifecycle.Phase)
	assert.Equal(t, map[string]string{"customer/annotation": "keep"}, c.Annotations)
}

func TestGenerateBackupJobsSuspendDuringHibernation(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, cpov1.LifecyclePhaseStopped)
	c.Spec.EnableLogicalBackup = true
	c.Spec.LogicalBackupSchedule = "0 2 * * *"
	c.Spec.Backup = &cpov1.Backup{
		Pgbackrest: &cpov1.Pgbackrest{
			Image: "pgbackrest:latest",
			Repos: []cpov1.Repo{{
				Name:     "repo1",
				Storage:  "s3",
				Resource: "bucket",
				Schedule: map[string]string{"full": "0 1 * * *"},
			}},
		},
	}

	logical, err := c.generateLogicalBackupJob()
	require.NoError(t, err)
	require.NotNil(t, logical.Spec.Suspend)
	assert.True(t, *logical.Spec.Suspend)

	pgbackrest, err := c.generatePgbackrestJob(&c.Spec, c.Spec.Backup.Pgbackrest, &c.Spec.Backup.Pgbackrest.Repos[0], "full", "0 1 * * *")
	require.NoError(t, err)
	require.NotNil(t, pgbackrest.Spec.Suspend)
	assert.True(t, *pgbackrest.Spec.Suspend)

	c.Spec.Lifecycle = nil

	logical, err = c.generateLogicalBackupJob()
	require.NoError(t, err)
	require.NotNil(t, logical.Spec.Suspend)
	assert.False(t, *logical.Spec.Suspend)

	pgbackrest, err = c.generatePgbackrestJob(&c.Spec, c.Spec.Backup.Pgbackrest, &c.Spec.Backup.Pgbackrest.Repos[0], "full", "0 1 * * *")
	require.NoError(t, err)
	require.NotNil(t, pgbackrest.Spec.Suspend)
	assert.False(t, *pgbackrest.Spec.Suspend)
}

func TestSameLogicalBackupJobComparesSuspend(t *testing.T) {
	base := &batchv1.CronJob{
		Spec: batchv1.CronJobSpec{
			Schedule: "0 1 * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: v1.PodTemplateSpec{
						Spec: v1.PodSpec{
							Containers: []v1.Container{{
								Name:  "logical-backup",
								Image: "logical-backup:1",
								Env:   []v1.EnvVar{{Name: "PG_VERSION", Value: "16"}},
							}},
						},
					},
				},
			},
		},
	}
	unsuspended := false
	suspended := true
	withFalse := base.DeepCopy()
	withFalse.Spec.Suspend = &unsuspended
	withTrue := base.DeepCopy()
	withTrue.Spec.Suspend = &suspended

	match, _ := k8sutil.SameLogicalBackupJob(base, withFalse)
	assert.True(t, match)

	match, _ = k8sutil.SameLogicalBackupJob(withFalse, withTrue)
	assert.False(t, match)
}

func TestSyncLogicalBackupJobUpdatesSuspend(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "")
	c.Spec.EnableLogicalBackup = true
	c.Spec.LogicalBackupSchedule = "0 2 * * *"
	require.NoError(t, c.createLogicalBackupJob())

	job, err := clientSet.BatchV1().CronJobs(c.Namespace).Get(context.TODO(), c.getLogicalBackupJobName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, job.Spec.Suspend)
	assert.False(t, *job.Spec.Suspend)

	c.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	require.NoError(t, c.syncLogicalBackupJob())
	job, err = clientSet.BatchV1().CronJobs(c.Namespace).Get(context.TODO(), c.getLogicalBackupJobName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, job.Spec.Suspend)
	assert.True(t, *job.Spec.Suspend)

	c.Spec.Lifecycle = nil
	require.NoError(t, c.syncLogicalBackupJob())
	job, err = clientSet.BatchV1().CronJobs(c.Namespace).Get(context.TODO(), c.getLogicalBackupJobName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, job.Spec.Suspend)
	assert.False(t, *job.Spec.Suspend)
}

func TestSyncPgbackrestJobUpdatesSuspend(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "")
	c.Spec.Backup = &cpov1.Backup{
		Pgbackrest: &cpov1.Pgbackrest{
			Image: "pgbackrest:latest",
			Repos: []cpov1.Repo{{
				Name:     "repo1",
				Storage:  "s3",
				Resource: "bucket",
				Schedule: map[string]string{"full": "0 1 * * *"},
			}},
		},
	}
	require.NoError(t, c.syncPgbackrestJob(false))

	job, err := clientSet.BatchV1().CronJobs(c.Namespace).Get(context.TODO(), c.getPgbackrestJobName("repo1", "full"), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, job.Spec.Suspend)
	assert.False(t, *job.Spec.Suspend)

	c.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	require.NoError(t, c.syncPgbackrestJob(false))
	job, err = clientSet.BatchV1().CronJobs(c.Namespace).Get(context.TODO(), c.getPgbackrestJobName("repo1", "full"), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, job.Spec.Suspend)
	assert.True(t, *job.Spec.Suspend)

	c.Spec.Lifecycle = nil
	require.NoError(t, c.syncPgbackrestJob(false))
	job, err = clientSet.BatchV1().CronJobs(c.Namespace).Get(context.TODO(), c.getPgbackrestJobName("repo1", "full"), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, job.Spec.Suspend)
	assert.False(t, *job.Spec.Suspend)
}

func TestGenerateConnectionPoolerDeploymentReplicas(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "")
	spec := c.Spec.DeepCopy()

	replicas := func() int32 {
		c.Postgresql.Spec = *spec
		deployment, err := c.generateConnectionPoolerDeployment(&ConnectionPoolerObjects{
			Name:      c.connectionPoolerName(Master),
			Namespace: c.Namespace,
			Role:      Master,
		})
		require.NoError(t, err)
		require.NotNil(t, deployment.Spec.Replicas)
		return *deployment.Spec.Replicas
	}

	assert.Equal(t, int32(2), replicas())

	spec.ConnectionPooler = &cpov1.ConnectionPooler{}
	assert.Equal(t, int32(2), replicas())

	spec.ConnectionPooler.NumberOfInstances = k8sutil.Int32ToPointer(4)
	assert.Equal(t, int32(4), replicas())

	spec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	assert.Equal(t, int32(0), replicas())

	spec.Lifecycle = nil
	spec.ConnectionPooler.NumberOfInstances = k8sutil.Int32ToPointer(-1)
	assert.Equal(t, int32(1), replicas())
	assert.Equal(t, int32(-1), *spec.ConnectionPooler.NumberOfInstances)
}

func TestConnectionPoolerSyncFollowsHibernation(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "")
	c.Spec.ConnectionPooler = &cpov1.ConnectionPooler{NumberOfInstances: k8sutil.Int32ToPointer(2)}
	require.NotNil(t, c.Spec.ConnectionPooler)

	running := *c.Postgresql.DeepCopy()
	_, err := c.syncConnectionPooler(&cpov1.Postgresql{}, &running, nil)
	require.NoError(t, err)
	deployment, err := clientSet.AppsV1().Deployments(c.Namespace).Get(context.TODO(), c.connectionPoolerName(Master), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, deployment.Spec.Replicas)
	assert.Equal(t, int32(2), *deployment.Spec.Replicas)
	assert.False(t, c.ConnectionPooler[Master].LookupFunction)

	stopped := *c.Postgresql.DeepCopy()
	stopped.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	c.setSpec(&stopped)
	lookupCalled := false
	lookup := func(string, string) error {
		lookupCalled = true
		return nil
	}
	_, err = c.syncConnectionPooler(&running, &stopped, lookup)
	require.NoError(t, err)
	deployment, err = clientSet.AppsV1().Deployments(c.Namespace).Get(context.TODO(), c.connectionPoolerName(Master), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, deployment.Spec.Replicas)
	assert.Equal(t, int32(0), *deployment.Spec.Replicas)
	assert.False(t, lookupCalled)
	assert.False(t, c.ConnectionPooler[Master].LookupFunction)

	// A second sync while hibernated must not detect a perpetual replica drift.
	reason, err := c.syncConnectionPooler(&running, &stopped, nil)
	require.NoError(t, err)
	assert.Empty(t, reason)

	woke := *c.Postgresql.DeepCopy()
	woke.Spec.Lifecycle = nil
	c.setSpec(&woke)
	_, err = c.syncConnectionPooler(&stopped, &woke, nil)
	require.NoError(t, err)
	deployment, err = clientSet.AppsV1().Deployments(c.Namespace).Get(context.TODO(), c.connectionPoolerName(Master), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, deployment.Spec.Replicas)
	assert.Equal(t, int32(2), *deployment.Spec.Replicas)
}

func TestHibernationStatusDerivedFromObservedState(t *testing.T) {
	t.Run("missing statefulset and pods is stopped", func(t *testing.T) {
		client, _, _ := newFakeK8sClientForLifecycle()
		c := newLifecycleCluster(client, cpov1.ClusterStatusStopping, 3, cpov1.LifecyclePhaseStopped)
		assert.Equal(t, cpov1.ClusterStatusStopped, c.derivedHibernationStatus())
	})

	t.Run("statefulset still winding down is stopping", func(t *testing.T) {
		client, clientSet, _ := newFakeK8sClientForLifecycle()
		c := newLifecycleCluster(client, cpov1.ClusterStatusStopping, 3, cpov1.LifecyclePhaseStopped)
		seedStatefulSet(t, clientSet, c, 0, 0)
		updateStatefulSetStatus(t, clientSet, c, 1, 0)
		assert.Equal(t, cpov1.ClusterStatusStopping, c.derivedHibernationStatus())
	})

	t.Run("remaining postgres pod is stopping", func(t *testing.T) {
		client, clientSet, _ := newFakeK8sClientForLifecycle()
		c := newLifecycleCluster(client, cpov1.ClusterStatusStopping, 3, cpov1.LifecyclePhaseStopped)
		seedStatefulSet(t, clientSet, c, 0, 0)
		_, err := clientSet.CoreV1().Pods(c.Namespace).Create(context.TODO(), &v1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      c.Name + "-0",
				Namespace: c.Namespace,
				Labels:    c.labelsSetWithType(false, TYPE_POSTGRESQL, false),
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)
		assert.Equal(t, cpov1.ClusterStatusStopping, c.derivedHibernationStatus())
	})

	t.Run("scaled down with no pods is stopped", func(t *testing.T) {
		client, clientSet, _ := newFakeK8sClientForLifecycle()
		c := newLifecycleCluster(client, cpov1.ClusterStatusStopping, 3, cpov1.LifecyclePhaseStopped)
		seedStatefulSet(t, clientSet, c, 0, 0)
		assert.Equal(t, cpov1.ClusterStatusStopped, c.derivedHibernationStatus())
	})
}

func TestWakeStatusTransitions(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopped, 3, "")
	seedStatefulSet(t, clientSet, c, 0, 0)
	updateStatefulSetStatus(t, clientSet, c, 0, 0)

	status, ok := c.wakeStatus(cpov1.ClusterStatusStopped, false, &c.Spec, cpov1.ClusterStatusUpdateFailed, false)
	require.True(t, ok)
	assert.Equal(t, cpov1.ClusterStatusUpdating, status)

	updateStatefulSetStatus(t, clientSet, c, 3, 3)
	status, ok = c.wakeStatus(cpov1.ClusterStatusUpdating, false, &c.Spec, cpov1.ClusterStatusUpdateFailed, false)
	require.True(t, ok)
	assert.Equal(t, cpov1.ClusterStatusRunning, status)

	status, ok = c.wakeStatus(cpov1.ClusterStatusUpdating, false, &c.Spec, cpov1.ClusterStatusUpdateFailed, true)
	require.True(t, ok)
	assert.Equal(t, cpov1.ClusterStatusUpdateFailed, status)

	_, ok = c.wakeStatus(cpov1.ClusterStatusRunning, false, &c.Spec, cpov1.ClusterStatusUpdateFailed, false)
	assert.False(t, ok)

	stoppedSpec := c.Spec.DeepCopy()
	stoppedSpec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	_, ok = c.wakeStatus(cpov1.ClusterStatusStopped, false, stoppedSpec, cpov1.ClusterStatusUpdateFailed, false)
	assert.False(t, ok)
}

func TestUpdateHibernationCycleKeepsManifestAndAnnotationsUnchanged(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 3, "")
	seedStatefulSet(t, clientSet, c, 3, 3)

	originalAnnotations := map[string]string{"customer/annotation": "keep"}

	// Hibernate.
	runningSpec := *c.Postgresql.DeepCopy()
	stoppedSpec := *c.Postgresql.DeepCopy()
	stoppedSpec.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: cpov1.LifecyclePhaseStopped}
	applyManifestToFake(t, client, &stoppedSpec)
	require.NoError(t, c.Update(&runningSpec, &stoppedSpec))

	assert.Equal(t, cpov1.ClusterStatusStopping, persistedStatus(t, client, c))
	assert.Equal(t, int32(3), stoppedSpec.Spec.NumberOfInstances)
	assert.Equal(t, originalAnnotations, stoppedSpec.Annotations)
	assert.Equal(t, int32(0), c.getNumberOfInstances(&c.Spec))

	sts, err := clientSet.AppsV1().StatefulSets(c.Namespace).Get(context.TODO(), c.statefulSetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, sts.Spec.Replicas)
	assert.Equal(t, int32(0), *sts.Spec.Replicas)

	persisted, err := client.Postgresqls(c.Namespace).Get(context.TODO(), c.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, int32(3), persisted.Spec.NumberOfInstances)
	assert.Equal(t, originalAnnotations, persisted.Annotations)

	// Pods are gone on the next observation; the cluster becomes Stopped.
	updateStatefulSetStatus(t, clientSet, c, 0, 0)
	stoppedAgain := *persistedPostgres(t, client, c).DeepCopy()
	require.NoError(t, c.Update(&stoppedSpec, &stoppedAgain))
	assert.Equal(t, cpov1.ClusterStatusStopped, persistedStatus(t, client, c))
	assert.Equal(t, originalAnnotations, stoppedAgain.Annotations)
	assert.Equal(t, int32(3), stoppedAgain.Spec.NumberOfInstances)

	// Wake up by clearing lifecycle.phase.
	wakeSpec := *stoppedAgain.DeepCopy()
	wakeSpec.Spec.Lifecycle = &cpov1.LifecycleSpec{Phase: ""}
	applyManifestToFake(t, client, &wakeSpec)
	require.NoError(t, c.Update(&stoppedAgain, &wakeSpec))

	assert.Equal(t, cpov1.ClusterStatusUpdating, persistedStatus(t, client, c))
	assert.Equal(t, int32(3), wakeSpec.Spec.NumberOfInstances)
	assert.Equal(t, originalAnnotations, wakeSpec.Annotations)

	sts, err = clientSet.AppsV1().StatefulSets(c.Namespace).Get(context.TODO(), c.statefulSetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, sts.Spec.Replicas)
	assert.Equal(t, int32(3), *sts.Spec.Replicas)

	persisted, err = client.Postgresqls(c.Namespace).Get(context.TODO(), c.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, int32(3), persisted.Spec.NumberOfInstances)
	assert.Equal(t, originalAnnotations, persisted.Annotations)

	// A later observation of ready pods completes the wake-up.
	updateStatefulSetStatus(t, clientSet, c, 3, 3)
	wakeDone := *persistedPostgres(t, client, c).DeepCopy()
	require.NoError(t, c.Update(&wakeSpec, &wakeDone))
	assert.Equal(t, cpov1.ClusterStatusRunning, persistedStatus(t, client, c))
	assert.Equal(t, originalAnnotations, wakeDone.Annotations)
	assert.Equal(t, int32(3), wakeDone.Spec.NumberOfInstances)

	persisted, err = client.Postgresqls(c.Namespace).Get(context.TODO(), c.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, int32(3), persisted.Spec.NumberOfInstances)
	assert.Equal(t, originalAnnotations, persisted.Annotations)
}

func TestUpdateAllowsSpecChangesWhileStopped(t *testing.T) {
	client, clientSet, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusStopped, 3, cpov1.LifecyclePhaseStopped)
	c.OpConfig.MinInstances = 5
	seedStatefulSet(t, clientSet, c, 0, 0)

	oldSpec := *c.Postgresql.DeepCopy()
	newSpec := *c.Postgresql.DeepCopy()
	newSpec.Spec.NumberOfInstances = 4
	applyManifestToFake(t, client, &newSpec)

	require.NoError(t, c.Update(&oldSpec, &newSpec))

	assert.Equal(t, cpov1.ClusterStatusStopped, persistedStatus(t, client, c))
	assert.Equal(t, int32(4), c.Spec.NumberOfInstances)
	assert.Equal(t, int32(0), c.getNumberOfInstances(&c.Spec))

	sts, err := clientSet.AppsV1().StatefulSets(c.Namespace).Get(context.TODO(), c.statefulSetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, sts.Spec.Replicas)
	assert.Equal(t, int32(0), *sts.Spec.Replicas)
}
