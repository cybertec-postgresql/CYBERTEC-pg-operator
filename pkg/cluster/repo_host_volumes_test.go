package cluster

import (
	"context"
	"crypto/x509"
	"fmt"
	"testing"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func pvcRepo(name, size string) cpov1.Repo {
	return cpov1.Repo{Name: name, Storage: "pvc", Volume: cpov1.Volume{Size: size}}
}

func backupWithRepos(repos ...cpov1.Repo) *cpov1.Backup {
	return &cpov1.Backup{Pgbackrest: &cpov1.Pgbackrest{Image: "pgbackrest", Repos: repos}}
}

// newRepoHostTestCluster returns a cluster with a 100Gi data volume on a fake API server.
func newRepoHostTestCluster(name string, backup *cpov1.Backup) (*Cluster, *fake.Clientset) {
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
	return New(Config{OpConfig: config.Config{
		PodManagementPolicy: "ordered_ready",
		StorageResizeMode:   "pvc",
		Resources: config.Resources{
			ClusterLabels:         map[string]string{"application": "cpo"},
			ClusterNameLabel:      "cluster-name",
			ClusterDomain:         "cluster.local",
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
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       cpov1.PostgresSpec{NumberOfInstances: 1, Volume: cpov1.Volume{Size: "100Gi"}, Backup: backup},
	}, logger, eventRecorder), clientSet
}

// Adding or removing a pvc repository changes the number of volumeClaimTemplates of the repo host. The comparison must
// report a replacement for both directions and must not read past the end of the shorter list.
func TestSyncRepoHostWithChangedNumberOfRepos(t *testing.T) {
	backup := func(names ...string) *cpov1.Backup {
		b := backupWithRepos()
		for _, n := range names {
			b.Pgbackrest.Repos = append(b.Pgbackrest.Repos, pvcRepo(n, "5Gi"))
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
			cluster, clientSet := newRepoHostTestCluster("acid-test", backup(tt.before...))
			require.NoError(t, cluster.syncPgbackrestRepoHostConfig(&cluster.Spec))
			cluster.Spec.Backup = backup(tt.after...)
			require.NoError(t, cluster.syncPgbackrestRepoHostConfig(&cluster.Spec))

			sts := repoHostStatefulSet(t, cluster, clientSet)
			assert.Len(t, sts.Spec.VolumeClaimTemplates, len(tt.after))
		})
	}
}

func repoHostStatefulSet(t *testing.T, c *Cluster, clientSet *fake.Clientset) *appsv1.StatefulSet {
	t.Helper()
	sts, err := clientSet.AppsV1().StatefulSets(c.Namespace).Get(context.TODO(), c.getPgbackrestRepoHostName(), metav1.GetOptions{})
	require.NoError(t, err)
	return sts
}

func createClaim(t *testing.T, c *Cluster, clientSet *fake.Clientset, name, size string) {
	t.Helper()
	_, err := clientSet.CoreV1().PersistentVolumeClaims(c.Namespace).Create(context.TODO(), &v1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: c.Namespace, Labels: c.labelsSet(true)},
		Spec: v1.PersistentVolumeClaimSpec{Resources: v1.VolumeResourceRequirements{
			Requests: v1.ResourceList{v1.ResourceStorage: resource.MustParse(size)}}},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
}

// claimSizes returns name -> requested size of all claims in the namespace.
func claimSizes(t *testing.T, clientSet *fake.Clientset) map[string]string {
	t.Helper()
	list, err := clientSet.CoreV1().PersistentVolumeClaims("default").List(context.TODO(), metav1.ListOptions{})
	require.NoError(t, err)
	sizes := map[string]string{}
	for _, pvc := range list.Items {
		q := pvc.Spec.Resources.Requests[v1.ResourceStorage]
		sizes[pvc.Name] = q.String()
	}
	return sizes
}

// The claim name of cluster "db" is a part of the one of "prod-db": only the claims of the cluster itself are deleted.
func TestDeleteRepoHostClaimsOfThisClusterOnly(t *testing.T) {
	db, clientSet := newRepoHostTestCluster("db", nil)
	prod, _ := newRepoHostTestCluster("prod-db", nil)
	createClaim(t, db, clientSet, "repo1-db-pgbackrest-repo-host-0", "5Gi")
	createClaim(t, db, clientSet, "repo3-db-pgbackrest-repo-host-0", "5Gi")
	createClaim(t, db, clientSet, "pgdata-db-0", "5Gi")
	createClaim(t, prod, clientSet, "repo1-prod-db-pgbackrest-repo-host-0", "5Gi")

	require.NoError(t, db.deleteRepoHostPersistentVolumeClaims())
	assert.Equal(t, map[string]string{"pgdata-db-0": "5Gi", "repo1-prod-db-pgbackrest-repo-host-0": "5Gi"}, claimSizes(t, clientSet))
}

func TestResizeKeepsRepoAndDataVolumesApart(t *testing.T) {
	c, clientSet := newRepoHostTestCluster("db", backupWithRepos(pvcRepo("repo1", "20Gi"), pvcRepo("repo2", "30Gi")))
	createClaim(t, c, clientSet, "pgdata-db-0", "50Gi")
	createClaim(t, c, clientSet, "repo1-db-pgbackrest-repo-host-0", "20Gi")
	createClaim(t, c, clientSet, "repo2-db-pgbackrest-repo-host-0", "10Gi")
	require.NoError(t, c.syncVolumes())
	assert.Equal(t, map[string]string{
		"pgdata-db-0":                     "100Gi",
		"repo1-db-pgbackrest-repo-host-0": "20Gi",
		"repo2-db-pgbackrest-repo-host-0": "30Gi",
	}, claimSizes(t, clientSet))
}

// Mounts, claims and both configurations use the number in the name of the repository, not its position.
func TestPvcRepoNameDecides(t *testing.T) {
	s3 := cpov1.Repo{Name: "repo1", Storage: "s3", Resource: "bucket"}
	for _, repos := range [][]cpov1.Repo{{pvcRepo("repo2", "5Gi")}, {s3, pvcRepo("repo3", "5Gi")}, {s3, pvcRepo("repo2", "5Gi")}} {
		name := repos[len(repos)-1].Name
		c, _ := newRepoHostTestCluster("db", backupWithRepos(repos...))
		sts, err := c.generateRepoHostStatefulSet(&c.Spec)
		require.NoError(t, err)
		mount := sts.Spec.Template.Spec.Containers[0].VolumeMounts[0]
		assert.Equal(t, name, mount.Name)
		assert.Equal(t, "/data/pgbackrest/"+name, mount.MountPath)
		assert.Equal(t, name, sts.Spec.VolumeClaimTemplates[0].Name)

		cm, err := c.generatePgbackrestRepoHostConfigmap()
		require.NoError(t, err)
		conf := cm.Data["pgbackrest_instance.conf"]
		assert.Contains(t, conf, "\n"+name+"-path = /data/pgbackrest/"+name)
		assert.Contains(t, conf, "log-path = /data/pgbackrest/"+name+"/log")

		cm, err = c.generatePgbackrestConfigmap()
		require.NoError(t, err)
		conf = cm.Data["pgbackrest_instance.conf"]
		assert.Contains(t, conf, "\n"+name+"-host = db-pgbackrest-repo-host-0.")
		if len(repos) == 1 {
			assert.NotContains(t, conf, "\nrepo1-")
		}
	}
}

func TestPgbackrestCertsAreRenewed(t *testing.T) {
	start := time.Now()
	currentTime = func() time.Time { return start }
	defer func() { currentTime = time.Now }()

	c, clientSet := newRepoHostTestCluster("db", backupWithRepos(pvcRepo("repo1", "5Gi")))
	secret := func() *v1.Secret {
		s, err := clientSet.CoreV1().Secrets("default").Get(context.TODO(), c.getPgbackrestCertSecretName(), metav1.GetOptions{})
		require.NoError(t, err)
		return s
	}
	sync := func() { require.NoError(t, c.syncPgbackrestRepoHostConfig(&c.Spec)) }
	annotation := func() string {
		sts, err := c.generateStatefulSet(&c.Spec)
		require.NoError(t, err)
		repoHost := repoHostStatefulSet(t, c, clientSet).Spec.Template.Annotations[certRenewedAnnotation]
		assert.Equal(t, sts.Spec.Template.Annotations[certRenewedAnnotation], repoHost, "both kinds of pods load the certificates")
		return repoHost
	}

	sync()
	first := secret()
	sync()
	currentTime = func() time.Time { return start.Add(300 * 24 * time.Hour) }
	sync()
	assert.Equal(t, first.Data, secret().Data, "still valid for long enough")
	assert.Empty(t, annotation(), "nothing restarts without a renewal")

	currentTime = func() time.Time { return start.Add(340 * 24 * time.Hour) }
	sync()
	renewed := secret()
	for _, key := range []string{certAuthoritySecretKey, certClientSecretKey, certClientPrivateKeySecretKey, certRepoSecretKey, certRepoPrivateKeySecretKey} {
		assert.NotEqual(t, first.Data[key], renewed.Data[key], key)
	}
	assert.False(t, pgbackrestCertsExpire(renewed))
	assert.NotEmpty(t, annotation())

	sync()
	assert.Equal(t, renewed.Data, secret().Data, "renewed once")

	// both certificates are signed by the CA in the secret
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(renewed.Data[certAuthoritySecretKey]))
	for _, key := range []string{certClientSecretKey, certRepoSecretKey} {
		var cert Certificate
		require.NoError(t, cert.UnmarshalText(renewed.Data[key]))
		_, err := cert.x509.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: currentTime(), DNSName: "db"})
		assert.NoError(t, err, key)
	}
}

func TestPgbackrestCertErrorIsReturned(t *testing.T) {
	c, clientSet := newRepoHostTestCluster("db", backupWithRepos(pvcRepo("repo1", "5Gi")))
	clientSet.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("quota exceeded")
	})
	assert.ErrorContains(t, c.syncPgbackrestRepoHostConfig(&c.Spec), "quota exceeded")
}

// syncConnectionPooler keeps entries for the master and replica pooler only.
func TestResetPoolerLookupFunctions(t *testing.T) {
	c, _ := newRepoHostTestCluster("db", nil)
	c.resetPoolerLookupFunctions()
	c.ConnectionPooler = map[PostgresRole]*ConnectionPoolerObjects{Master: {LookupFunction: true}, Replica: {LookupFunction: true}, ClusterPods: nil}
	c.resetPoolerLookupFunctions()
	assert.False(t, c.ConnectionPooler[Master].LookupFunction)
	assert.False(t, c.ConnectionPooler[Replica].LookupFunction)
}
