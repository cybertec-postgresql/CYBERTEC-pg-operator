package cluster

import (
	"encoding/json"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/constants"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
)

const (
	restoreTestClusterName = "acid-restore-test"
	restoreTestNamespace   = "default"
	restoreTestID          = "restore-1"
	restoreTestNameLabel   = "restore-test-cluster-name"
	restoreTestRoleLabel   = "restore-test-role"
)

// newRestoreTestCluster simulates an operator restart during a restore: a restore configmap is present for the
// current restore ID, but the cluster object has no cached statefulset. The statefulset is only present in the
// fake API when withStatefulSet is true.
func newRestoreTestCluster(t *testing.T, withStatefulSet bool) (*Cluster, *cpov1.Postgresql) {
	t.Helper()

	pgSpec := &cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{Name: restoreTestClusterName, Namespace: restoreTestNamespace},
		Spec: cpov1.PostgresSpec{
			NumberOfInstances: 1,
			Backup: &cpov1.Backup{
				Pgbackrest: &cpov1.Pgbackrest{
					Restore: cpov1.Restore{ID: restoreTestID},
				},
			},
		},
	}

	restoreSpec, err := json.Marshal(pgSpec.Spec.Backup.Pgbackrest.Restore)
	if err != nil {
		t.Fatalf("could not marshal restore spec: %v", err)
	}
	restoreCM := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:        restoreTestClusterName + "-pgbackrest-restore",
			Namespace:   restoreTestNamespace,
			Annotations: map[string]string{restoreSpecAnnotation: string(restoreSpec)},
		},
		Data: map[string]string{"restore_enable": "true", "restore_id": restoreTestID},
	}

	// pod-0 is already ready, so the restore does not need to wait for it.
	pod0 := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      restoreTestClusterName + "-0",
			Namespace: restoreTestNamespace,
			Labels: map[string]string{
				restoreTestNameLabel:                     restoreTestClusterName,
				"member.cpo.opensource.cybertec.at/type": string(TYPE_POSTGRESQL),
				restoreTestRoleLabel:                     string(Master),
			},
		},
		Status: v1.PodStatus{
			ContainerStatuses: []v1.ContainerStatus{
				{Name: constants.PostgresContainerName, Ready: true},
			},
		},
	}

	objects := []runtime.Object{restoreCM, pod0}
	if withStatefulSet {
		replicas := int32(1)
		objects = append(objects, &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: restoreTestClusterName, Namespace: restoreTestNamespace},
			Spec:       appsv1.StatefulSetSpec{Replicas: &replicas},
		})
	}

	clientSet := fake.NewSimpleClientset(objects...)
	acidClientSet := fakecpov1.NewSimpleClientset(pgSpec)
	kubeClient := k8sutil.KubernetesClient{
		PodsGetter:         clientSet.CoreV1(),
		ConfigMapsGetter:   clientSet.CoreV1(),
		StatefulSetsGetter: clientSet.AppsV1(),
		PostgresqlsGetter:  acidClientSet.CpoV1(),
	}

	cfg := Config{
		OpConfig: config.Config{
			ClusterNameLabel:      restoreTestNameLabel,
			PodRoleLabel:          restoreTestRoleLabel,
			ResourceCheckInterval: time.Millisecond,
			ResourceCheckTimeout:  time.Second,
		},
	}
	c := New(cfg, kubeClient, *pgSpec, logger, record.NewFakeRecorder(10))
	c.RestoreCM = restoreCM

	return c, pgSpec
}

func TestProcessRestoreLoadsMissingStatefulSet(t *testing.T) {
	t.Run("statefulset is loaded when not cached in the cluster object", func(t *testing.T) {
		c, pgSpec := newRestoreTestCluster(t, true)
		if c.Statefulset != nil {
			t.Fatalf("precondition failed: expected no cached statefulset")
		}

		if err := c.processRestore(pgSpec); err != nil {
			t.Fatalf("processRestore returned unexpected error: %v", err)
		}
		if c.Statefulset == nil {
			t.Fatalf("expected statefulset to be loaded during restore")
		}
		if c.Statefulset.Name != restoreTestClusterName {
			t.Errorf("loaded statefulset name: got %q, want %q", c.Statefulset.Name, restoreTestClusterName)
		}
	})

	t.Run("missing statefulset returns an error instead of panicking", func(t *testing.T) {
		c, pgSpec := newRestoreTestCluster(t, false)

		if err := c.processRestore(pgSpec); err == nil {
			t.Fatalf("expected error when statefulset cannot be loaded, got nil")
		}
		if c.Statefulset != nil {
			t.Errorf("expected no statefulset to be cached after failed load")
		}
	})
}
