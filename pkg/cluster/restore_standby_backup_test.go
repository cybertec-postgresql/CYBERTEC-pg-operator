package cluster

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kt "k8s.io/client-go/testing"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/patroni"
)

func storePostgresql(t *testing.T, c *Cluster, change func(*cpov1.Postgresql)) *cpov1.Postgresql {
	t.Helper()
	pg, err := c.KubeClient.Postgresqls("default").Get(context.TODO(), "demo", metav1.GetOptions{})
	require.NoError(t, err)
	change(pg)
	pg, err = c.KubeClient.Postgresqls("default").Update(context.TODO(), pg, metav1.UpdateOptions{})
	require.NoError(t, err)
	return pg
}

func protect(on bool) func(*cpov1.Postgresql) {
	return func(pg *cpov1.Postgresql) { pg.Spec.Backup.Pgbackrest.Configuration.Protection.Restore = on }
}

func TestProtectedClusterIsNotRestored(t *testing.T) {
	c, kube, pg := reconcileCluster(t, withRestore("42", "repo1"))
	_, err := c.createStatefulSet()
	require.NoError(t, err)
	addPrimary(t, c, kube)
	// the event may be older than the protection
	unprotected := pg.DeepCopy()
	protected := storePostgresql(t, c, protect(true))
	kube.ClearActions()
	require.NoError(t, c.Sync(protected.DeepCopy()))
	require.NoError(t, c.Update(protected.DeepCopy(), protected.DeepCopy()))
	require.NoError(t, c.processRestore(unprotected))
	assert.False(t, scaled(kube), "the protected cluster was stopped")
	assert.Nil(t, c.RestoreCM)
	assert.Empty(t, c.Status.RestoreID, "an ignored request is not completed")

	open := storePostgresql(t, c, protect(false))
	_ = c.Sync(open.DeepCopy())
	assert.True(t, scaled(kube), "the request is pending until the protection is removed")
}

func TestProtectionLetsAStartedRestoreFinish(t *testing.T) {
	for _, id := range []string{"42", "43"} {
		c, kube, pg := reconcileCluster(t, withRestore("42", "repo1"))
		_, err := c.createStatefulSet()
		require.NoError(t, err)
		addPrimary(t, c, kube)
		require.NoError(t, c.syncRestoreConfigMap(&pg.Spec.Backup.Pgbackrest.Restore))
		protected := storePostgresql(t, c, func(pg *cpov1.Postgresql) {
			protect(true)(pg)
			pg.Spec.Backup.Pgbackrest.Restore.ID = id
		})
		require.NoError(t, c.processRestore(protected.DeepCopy()))
		assert.Equal(t, "42", c.Status.RestoreID, "requested: %s", id)
		assert.Nil(t, c.RestoreCM)
	}
}

func TestRestoreWithoutKnownStatefulSet(t *testing.T) {
	for name, failures := range map[string]int{"once": 1, "always": 1000} {
		t.Run(name, func(t *testing.T) {
			c, kube, pg := reconcileCluster(t, withRestore("42", "repo1"))
			_, err := c.createStatefulSet()
			require.NoError(t, err)
			addPrimary(t, c, kube)
			require.NoError(t, c.syncRestoreConfigMap(&pg.Spec.Backup.Pgbackrest.Restore))
			// as after a restart of the operator
			c.Statefulset, c.RestoreCM = nil, nil
			calls := 0
			kube.PrependReactor("get", "statefulsets", func(a kt.Action) (bool, runtime.Object, error) {
				if a.(kt.GetAction).GetName() != "demo" {
					return false, nil, nil
				}
				calls++
				return calls <= failures, nil, errors.New("request timed out")
			})
			require.NotPanics(t, func() { err = c.Sync(pg.DeepCopy()) })
			require.ErrorContains(t, err, "request timed out")
			if name == "once" {
				assert.Equal(t, "42", c.Status.RestoreID)
			} else {
				assert.Empty(t, c.Status.RestoreID)
			}
		})
	}
}

func TestRestoreOfAStoppedCluster(t *testing.T) {
	c, kube, pg := reconcileCluster(t, func(conf *config.Config, pg *cpov1.Postgresql) {
		withRestore("42", "repo1")(conf, pg)
		pg.Spec.NumberOfInstances = 0
	})
	_, err := c.createStatefulSet()
	require.NoError(t, err)
	require.NoError(t, c.syncRestoreConfigMap(&pg.Spec.Backup.Pgbackrest.Restore))
	require.NoError(t, c.setStatefulSetReplicaCount(1))
	assert.Error(t, c.processRestore(pg.DeepCopy()), "there is no primary yet")
	assert.Empty(t, c.Status.RestoreID)

	addPrimary(t, c, kube)
	require.NoError(t, c.processRestore(pg.DeepCopy()))
	assert.Equal(t, "42", c.Status.RestoreID)
	assert.Nil(t, c.RestoreCM)
	assert.EqualValues(t, 0, *c.Statefulset.Spec.Replicas)
}

