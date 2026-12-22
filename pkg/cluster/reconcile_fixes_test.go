package cluster

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	fakeapiext "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/volumes"
)

func reconcileCluster(t *testing.T, change func(*config.Config, *cpov1.Postgresql)) (*Cluster, *fake.Clientset, *cpov1.Postgresql) {
	kube := fake.NewSimpleClientset()
	crd := fakecpov1.NewSimpleClientset()
	client := k8sutil.KubernetesClient{
		SecretsGetter: kube.CoreV1(), ServicesGetter: kube.CoreV1(), EndpointsGetter: kube.CoreV1(), PodsGetter: kube.CoreV1(),
		PersistentVolumesGetter: kube.CoreV1(), PersistentVolumeClaimsGetter: kube.CoreV1(), ConfigMapsGetter: kube.CoreV1(),
		StatefulSetsGetter: kube.AppsV1(), DeploymentsGetter: kube.AppsV1(), PodDisruptionBudgetsGetter: kube.PolicyV1(),
		CronJobsGetter: kube.BatchV1(), PostgresqlsGetter: crd.CpoV1(),
		CustomResourceDefinitionsGetter: fakeapiext.NewSimpleClientset().ApiextensionsV1(),
	}
	pg := cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: "u1"},
		Spec: cpov1.PostgresSpec{TeamID: "t", NumberOfInstances: 1, Volume: cpov1.Volume{Size: "1Gi"},
			PostgresqlParam: cpov1.PostgresqlParam{PgVersion: "17"}},
	}
	one, ttl, retry := int32(1), int32(90), int32(40)
	conf := config.Config{PodManagementPolicy: "ordered_ready"}
	conf.ClusterLabels = map[string]string{"application": "cpo"}
	conf.ClusterNameLabel, conf.PodRoleLabel = "cluster-name", "role"
	conf.DefaultCPURequest, conf.DefaultCPULimit, conf.DefaultMemoryRequest, conf.DefaultMemoryLimit = "300m", "300m", "300Mi", "300Mi"
	conf.ResourceCheckInterval, conf.ResourceCheckTimeout = time.Millisecond, 20*time.Millisecond
	conf.PodDeletionWaitTimeout, conf.PodLabelWaitTimeout = 20*time.Millisecond, 20*time.Millisecond
	conf.PatroniAPICheckInterval, conf.PatroniAPICheckTimeout = time.Millisecond, 5*time.Millisecond
	conf.SuperUsername, conf.ReplicationUsername = "postgres", "standby"
	conf.SecretNameTemplate = "{username}.{cluster}.creds"
	conf.Multisite.TTL, conf.Multisite.RetryTimeout = &ttl, &retry
	conf.PDBNameFormat = "p-{cluster}"
	conf.StorageResizeMode = "pvc"
	conf.MinInstances, conf.MaxInstances = -1, -1
	conf.ConnectionPooler.User, conf.ConnectionPooler.Schema, conf.ConnectionPooler.NumberOfInstances = "pooler", "pooler", &one
	conf.ConnectionPooler.ConnectionPoolerDefaultCPURequest, conf.ConnectionPooler.ConnectionPoolerDefaultCPULimit = "1", "1"
	conf.ConnectionPooler.ConnectionPoolerDefaultMemoryRequest, conf.ConnectionPooler.ConnectionPoolerDefaultMemoryLimit = "1Mi", "1Mi"
	if change != nil {
		change(&conf, &pg)
	}
	l := logrus.New()
	l.SetLevel(logrus.ErrorLevel)
	c := New(Config{OpConfig: conf}, client, pg, logrus.NewEntry(l), record.NewFakeRecorder(1000))
	_, err := crd.CpoV1().Postgresqls("default").Create(context.TODO(), &pg, metav1.CreateOptions{})
	require.NoError(t, err)
	return c, kube, &pg
}

