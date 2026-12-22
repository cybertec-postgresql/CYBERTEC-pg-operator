package cluster

import (
	"context"
	"testing"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// Adding or removing a pvc repository changes the number of volumeClaimTemplates of the repo host. The comparison must
// report a replacement for both directions and must not read past the end of the shorter list.
func TestSyncRepoHostWithChangedNumberOfRepos(t *testing.T) {
	backup := func(names ...string) *cpov1.Backup {
		b := &cpov1.Backup{Pgbackrest: &cpov1.Pgbackrest{Image: "pgbackrest"}}
		for _, n := range names {
			b.Pgbackrest.Repos = append(b.Pgbackrest.Repos, cpov1.Repo{Name: n, Storage: "pvc", Volume: cpov1.Volume{Size: "5Gi"}})
		}
		return b
	}

	for _, tt := range []struct {
		name          string
		before, after []string
	}{
		{"last repo removed", []string{"repo1", "repo2"}, []string{"repo1"}},
		{"first repo removed", []string{"repo1", "repo2"}, []string{"repo2"}},
		{"repo added", []string{"repo1"}, []string{"repo1", "repo2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clientSet := fake.NewSimpleClientset()
			client := k8sutil.KubernetesClient{
				PersistentVolumeClaimsGetter: clientSet.CoreV1(),
				PodsGetter:                   clientSet.CoreV1(),
				SecretsGetter:                clientSet.CoreV1(),
				ConfigMapsGetter:             clientSet.CoreV1(),
				ServicesGetter:               clientSet.CoreV1(),
				EndpointsGetter:              clientSet.CoreV1(),
				StatefulSetsGetter:           clientSet.AppsV1(),
				PostgresqlsGetter:            fakecpov1.NewSimpleClientset().CpoV1(),
			}
			cluster := New(Config{OpConfig: config.Config{
				PodManagementPolicy: "ordered_ready",
				Resources: config.Resources{
					ClusterLabels:         map[string]string{"application": "cpo"},
					ClusterNameLabel:      "cluster-name",
					PodRoleLabel:          "role",
					DefaultCPURequest:     "1",
					DefaultCPULimit:       "1",
					DefaultMemoryRequest:  "1Gi",
					DefaultMemoryLimit:    "1Gi",
					MinInstances:          -1,
					MaxInstances:          -1,
					ResourceCheckInterval: time.Millisecond,
					ResourceCheckTimeout:  10 * time.Millisecond,
				},
			}}, client, cpov1.Postgresql{
				ObjectMeta: metav1.ObjectMeta{Name: "acid-test", Namespace: "default"},
				Spec:       cpov1.PostgresSpec{Volume: cpov1.Volume{Size: "10Gi"}, Backup: backup(tt.before...)},
			}, logger, eventRecorder)

			assert.NoError(t, cluster.syncPgbackrestRepoHostConfig(&cluster.Spec))
			cluster.Spec.Backup = backup(tt.after...)
			assert.NoError(t, cluster.syncPgbackrestRepoHostConfig(&cluster.Spec))

			sts, err := clientSet.AppsV1().StatefulSets("default").Get(context.TODO(), cluster.getPgbackrestRepoHostName(), metav1.GetOptions{})
			assert.NoError(t, err)
			assert.Len(t, sts.Spec.VolumeClaimTemplates, len(tt.after))
		})
	}
}