type fakePatroni struct {
	patroni.Interface
	standby     map[string]interface{}
	config      map[string]interface{}
	unreachable bool
	refuse      bool
	patches     int
}

func (p *fakePatroni) GetConfig(*v1.Pod) (cpov1.Patroni, map[string]string, error) {
	return cpov1.Patroni{}, nil, nil
}
func (p *fakePatroni) GetMemberData(*v1.Pod) (patroni.MemberData, error) {
	return patroni.MemberData{}, nil
}
func (p *fakePatroni) Switchover(*v1.Pod, string) error { return nil }
func (p *fakePatroni) GetStandbyClusterParameters(*v1.Pod) (map[string]interface{}, error) {
	if p.unreachable {
		return nil, errors.New("connection refused")
	}
	return p.standby, nil
}
func (p *fakePatroni) SetStandbyClusterParameters(_ *v1.Pod, options map[string]interface{}) error {
	if p.refuse {
		return errors.New("try again")
	}
	p.patches++
	p.standby = options
	return nil
}

func standbyCluster(t *testing.T) (*Cluster, *fakePatroni, *cpov1.Postgresql) {
	c, kube, pg := reconcileCluster(t, func(_ *config.Config, pg *cpov1.Postgresql) {
		pg.Spec.StandbyCluster = &cpov1.StandbyDescription{StandbyHost: "h", StandbyPort: "5433"}
		pg.Spec.EnableLogicalBackup = true
	})
	_, err := c.createStatefulSet()
	require.NoError(t, err)
	addPrimary(t, c, kube)
	p := &fakePatroni{standby: map[string]interface{}{"host": "h", "port": 5433.0}}
	c.patroni = p
	return c, p, pg
}

func TestFailedStandbyChangeIsRetried(t *testing.T) {
	for _, event := range []string{"sync", "update"} {
		for _, failure := range []string{"unreachable", "refused"} {
			t.Run(event+" "+failure, func(t *testing.T) {
				c, p, pg := standbyCluster(t)
				require.NoError(t, c.Sync(pg.DeepCopy()))
				promoted := pg.DeepCopy()
				promoted.Spec.StandbyCluster, promoted.Spec.EnableLogicalBackup = nil, false
				p.unreachable, p.refuse = failure == "unreachable", failure == "refused"
				status := cpov1.ClusterStatusSyncFailed
				if event == "sync" {
					require.ErrorContains(t, c.Sync(promoted.DeepCopy()), "StandbyCluster")
				} else {
					status = cpov1.ClusterStatusUpdateFailed
					require.NoError(t, c.Update(pg.DeepCopy(), promoted.DeepCopy()))
				}
				stored, err := c.KubeClient.Postgresqls("default").Get(context.TODO(), "demo", metav1.GetOptions{})
				require.NoError(t, err)
				assert.Equal(t, status, stored.Status.PostgresClusterStatus)
				_, err = c.KubeClient.CronJobs("default").Get(context.TODO(), c.getLogicalBackupJobName(), metav1.GetOptions{})
				assert.True(t, apierrors.IsNotFound(err), "the other steps have to run")

				p.unreachable, p.refuse = false, false
				require.NoError(t, c.Sync(promoted.DeepCopy()))
				assert.Nil(t, p.standby)
				require.NoError(t, c.Sync(promoted.DeepCopy()))
				assert.Equal(t, 1, p.patches)
			})
		}
	}
}

func TestStandbyIsNotPatchedWithoutNeed(t *testing.T) {
	c, p, pg := standbyCluster(t)
	require.NoError(t, c.Sync(pg.DeepCopy()))

	// promoted with patronictl, the section is removed from the manifest afterwards
	p.standby = nil
	require.NoError(t, c.Sync(pg.DeepCopy()))
	assert.Nil(t, p.standby, "a manual promotion must not be reverted")
	promoted := pg.DeepCopy()
	promoted.Spec.StandbyCluster = nil
	require.NoError(t, c.Update(pg.DeepCopy(), promoted.DeepCopy()))
	assert.Zero(t, p.patches)

	p.standby = map[string]interface{}{"host": "manual"}
	require.NoError(t, c.Sync(promoted.DeepCopy()))
	p.unreachable = true
	require.NoError(t, c.Sync(promoted.DeepCopy()), "nothing has to be changed")
	assert.Zero(t, p.patches)
}

func TestStandbyChangeOfAStoppedCluster(t *testing.T) {
	c, p, pg := standbyCluster(t)
	stopped := pg.DeepCopy()
	stopped.Spec.StandbyCluster, stopped.Spec.NumberOfInstances = nil, 0
	require.NoError(t, c.Sync(stopped.DeepCopy()))
	assert.Zero(t, p.patches)
	started := stopped.DeepCopy()
	started.Spec.NumberOfInstances = 1
	require.NoError(t, c.Sync(started))
	assert.Equal(t, 1, p.patches)
}