func withRestore(id, repo string) func(*config.Config, *cpov1.Postgresql) {
	return func(_ *config.Config, pg *cpov1.Postgresql) {
		pg.Spec.Backup = &cpov1.Backup{Pgbackrest: &cpov1.Pgbackrest{Image: "x",
			Restore: cpov1.Restore{ID: id, Repo: repo}, Repos: []cpov1.Repo{{Name: "repo1", Storage: "s3"}}}}
	}
}

func addPrimary(t *testing.T, c *Cluster, kube *fake.Clientset) {
	labels := c.labelsSetWithType(false, TYPE_POSTGRESQL, false)
	labels["role"] = "master"
	_, err := kube.CoreV1().Pods("default").Create(context.TODO(), &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Labels: labels},
		Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{{Name: "postgres", Ready: true}}}}, metav1.CreateOptions{})
	require.NoError(t, err)
}

func scaled(kube *fake.Clientset) bool {
	for _, a := range kube.Actions() {
		if a.Matches("patch", "statefulsets") || a.Matches("delete", "pods") {
			return true
		}
	}
	return false
}

func TestCompletedRestoreIsNotRepeatedByStaleEvent(t *testing.T) {
	for _, event := range []string{"sync", "update", "older id"} {
		t.Run(event, func(t *testing.T) {
			c, kube, pg := reconcileCluster(t, withRestore("42", "repo1"))
			stale := pg.DeepCopy() // queued while the restore was running
			if event == "older id" {
				stale.Spec.Backup.Pgbackrest.Restore.ID = "41"
			}
			_, err := c.createStatefulSet()
			require.NoError(t, err)
			addPrimary(t, c, kube)
			require.NoError(t, c.syncRestoreConfigMap(&pg.Spec.Backup.Pgbackrest.Restore))
			require.NoError(t, c.processRestore(pg.DeepCopy()))
			require.Equal(t, "42", c.Status.RestoreID)

			kube.ClearActions()
			if event == "update" {
				_ = c.Update(stale, stale)
			} else {
				_ = c.Sync(stale)
			}
			assert.False(t, scaled(kube), "the restore ran again")
			assert.Nil(t, c.RestoreCM)
			assert.Equal(t, "42", c.Status.RestoreID)
		})
	}
}

func TestRestoreNeedsCurrentState(t *testing.T) {
	c, kube, pg := reconcileCluster(t, withRestore("42", "repo1"))
	_, err := c.createStatefulSet()
	require.NoError(t, err)
	require.NoError(t, c.KubeClient.PostgresqlsGetter.Postgresqls("default").Delete(context.TODO(), "demo", metav1.DeleteOptions{}))
	kube.ClearActions()
	assert.Error(t, c.processRestore(pg))
	assert.False(t, scaled(kube))
}

func TestInvalidRestoreRepoKeepsClusterRunning(t *testing.T) {
	for _, repo := range []string{"", "repo", "repo9", "1"} {
		c, kube, pg := reconcileCluster(t, withRestore("42", repo))
		_, err := c.createStatefulSet()
		require.NoError(t, err)
		kube.ClearActions()
		assert.ErrorContains(t, c.processRestore(pg), "repo name", "repo %q", repo)
		assert.False(t, scaled(kube), "repo %q stopped the cluster", repo)
	}
}

func TestStartedRestoreContinuesWithoutID(t *testing.T) {
	c, _, pg := reconcileCluster(t, nil)
	assert.False(t, c.restoreNeeded(pg))
	c.RestoreCM = &v1.ConfigMap{Data: map[string]string{"restore_id": "42"}}
	assert.True(t, c.restoreNeeded(pg))
}

