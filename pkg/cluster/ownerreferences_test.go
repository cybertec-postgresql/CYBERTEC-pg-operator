package cluster

import (
	"fmt"
	"testing"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func newOwnerReferenceTestCluster(enabled bool) *Cluster {
	ownerReferences := util.False()
	if enabled {
		ownerReferences = util.True()
	}

	return New(
		Config{
			OpConfig: config.Config{
				Resources: config.Resources{
					ClusterNameLabel: "cluster.cpo.opensource.cybertec.at/name",
					PodRoleLabel:     "member.cpo.opensource.cybertec.at/role",
				},
				PDBNameFormat:              "postgres-{cluster}-pdb",
				EnablePodDisruptionBudget:  util.True(),
				EnableMasterLoadBalancer:   false,
				EnableReplicaLoadBalancer:  false,
				LogicalBackup:              config.LogicalBackup{LogicalBackupSchedule: "0 1 * * *"},
				EnableOwnerReferences:      ownerReferences,
				EnableCrossNamespaceSecret: true,
			},
		},
		k8sutil.NewMockKubernetesClient(),
		cpov1.Postgresql{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
				UID:       "test-cluster-uid",
			},
			Spec: cpov1.PostgresSpec{
				TeamID:            "test-team",
				NumberOfInstances: 3,
			},
		},
		logger,
		eventRecorder,
	)
}

func TestOwnerReferencesGate(t *testing.T) {
	cluster := newOwnerReferenceTestCluster(true)

	references := cluster.ownerReferences()
	require.Len(t, references, 1)
	assert.Equal(t, "test-cluster", references[0].Name)
	assert.Equal(t, "test-cluster-uid", string(references[0].UID))
	assert.Equal(t, "postgresql", references[0].Kind)

	service := cluster.generateService(Master, &cluster.Spec)
	assert.Equal(t, references, service.OwnerReferences)

	endpoint := cluster.generateEndpoint(Master, nil)
	assert.Equal(t, references, endpoint.OwnerReferences)

	pdb := cluster.generatePodDisruptionBudget()
	assert.Equal(t, references, pdb.OwnerReferences)

	cluster.OpConfig.EnableOwnerReferences = util.False()
	assert.Empty(t, cluster.ownerReferences())
	assert.Empty(t, cluster.generateService(Master, &cluster.Spec).OwnerReferences)
	assert.Empty(t, cluster.generateEndpoint(Master, nil).OwnerReferences)
	assert.Empty(t, cluster.generatePodDisruptionBudget().OwnerReferences)
}

func TestOwnerReferencesForUserSecrets(t *testing.T) {
	tests := []struct {
		name                  string
		enableOwnerReferences *bool
		enableSecretsDeletion *bool
		crossNamespaceSecret  bool
		userNamespace         string
		wantOwnerReferences   bool
	}{
		{
			name:                  "owner references enabled, secrets deletion enabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.True(),
			userNamespace:         "default",
			wantOwnerReferences:   true,
		},
		{
			name:                  "owner references enabled, secrets deletion disabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.False(),
			userNamespace:         "default",
			wantOwnerReferences:   false,
		},
		{
			name:                  "owner references enabled, secrets deletion unset (default true)",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: nil,
			userNamespace:         "default",
			wantOwnerReferences:   true,
		},
		{
			name:                  "owner references disabled, secrets deletion enabled",
			enableOwnerReferences: util.False(),
			enableSecretsDeletion: util.True(),
			userNamespace:         "default",
			wantOwnerReferences:   false,
		},
		{
			name:                  "owner references disabled, secrets deletion disabled",
			enableOwnerReferences: util.False(),
			enableSecretsDeletion: util.False(),
			userNamespace:         "default",
			wantOwnerReferences:   false,
		},
		{
			name:                  "cross-namespace secret, owner references and secrets deletion enabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.True(),
			crossNamespaceSecret:  true,
			userNamespace:         "other",
			wantOwnerReferences:   false,
		},
		{
			name:                  "cross-namespace secret, owner references enabled and secrets deletion disabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.False(),
			crossNamespaceSecret:  true,
			userNamespace:         "other",
			wantOwnerReferences:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := newOwnerReferenceTestCluster(true)
			cluster.OpConfig.EnableOwnerReferences = tt.enableOwnerReferences
			cluster.OpConfig.EnableSecretsDeletion = tt.enableSecretsDeletion
			cluster.OpConfig.EnableCrossNamespaceSecret = tt.crossNamespaceSecret

			secret := cluster.generateSingleUserSecret(tt.userNamespace, spec.PgUser{
				Name:      "test-user",
				Namespace: tt.userNamespace,
				Password:  "password",
			})
			require.NotNil(t, secret)

			if tt.wantOwnerReferences {
				references := cluster.ownerReferences()
				require.Len(t, references, 1)
				assert.Equal(t, references, secret.OwnerReferences)
			} else {
				assert.Empty(t, secret.OwnerReferences)
			}
		})
	}
}

func TestSyncLogicalBackupJobOwnerReferenceUpdateError(t *testing.T) {
	cluster := newOwnerReferenceTestCluster(true)
	cluster.OpConfig.LogicalBackup = config.LogicalBackup{
		LogicalBackupJobPrefix: "logical-backup-",
		LogicalBackupSchedule:  "0 1 * * *",
	}
	cluster.OpConfig.Resources.DefaultCPURequest = "100m"
	cluster.OpConfig.Resources.DefaultCPULimit = "1"
	cluster.OpConfig.Resources.DefaultMemoryRequest = "100Mi"
	cluster.OpConfig.Resources.DefaultMemoryLimit = "500Mi"

	jobName := cluster.getLogicalBackupJobName()
	existingJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: cluster.Namespace,
		},
	}
	clientset := fake.NewSimpleClientset(existingJob)
	clientset.PrependReactor("update", "cronjobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("forced update error")
	})
	cluster.KubeClient = k8sutil.KubernetesClient{
		CronJobsGetter: clientset.BatchV1(),
	}

	err := cluster.syncLogicalBackupJob()
	require.Error(t, err)
	assert.Contains(t, err.Error(), jobName)
	assert.Contains(t, err.Error(), "could not update owner references for logical backup job")
}

func TestOwnerReferencesForPgbackrestCronJob(t *testing.T) {
	cluster := newOwnerReferenceTestCluster(true)
	cluster.Spec.Backup = &cpov1.Backup{
		Pgbackrest: &cpov1.Pgbackrest{
			Image: "example/pgbackrest:latest",
			Repos: []cpov1.Repo{{
				Name:    "repo1",
				Storage: "s3",
			}},
		},
	}

	repo := &cluster.Spec.Backup.Pgbackrest.Repos[0]
	cronJob, err := cluster.generatePgbackrestJob(&cluster.Spec, cluster.Spec.Backup.Pgbackrest, repo, "full", "0 1 * * *")
	require.NoError(t, err)
	assert.Equal(t, cluster.ownerReferences(), cronJob.OwnerReferences)

	cluster.OpConfig.EnableOwnerReferences = util.False()
	cronJob, err = cluster.generatePgbackrestJob(&cluster.Spec, cluster.Spec.Backup.Pgbackrest, repo, "full", "0 1 * * *")
	require.NoError(t, err)
	assert.Empty(t, cronJob.OwnerReferences)
}