func TestStandbyConfigurationComparison(t *testing.T) {
	standby := &cpov1.StandbyDescription{StandbyHost: "h", StandbyPort: "5432"}
	assert.True(t, sameStandbyConfiguration(standby, map[string]interface{}{"host": "h", "port": 5432.0, "primary_slot_name": nil, "restore_command": "x"}))
	assert.False(t, sameStandbyConfiguration(standby, map[string]interface{}{"host": "other", "port": "5432"}))
	assert.False(t, sameStandbyConfiguration(standby, nil))
	assert.False(t, sameStandbyConfiguration(nil, map[string]interface{}{"host": "h"}))
	assert.True(t, sameStandbyConfiguration(nil, nil))
	assert.True(t, sameStandbyConfiguration(standby, standbyClusterOptions(standby)))
	assert.True(t, sameStandbyConfiguration(&cpov1.StandbyDescription{S3WalPath: "s3://x"}, map[string]interface{}{"restore_command": "x"}))
	assert.Nil(t, standbyClusterOptions(nil))
}

func TestRemovedBackupSection(t *testing.T) {
	keep, remove := false, true
	for name, option := range map[string]*bool{"default": nil, "enabled": &remove, "disabled": &keep} {
		t.Run(name, func(t *testing.T) {
			ctx := context.TODO()
			c, kube, pg := reconcileCluster(t, func(conf *config.Config, pg *cpov1.Postgresql) {
				conf.EnablePersistentVolumeClaimDeletion = option
				conf.ClusterDomain = "cluster.local"
				repo := pvcRepo("repo1", "1Gi")
				repo.Schedule = map[string]string{"full": "0 1 * * *"}
				pg.Spec.Backup = backupWithRepos(repo)
			})
			require.NoError(t, c.syncPgbackrestRepoHostConfig(&c.Spec))
			require.NoError(t, c.syncPgbackrestJob(false))
			createClaim(t, c, kube, c.repoHostClaimName("repo1"), "1Gi")
			job := c.getPgbackrestJobName("repo1", "full")
			_, err := kube.BatchV1().CronJobs("default").Get(ctx, job, metav1.GetOptions{})
			require.NoError(t, err)

			changed := pg.DeepCopy()
			changed.Spec.Backup = nil
			_ = c.Update(pg.DeepCopy(), changed)
			_, err = kube.BatchV1().CronJobs("default").Get(ctx, job, metav1.GetOptions{})
			assert.True(t, apierrors.IsNotFound(err), "the backup job is left")
			assert.Equal(t, option == &keep, len(claimSizes(t, kube)) == 1)
		})
	}
}

func TestServerOptionsWithSeveralPVCRepos(t *testing.T) {
	c, _, _ := reconcileCluster(t, func(_ *config.Config, pg *cpov1.Postgresql) {
		pg.Spec.Backup = backupWithRepos(cpov1.Repo{Name: "repo1", Storage: "s3"}, pvcRepo("repo2", "1Gi"), pvcRepo("repo3", "1Gi"))
	})
	cm, err := c.generatePgbackrestConfigmap()
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, line := range strings.Split(cm.Data["pgbackrest_instance.conf"], "\n") {
		if option, _, ok := strings.Cut(line, "="); ok {
			option = strings.TrimSpace(option)
			assert.False(t, seen[option], "%s is set twice", option)
			seen[option] = true
		}
	}
	for _, option := range []string{"tls-server-address", "tls-server-auth", "repo2-host", "repo3-host"} {
		assert.True(t, seen[option], option)
	}

	c.Spec.Backup = backupWithRepos(cpov1.Repo{Name: "repo1", Storage: "s3"})
	cm, err = c.generatePgbackrestConfigmap()
	require.NoError(t, err)
	assert.NotContains(t, cm.Data["pgbackrest_instance.conf"], "tls-server")
}

func TestLogicalBackupKnowsTheRoleLabel(t *testing.T) {
	c, _, _ := reconcileCluster(t, nil)
	job, err := c.generateLogicalBackupJob()
	require.NoError(t, err)
	assert.Contains(t, job.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env, v1.EnvVar{Name: "POD_ROLE_LABEL", Value: "role"})
}

func (p *fakePatroni) SetConfig(_ *v1.Pod, options map[string]interface{}) error {
	p.patches++
	p.config = options
	return nil
}

func TestSynchronousNodeCountIsPatched(t *testing.T) {
	for _, tt := range []struct {
		effective, desired uint32
		patched            bool
	}{{1, 2, true}, {2, 1, true}, {0, 2, true}, {2, 2, false}, {0, 1, false}, {2, 0, false}} {
		c, _, _ := reconcileCluster(t, nil)
		p := &fakePatroni{}
		c.patroni = p
		patched, _, err := c.checkAndSetGlobalPostgreSQLConfiguration(&v1.Pod{}, cpov1.Patroni{SynchronousNodeCount: tt.effective},
			cpov1.Patroni{SynchronousNodeCount: tt.desired}, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, tt.patched, patched, "%+v", tt)
		if tt.patched {
			assert.Equal(t, map[string]interface{}{"synchronous_node_count": tt.desired}, p.config)
		}
	}
}