func TestSyncCreatesMissingDependencies(t *testing.T) {
	c, kube, pg := reconcileCluster(t, func(_ *config.Config, pg *cpov1.Postgresql) {
		pg.Spec.TDE = &cpov1.TDE{Enable: true}
		pg.Spec.Clone = &cpov1.CloneDescription{ClusterName: "source", Pgbackrest: &cpov1.PgbackrestClone{Repo: cpov1.Repo{Storage: "s3"}}}
	})
	failures := 0
	kube.PrependReactor("create", "services", func(kt.Action) (bool, runtime.Object, error) {
		failures++
		return failures == 1, nil, errors.New("temporary error")
	})
	require.Error(t, c.Create())
	syncErr := c.Sync(pg.DeepCopy())
	_, err := kube.AppsV1().StatefulSets("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	require.NoError(t, err, "sync: %v", syncErr)
	_, err = kube.CoreV1().Secrets("default").Get(context.TODO(), c.getTDESecretName(), metav1.GetOptions{})
	assert.NoError(t, err)
	_, err = kube.CoreV1().ConfigMaps("default").Get(context.TODO(), c.getPgbackrestCloneConfigmapName(), metav1.GetOptions{})
	assert.NoError(t, err)
}

func TestNoNewTDEKeyForExistingData(t *testing.T) {
	c, kube, _ := reconcileCluster(t, func(_ *config.Config, pg *cpov1.Postgresql) { pg.Spec.TDE = &cpov1.TDE{Enable: true} })
	_, err := kube.CoreV1().PersistentVolumeClaims("default").Create(context.TODO(),
		&v1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "pgdata-demo-0", Labels: c.labelsSet(false)}}, metav1.CreateOptions{})
	require.NoError(t, err)
	assert.ErrorContains(t, c.ensureStatefulSetDependencies(), "restore the secret")
	_, err = kube.CoreV1().Secrets("default").Get(context.TODO(), c.getTDESecretName(), metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err))
}

func TestFailedServiceRecreationDoesNotPanic(t *testing.T) {
	c, kube, _ := reconcileCluster(t, nil)
	kube.PrependReactor("create", "services", func(kt.Action) (bool, runtime.Object, error) { return true, nil, errors.New("denied") })
	require.Error(t, c.syncServices())
	assert.NoError(t, c.deleteService(Master))
	assert.Equal(t, "demo", c.serviceAddress(Master))
	assert.NotPanics(t, func() { c.servicePort(Master) })
}

func TestSyncRemovesDisabledLogicalBackup(t *testing.T) {
	c, kube, pg := reconcileCluster(t, nil)
	job := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: c.getLogicalBackupJobName(), Namespace: "default"}}
	_, err := kube.BatchV1().CronJobs("default").Create(context.TODO(), job, metav1.CreateOptions{})
	require.NoError(t, err)
	_ = c.Sync(pg.DeepCopy())
	_, err = kube.BatchV1().CronJobs("default").Get(context.TODO(), job.Name, metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err))
}

func TestFailedSecretReadIsReported(t *testing.T) {
	c, kube, _ := reconcileCluster(t, func(_ *config.Config, pg *cpov1.Postgresql) {
		pg.Spec.Users = map[string]cpov1.UserFlags{"app": {}}
	})
	require.NoError(t, c.initUsers())
	require.NoError(t, c.syncSecrets())
	require.NoError(t, c.syncSecrets())
	kube.PrependReactor("get", "secrets", func(kt.Action) (bool, runtime.Object, error) { return true, nil, errors.New("timeout") })
	assert.ErrorContains(t, c.syncSecrets(), "app.demo.creds")
}

