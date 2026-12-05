package cluster

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/constants"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
)

const restoreTestNamespace = "default"

func restoreTestPod(c *Cluster, name, role string) *v1.Pod {
	labels := c.labelsSet(false)
	podLabels := map[string]string{c.OpConfig.PodRoleLabel: role}
	for k, v := range labels {
		podLabels[k] = v
	}
	return &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: restoreTestNamespace, Labels: podLabels},
		Status:     v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{{Name: constants.PostgresContainerName, Ready: true}}},
	}
}

func claimNames(t *testing.T, clientSet *fake.Clientset) []string {
	claims, err := clientSet.CoreV1().PersistentVolumeClaims(restoreTestNamespace).List(context.TODO(), metav1.ListOptions{})
	require.NoError(t, err)
	names := []string{}
	for _, claim := range claims.Items {
		names = append(names, claim.Name)
	}
	sort.Strings(names)
	return names
}

func TestRestoreRebuildsReplicas(t *testing.T) {
	ctx := context.TODO()
	clientSet := fake.NewSimpleClientset()
	cpoClientSet := fakecpov1.NewSimpleClientset()
	client := k8sutil.KubernetesClient{
		PodsGetter:                   clientSet.CoreV1(),
		ConfigMapsGetter:             clientSet.CoreV1(),
		PersistentVolumeClaimsGetter: clientSet.CoreV1(),
		StatefulSetsGetter:           clientSet.AppsV1(),
		PostgresqlsGetter:            cpoClientSet.CpoV1(),
	}
	pg := cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{Name: "acid-test", Namespace: restoreTestNamespace},
		Spec: cpov1.PostgresSpec{
			NumberOfInstances: 3,
			Backup:            &cpov1.Backup{Pgbackrest: &cpov1.Pgbackrest{Restore: cpov1.Restore{ID: "1", Repo: "repo1"}}},
		},
	}
	_, err := cpoClientSet.CpoV1().Postgresqls(restoreTestNamespace).Create(ctx, &pg, metav1.CreateOptions{})
	require.NoError(t, err)

	c := New(Config{OpConfig: config.Config{
		PodManagementPolicy: "ordered_ready",
		Resources: config.Resources{
			ClusterLabels:         map[string]string{"application": "cpo"},
			ClusterNameLabel:      "cluster-name",
			PodRoleLabel:          "spilo-role",
			ResourceCheckInterval: time.Millisecond,
			ResourceCheckTimeout:  20 * time.Millisecond,
		},
	}}, client, pg, logger, eventRecorder)
	c.Name = pg.Name
	c.Namespace = restoreTestNamespace

	one := int32(1)
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: c.Name, Namespace: restoreTestNamespace},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &one,
			VolumeClaimTemplates: []v1.PersistentVolumeClaim{
				{ObjectMeta: metav1.ObjectMeta{Name: "pgdata"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "pgwal"}},
			},
		},
	}
	c.Statefulset, err = clientSet.AppsV1().StatefulSets(restoreTestNamespace).Create(ctx, sts, metav1.CreateOptions{})
	require.NoError(t, err)

	keep := []string{"pgdata-acid-test-0", "pgdata-acid-test-repo-host-0", "pgdata-other-acid-test-1", "pgdata-acid-test-x-1", "pgwal-acid-test-0"}
	for _, name := range append([]string{"pgdata-acid-test-1", "pgdata-acid-test-2", "pgdata-acid-test-10", "pgwal-acid-test-1"}, keep...) {
		_, err = clientSet.CoreV1().PersistentVolumeClaims(restoreTestNamespace).Create(ctx,
			&v1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	sort.Strings(keep)

	// the restore of the first pod has been recorded and has succeeded
	require.NoError(t, c.syncRestoreConfigMap(&pg.Spec.Backup.Pgbackrest.Restore))
	_, err = clientSet.CoreV1().Pods(restoreTestNamespace).Create(ctx, restoreTestPod(c, "acid-test-0", "master"), metav1.CreateOptions{})
	require.NoError(t, err)

	// the other pods do not exist yet: the restore must not be reported as completed
	err = c.processRestore(&pg)
	assert.ErrorContains(t, err, "waiting for the replicas")
	assert.Equal(t, keep, claimNames(t, clientSet), "only the claims of the replicas are removed")
	cm, err := clientSet.CoreV1().ConfigMaps(restoreTestNamespace).Get(ctx, c.getPgbackrestRestoreConfigmapName(), metav1.GetOptions{})
	require.NoError(t, err, "the restore stays in progress")
	assert.Equal(t, "false", cm.Data[restoreEnableKey])
	assert.Equal(t, int32(3), *c.Statefulset.Spec.Replicas)
	stored, err := cpoClientSet.CpoV1().Postgresqls(restoreTestNamespace).Get(ctx, c.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, stored.Status.RestoreID)

	// the statefulset creates the pods and their new claims, the next sync finishes the restore and keeps the claims
	_, err = clientSet.CoreV1().PersistentVolumeClaims(restoreTestNamespace).Create(ctx,
		&v1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "pgdata-acid-test-1"}}, metav1.CreateOptions{})
	require.NoError(t, err)
	for _, name := range []string{"acid-test-1", "acid-test-2"} {
		_, err = clientSet.CoreV1().Pods(restoreTestNamespace).Create(ctx, restoreTestPod(c, name, "replica"), metav1.CreateOptions{})
		require.NoError(t, err)
	}
	require.NoError(t, c.processRestore(&pg))
	assert.Contains(t, claimNames(t, clientSet), "pgdata-acid-test-1")
	_, err = clientSet.CoreV1().ConfigMaps(restoreTestNamespace).Get(ctx, c.getPgbackrestRestoreConfigmapName(), metav1.GetOptions{})
	assert.Error(t, err, "the restore configmap is removed")
	assert.Equal(t, "1", c.Status.RestoreID)

	// an event queued while the restore was running still carries the old status: the restore must not run again
	require.NoError(t, c.processRestore(&pg))
	_, err = clientSet.CoreV1().ConfigMaps(restoreTestNamespace).Get(ctx, c.getPgbackrestRestoreConfigmapName(), metav1.GetOptions{})
	assert.Error(t, err, "no new restore is recorded")
	assert.Equal(t, int32(3), *c.Statefulset.Spec.Replicas, "the pods are not stopped")
}

