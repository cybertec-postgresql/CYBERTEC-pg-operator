package cluster

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
)

// A sync that returns an error must end in SyncFailed, also when later steps succeed.
func TestFailedSyncIsReportedInStatus(t *testing.T) {
	c, clientSet := newRepoHostTestCluster("db", nil)
	c.KubeClient.PodDisruptionBudgetsGetter = clientSet.PolicyV1()
	c.KubeClient.CronJobsGetter = clientSet.BatchV1()
	c.OpConfig.SecretNameTemplate = "{username}.{cluster}"
	c.OpConfig.PDBNameFormat = "x-{cluster}"
	c.OpConfig.SuperUsername, c.OpConfig.ReplicationUsername = "postgres", "standby"
	c.Status.PostgresClusterStatus = cpov1.ClusterStatusUpdateFailed
	postgresqls := c.KubeClient.PostgresqlsGetter.Postgresqls("default")
	_, err := postgresqls.Create(context.TODO(), &c.Postgresql, metav1.CreateOptions{})
	require.NoError(t, err)
	clientSet.PrependReactor("create", "statefulsets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("quota exceeded")
	})

	require.ErrorContains(t, c.Sync(c.Postgresql.DeepCopy()), "quota exceeded")
	pg, err := postgresqls.Get(context.TODO(), "db", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, cpov1.ClusterStatusSyncFailed, pg.Status.PostgresClusterStatus)
}