func TestStatefulSetComparison(t *testing.T) {
	c, _, _ := reconcileCluster(t, func(conf *config.Config, pg *cpov1.Postgresql) {
		conf.NodeReadinessLabel = map[string]string{"a": "1", "b": "2", "c": "3"}
		pg.Spec.AdditionalVolumes = []cpov1.AdditionalVolume{{Name: "x", MountPath: "/x",
			VolumeSource: v1.VolumeSource{Secret: &v1.SecretVolumeSource{SecretName: "s"}}}}
	})
	generate := func(spec cpov1.PostgresSpec) *appsv1.StatefulSet {
		sts, err := c.generateStatefulSet(&spec)
		require.NoError(t, err)
		return sts
	}
	base := generate(c.Spec)
	for i := 0; i < 50; i++ {
		require.True(t, c.compareStatefulSetWith(base, generate(c.Spec)).match)
	}

	stored := base.DeepCopy()
	mode := int32(0644) // default of the API server
	for i := range stored.Spec.Template.Spec.Volumes {
		if s := stored.Spec.Template.Spec.Volumes[i].Secret; s != nil && s.DefaultMode == nil {
			s.DefaultMode = &mode
		}
	}
	assert.True(t, c.compareStatefulSetWith(stored, base).match)

	one, two := c.Spec, c.Spec
	one.Tolerations = []v1.Toleration{{Key: "a", Operator: "Exists"}}
	two.Tolerations = []v1.Toleration{{Key: "b", Operator: "Exists"}}
	assert.True(t, c.compareStatefulSetWith(generate(one), generate(two)).rollingUpdate)
	one, two = c.Spec, c.Spec
	one.TopologySpreadConstraints = []v1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: "zone"}}
	two.TopologySpreadConstraints = []v1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: "host"}}
	assert.True(t, c.compareStatefulSetWith(generate(one), generate(two)).rollingUpdate)
}

func TestMultisiteEnvFollowsGivenSpec(t *testing.T) {
	c, _, _ := reconcileCluster(t, nil)
	site := "s1"
	changed := c.Spec
	changed.Multisite = &cpov1.Multisite{Site: &site}
	env, _ := c.generateMultisiteEnvVars(&changed, "")
	assert.Equal(t, "s1", env[0].Value)
	yes := true
	changed.Multisite.Enable = &yes
	assert.True(t, c.shouldCreateLoadBalancerForService(Master, &changed))
	assert.False(t, c.shouldCreateLoadBalancerForService(Master, &c.Spec))
}

func TestPoolerFollowsSchemaAndStoppedDatabase(t *testing.T) {
	yes := true
	c, kube, _ := reconcileCluster(t, func(_ *config.Config, pg *cpov1.Postgresql) {
		pg.Spec.EnableConnectionPooler = &yes
		pg.Spec.ConnectionPooler = &cpov1.ConnectionPooler{}
	})
	installed := []string{}
	install := func(schema, user string) error { installed = append(installed, schema+"/"+user); return nil }
	first := c.Postgresql.DeepCopy()
	_, err := c.syncConnectionPooler(&cpov1.Postgresql{}, first, install)
	require.NoError(t, err)
	_, err = c.syncConnectionPooler(first, first, install)
	require.NoError(t, err)

	second := first.DeepCopy()
	second.Spec.ConnectionPooler.Schema, second.Spec.ConnectionPooler.User = "other", "someone"
	c.setSpec(second)
	// a failed installation must not lose the change
	_, err = c.syncConnectionPooler(first, second, func(string, string) error { return errors.New("no connection") })
	require.Error(t, err)
	_, err = c.syncConnectionPooler(second, second, install)
	require.NoError(t, err)
	assert.Equal(t, []string{"pooler/pooler", "other/someone"}, installed)
	schema := ""
	deployment, err := kube.AppsV1().Deployments("default").Get(context.TODO(), "demo-pooler", metav1.GetOptions{})
	require.NoError(t, err)
	for _, e := range deployment.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "PGSCHEMA" {
			schema = e.Value
		}
	}
	assert.Equal(t, "other", schema)

	stopped := second.DeepCopy()
	three := int32(3)
	stopped.Spec.NumberOfInstances = 0
	stopped.Spec.ConnectionPooler.NumberOfInstances = &three
	c.setSpec(stopped)
	c.resetPoolerLookupFunctions()
	_, err = c.syncConnectionPooler(second, stopped, func(string, string) error { return errors.New("no connection") })
	require.NoError(t, err)
	deployment, _ = kube.AppsV1().Deployments("default").Get(context.TODO(), "demo-pooler", metav1.GetOptions{})
	assert.Equal(t, three, *deployment.Spec.Replicas)
}