func TestDiscardReplicaVolumesWaitsForTheReplicaPods(t *testing.T) {
	clientSet := fake.NewSimpleClientset()
	client := k8sutil.KubernetesClient{
		PersistentVolumeClaimsGetter: clientSet.CoreV1(),
		StatefulSetsGetter:           clientSet.AppsV1(),
	}
	c := New(Config{}, client, cpov1.Postgresql{}, logger, eventRecorder)
	c.Name, c.Namespace = "acid-test", restoreTestNamespace
	three := int32(3)
	sts, err := clientSet.AppsV1().StatefulSets(restoreTestNamespace).Create(context.TODO(),
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: c.Name}, Spec: appsv1.StatefulSetSpec{Replicas: &three}}, metav1.CreateOptions{})
	require.NoError(t, err)
	c.Statefulset = sts

	assert.ErrorContains(t, c.discardReplicaVolumes(), "waiting for the replica pods to stop")
	assert.Equal(t, int32(1), *c.Statefulset.Spec.Replicas)
}

// the primary has to be stopped after the replicas: otherwise one of them takes over during the shutdown
func TestStopClusterStopsThePrimaryLast(t *testing.T) {
	ctx := context.TODO()
	clientSet := fake.NewSimpleClientset()
	client := k8sutil.KubernetesClient{
		PodsGetter:         clientSet.CoreV1(),
		StatefulSetsGetter: clientSet.AppsV1(),
	}
	c := New(Config{OpConfig: config.Config{
		Resources: config.Resources{
			ClusterLabels:          map[string]string{"application": "cpo"},
			ClusterNameLabel:       "cluster-name",
			PodRoleLabel:           "spilo-role",
			ResourceCheckInterval:  time.Millisecond,
			ResourceCheckTimeout:   time.Second,
			PodDeletionWaitTimeout: time.Second,
		},
	}}, client, cpov1.Postgresql{}, logger, eventRecorder)
	c.Name, c.Namespace = "acid-test", restoreTestNamespace

	three := int32(3)
	sts, err := clientSet.AppsV1().StatefulSets(restoreTestNamespace).Create(ctx,
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: c.Name}, Spec: appsv1.StatefulSetSpec{Replicas: &three}}, metav1.CreateOptions{})
	require.NoError(t, err)
	c.Statefulset = sts

	// the primary is not the first pod
	for name, role := range map[string]string{"acid-test-0": "replica", "acid-test-1": "master", "acid-test-2": ""} {
		pod := restoreTestPod(c, name, role)
		pod.Labels["member.cpo.opensource.cybertec.at/type"] = string(TYPE_POSTGRESQL)
		_, err = clientSet.CoreV1().Pods(restoreTestNamespace).Create(ctx, pod, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	var mu sync.Mutex
	steps := []string{}
	done := make(chan struct{})
	defer close(done)
	clientSet.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if action.GetVerb() == "patch" && action.GetResource().Resource == "statefulsets" {
			steps = append(steps, "scale down")
		}
		if del, ok := action.(k8stesting.DeleteAction); ok && action.GetResource().Resource == "pods" {
			steps = append(steps, del.GetName())
			name := spec.NamespacedName{Namespace: restoreTestNamespace, Name: del.GetName()}
			// what the pod informer would report
			go func() {
				for {
					select {
					case <-done:
						return
					case <-time.After(time.Millisecond):
						_ = c.processPodEvent(PodEvent{PodName: types.NamespacedName(name), EventType: PodEventDelete}, false)
					}
				}
			}()
		}
		return false, nil, nil
	})

	require.NoError(t, c.stopCluster())

	require.Len(t, steps, 4)
	assert.ElementsMatch(t, []string{"acid-test-0", "acid-test-2"}, steps[:2], "the replicas are deleted first")
	assert.Equal(t, []string{"scale down", "acid-test-1"}, steps[2:], "the primary is deleted last")
}