// fakeEtcd answers a transaction like etcd: the first writer wins.
type fakeEtcd struct {
	clientv3.KV
	stored string
	fail   bool
}

type fakeTxn struct {
	etcd *fakeEtcd
	put  clientv3.Op
}

func (f *fakeEtcd) Txn(context.Context) clientv3.Txn    { return &fakeTxn{etcd: f} }
func (t *fakeTxn) If(...clientv3.Cmp) clientv3.Txn      { return t }
func (t *fakeTxn) Then(ops ...clientv3.Op) clientv3.Txn { t.put = ops[0]; return t }
func (t *fakeTxn) Else(...clientv3.Op) clientv3.Txn     { return t }
func (t *fakeTxn) Commit() (*clientv3.TxnResponse, error) {
	if t.etcd.fail {
		return nil, errors.New("authentication failed")
	}
	if t.etcd.stored == "" {
		t.etcd.stored = string(t.put.ValueBytes())
		return &clientv3.TxnResponse{Succeeded: true}, nil
	}
	return &clientv3.TxnResponse{Responses: []*etcdserverpb.ResponseOp{{Response: &etcdserverpb.ResponseOp_ResponseRange{
		ResponseRange: &etcdserverpb.RangeResponse{Kvs: []*mvccpb.KeyValue{{Value: []byte(t.etcd.stored)}}}}}}}, nil
}

func TestSharedPasswordFirstWriterWins(t *testing.T) {
	etcd := &fakeEtcd{}
	passwords := []string{}
	for i := 0; i < 2; i++ {
		c, _, _ := reconcileCluster(t, nil)
		require.NoError(t, c.ensureMultisiteClient())
		c.multisiteClient.KV = etcd
		password, err := c.sharedPassword("postgres")
		require.NoError(t, err)
		passwords = append(passwords, password)
		c.closeMultisiteClient()
	}
	assert.NotEmpty(t, passwords[0])
	assert.Equal(t, passwords[0], passwords[1])
}

func TestMultisiteClientIsRenewed(t *testing.T) {
	c, _, _ := reconcileCluster(t, nil)
	require.NoError(t, c.ensureMultisiteClient())
	first := c.multisiteClient
	require.NoError(t, c.ensureMultisiteClient())
	assert.Same(t, first, c.multisiteClient)
	c.OpConfig.Multisite.Etcd.Password = "changed"
	require.NoError(t, c.ensureMultisiteClient())
	assert.NotSame(t, first, c.multisiteClient)
	assert.Error(t, first.Ctx().Err(), "the old client is still open")
	c.closeMultisiteClient()
	assert.Nil(t, c.multisiteClient)
}

func TestRemovedServiceAnnotation(t *testing.T) {
	c, kube, _ := reconcileCluster(t, func(_ *config.Config, pg *cpov1.Postgresql) {
		pg.Spec.ServiceAnnotations = map[string]string{"a": "1", "b": "1"}
	})
	require.NoError(t, c.syncServices())
	svc, err := kube.CoreV1().Services("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	require.NoError(t, err)
	svc.Annotations["controller"] = "x"
	_, err = kube.CoreV1().Services("default").Update(context.TODO(), svc, metav1.UpdateOptions{})
	require.NoError(t, err)
	c.Spec.ServiceAnnotations = map[string]string{"a": "1"}
	require.NoError(t, c.syncServices())
	svc, _ = kube.CoreV1().Services("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	assert.Equal(t, map[string]string{"a": "1", "controller": "x"}, svc.Annotations)
}

type recordingResizer struct {
	volumes.EBSVolumeResizer
	described []string
}

func (r *recordingResizer) DescribeVolumes(ids []string) ([]volumes.VolumeProperties, error) {
	r.described = append(r.described, ids...)
	return nil, nil
}

func TestVolumeMetaDataWithCSI(t *testing.T) {
	c, kube, _ := reconcileCluster(t, nil)
	resizer := &recordingResizer{}
	c.VolumeResizer = resizer
	add := func(ordinal, driver, handle string) {
		_, err := kube.CoreV1().PersistentVolumeClaims("default").Create(context.TODO(), &v1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "pgdata-demo-" + ordinal, Labels: c.labelsSet(false)},
			Spec:       v1.PersistentVolumeClaimSpec{VolumeName: "pv" + ordinal}}, metav1.CreateOptions{})
		require.NoError(t, err)
		_, err = kube.CoreV1().Pods("default").Create(context.TODO(),
			&v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "demo-" + ordinal, Labels: c.labelsSet(false)}}, metav1.CreateOptions{})
		require.NoError(t, err)
		_, err = kube.CoreV1().PersistentVolumes().Create(context.TODO(), &v1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv" + ordinal},
			Spec: v1.PersistentVolumeSpec{PersistentVolumeSource: v1.PersistentVolumeSource{
				CSI: &v1.CSIPersistentVolumeSource{Driver: driver, VolumeHandle: handle}}}}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	add("0", "other.csi", "x")
	assert.ErrorContains(t, c.populateVolumeMetaData(), "no EBS volumes")
	assert.Empty(t, resizer.described)
	add("1", "ebs.csi.aws.com", "vol-1")
	assert.NoError(t, c.populateVolumeMetaData())
	assert.Equal(t, []string{"vol-1"}, resizer.described)
}

func TestBackupJobAffinityUsesRole(t *testing.T) {
	c, _, _ := reconcileCluster(t, nil)
	assert.Equal(t, "master", c.roleLabelsSelector(Master).MatchLabels["role"])
}

func TestVolumesOnDelete(t *testing.T) {
	keep, remove := false, true
	for name, option := range map[string]*bool{"default": nil, "enabled": &remove, "disabled": &keep} {
		t.Run(name, func(t *testing.T) {
			c, kube, _ := reconcileCluster(t, func(conf *config.Config, _ *cpov1.Postgresql) {
				conf.EnablePersistentVolumeClaimDeletion = option
			})
			ctx := context.TODO()
			for _, claim := range []string{"pgdata-demo-0", c.repoHostClaimName("repo1")} {
				_, err := kube.CoreV1().PersistentVolumeClaims("default").Create(ctx,
					&v1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: claim, Labels: c.labelsSet(false)}}, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			secret, err := kube.CoreV1().Secrets("default").Create(ctx, &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "default"}}, metav1.CreateOptions{})
			require.NoError(t, err)
			c.Secrets["s"] = secret
			_, err = c.createStatefulSet()
			require.NoError(t, err)

			// the real client returns an empty object together with the error
			notFound := func(empty runtime.Object) kt.ReactionFunc {
				return func(a kt.Action) (bool, runtime.Object, error) {
					return true, empty, apierrors.NewNotFound(a.GetResource().GroupResource(), "x")
				}
			}
			kube.PrependReactor("get", "services", notFound(&v1.Service{}))
			kube.PrependReactor("get", "endpoints", notFound(&v1.Endpoints{}))
			kube.PrependReactor("get", "configmaps", notFound(&v1.ConfigMap{}))
			c.Delete()

			claims, err := kube.CoreV1().PersistentVolumeClaims("default").List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			_, err = kube.CoreV1().Secrets("default").Get(ctx, "s", metav1.GetOptions{})
			if option == &keep {
				assert.Len(t, claims.Items, 2)
				assert.NoError(t, err)
			} else {
				assert.Empty(t, claims.Items)
				assert.True(t, apierrors.IsNotFound(err))
			}
		})
	}
}
