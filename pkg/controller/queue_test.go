package controller

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	logrustest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
)

func newQueueTestController() *Controller {
	c := NewController(&spec.ControllerConfig{}, "")
	c.opConfig.Workers = 1
	c.clusterEventQueues = []*cache.FIFO{newClusterEventQueue()}
	c.postgresqlInformer = cache.NewSharedIndexInformer(&cache.ListWatch{}, &cpov1.Postgresql{}, 0, cache.Indexers{})
	return c
}

func postgresqlVersion(generation int64) *cpov1.Postgresql {
	pg := &cpov1.Postgresql{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "c1", UID: types.UID("uid"), Generation: generation}}
	pg.Spec.NumberOfInstances = int32(generation)
	return pg
}

func popEvent(t *testing.T, c *Controller) ClusterEvent {
	t.Helper()
	require.NotEmpty(t, c.clusterEventQueues[0].ListKeys(), "the queue is empty")
	obj, err := c.clusterEventQueues[0].Pop(func(interface{}, bool) error { return nil })
	require.NoError(t, err)
	return obj.(ClusterEvent)
}

func TestReplacedUpdateKeepsTheOldestOldSpec(t *testing.T) {
	c := newQueueTestController()
	c.postgresqlUpdate(postgresqlVersion(1), postgresqlVersion(2))
	c.postgresqlUpdate(postgresqlVersion(2), postgresqlVersion(3))
	c.postgresqlUpdate(postgresqlVersion(3), postgresqlVersion(4))

	event := popEvent(t, c)
	require.EqualValues(t, 1, event.OldSpec.Generation)
	require.EqualValues(t, 4, event.NewSpec.Generation)
	require.Empty(t, c.clusterEventQueues[0].ListKeys())

	c.postgresqlUpdate(postgresqlVersion(4), postgresqlVersion(5))
	require.EqualValues(t, 4, popEvent(t, c).OldSpec.Generation, "the processed update must not be repeated")
}

// A worker takes an update out of the queue between the lookup and the replacement by the next one.
func TestUpdateMergedWithAProcessedOne(t *testing.T) {
	c := newQueueTestController()
	c.postgresqlUpdate(postgresqlVersion(1), postgresqlVersion(2))
	first := popEvent(t, c)
	second := first
	second.NewSpec = postgresqlVersion(3)
	require.NoError(t, c.clusterEventQueues[0].Add(second))

	c.detachQueuedUpdate(first)
	event := popEvent(t, c)
	require.EqualValues(t, 2, event.OldSpec.Generation)
	require.EqualValues(t, 3, event.NewSpec.Generation)
}

// No change may be lost or repeated, whatever the worker does while the updates arrive.
func TestQueuedUpdatesAreAChain(t *testing.T) {
	const last = 2000
	c := newQueueTestController()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := int64(1); i < last; i++ {
			c.postgresqlUpdate(postgresqlVersion(i), postgresqlVersion(i+1))
		}
	}()
	for generation := int64(1); generation < last; {
		obj, err := c.clusterEventQueues[0].Pop(func(interface{}, bool) error { return nil })
		require.NoError(t, err)
		event := obj.(ClusterEvent)
		c.detachQueuedUpdate(event)
		require.Equal(t, generation, event.OldSpec.Generation)
		generation = event.NewSpec.Generation
	}
	wg.Wait()
}

func TestSyncUsesTheLatestSpec(t *testing.T) {
	c := newQueueTestController()
	queued := postgresqlVersion(2)
	client := fakecpov1.NewSimpleClientset(postgresqlVersion(2))
	c.KubeClient.PostgresqlsGetter = client.CpoV1()
	require.EqualValues(t, 2, c.latestSpec(queued).Generation, "unknown to the informer")

	store := func(change func(*cpov1.Postgresql)) {
		pg := postgresqlVersion(3)
		change(pg)
		require.NoError(t, c.postgresqlInformer.GetStore().Add(pg))
	}
	store(func(*cpov1.Postgresql) {})
	latest := c.latestSpec(queued)
	require.EqualValues(t, 3, latest.Spec.NumberOfInstances)
	latest.Spec.NumberOfInstances = 9
	require.EqualValues(t, 3, c.latestSpec(queued).Spec.NumberOfInstances, "the object of the informer must not change")

	for name, change := range map[string]func(*cpov1.Postgresql){
		"older":            func(pg *cpov1.Postgresql) { pg.Generation = 1 },
		"another resource": func(pg *cpov1.Postgresql) { pg.UID = "other" },
		"invalid":          func(pg *cpov1.Postgresql) { pg.Error = "invalid" },
		"not owned": func(pg *cpov1.Postgresql) {
			pg.Annotations = map[string]string{"cpo.opensource.cybertec.at/controller": "x"}
		},
	} {
		store(change)
		require.EqualValues(t, 2, c.latestSpec(queued).Spec.NumberOfInstances, name)
	}
}

func TestSyncOfADeletedClusterIsSkipped(t *testing.T) {
	for _, state := range []string{"deleted", "created again", "unknown"} {
		t.Run(state, func(t *testing.T) {
			c := newQueueTestController()
			client := fakecpov1.NewSimpleClientset()
			c.KubeClient.PostgresqlsGetter = client.CpoV1()
			switch state {
			case "created again":
				again := postgresqlVersion(1)
				again.UID = "other"
				_, err := client.CpoV1().Postgresqls("ns").Create(context.TODO(), again, metav1.CreateOptions{})
				require.NoError(t, err)
				require.NoError(t, c.postgresqlInformer.GetStore().Add(again))
			case "unknown":
				client.PrependReactor("get", "postgresqls", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, errors.New("not now")
				})
				require.NotNil(t, c.latestSpec(postgresqlVersion(2)))
				return
			}
			for _, event := range []EventType{EventSync, EventRepair} {
				c.processEvent(ClusterEvent{EventType: event, NewSpec: postgresqlVersion(2)})
			}
			require.Empty(t, c.clusters)
		})
	}
}

func TestDeletionMissedByTheWatch(t *testing.T) {
	c := newQueueTestController()
	c.postgresqlUpdate(postgresqlVersion(1), postgresqlVersion(2))
	c.postgresqlDelete(cache.DeletedFinalStateUnknown{Key: "ns/c1", Obj: postgresqlVersion(2)})
	event := popEvent(t, c)
	require.Equal(t, EventDelete, event.EventType)
	require.Equal(t, "c1", event.OldSpec.Name)
	require.Empty(t, c.clusterEventQueues[0].ListKeys())

	c.postgresqlDelete(cache.DeletedFinalStateUnknown{Key: "ns/c1"})
	require.Empty(t, c.clusterEventQueues[0].ListKeys())
}

func TestRepairOfAnUnknownCluster(t *testing.T) {
	c := newQueueTestController()
	c.KubeClient.PostgresqlsGetter = fakecpov1.NewSimpleClientset(postgresqlVersion(1)).CpoV1()
	c.processEvent(ClusterEvent{EventType: EventRepair, NewSpec: postgresqlVersion(1)})
	require.Empty(t, c.clusters)
}

func TestRepairPeriodShorterThanResyncPeriod(t *testing.T) {
	failed := postgresqlVersion(1)
	failed.Status.PostgresClusterStatus = cpov1.ClusterStatusSyncFailed
	running := postgresqlVersion(1)
	running.Name, running.UID = "c2", "uid2"
	running.Status.PostgresClusterStatus = cpov1.ClusterStatusRunning

	c := newQueueTestController()
	client := fakecpov1.NewSimpleClientset()
	client.PrependReactor("list", "postgresqls", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &cpov1.PostgresqlList{Items: []cpov1.Postgresql{*failed, *running}}, nil
	})
	c.KubeClient.PostgresqlsGetter = client.CpoV1()
	c.opConfig.RepairPeriod = 10 * time.Millisecond
	c.opConfig.ResyncPeriod = time.Hour

	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go c.clusterResync(stopCh, &wg)
	require.Eventually(t, func() bool { return len(c.clusterEventQueues[0].ListKeys()) > 0 }, 5*time.Second, 5*time.Millisecond)
	close(stopCh)
	wg.Wait()
	require.Equal(t, []string{queueClusterKey(EventRepair, "uid")}, c.clusterEventQueues[0].ListKeys())
}

func TestTeamClusterListIsACopy(t *testing.T) {
	c := newQueueTestController()
	c.teamClusters["a"] = []spec.NamespacedName{{Namespace: "ns", Name: "c1"}}
	c.TeamClusterList()["a"][0].Name = "changed"
	require.Equal(t, "c1", c.teamClusters["a"][0].Name)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 1000 {
			c.clustersMu.Lock()
			c.teamClusters[fmt.Sprint(i)] = nil
			c.clustersMu.Unlock()
		}
	}()
	for range 1000 {
		for range c.TeamClusterList() {
		}
	}
	wg.Wait()
}

// An update waits in front of a sync: the sync must not bring the older spec back.
func TestProcessedSyncUsesTheLatestSpec(t *testing.T) {
	c := newQueueTestController()
	client := fake.NewSimpleClientset()
	c.KubeClient.ServiceAccountsGetter = client.CoreV1()
	c.KubeClient.RoleBindingsGetter = client.RbacV1()
	c.KubeClient.PostgresqlsGetter = fakecpov1.NewSimpleClientset().CpoV1()
	c.PodServiceAccount = &v1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "pod"}}
	c.PodServiceAccountRoleBinding = &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "pod"}}
	// the name does not match: the message shows the team of the used spec and nothing is created
	c.opConfig.EnableTeamIdClusternamePrefix = true
	log := logrustest.NewLocal(c.logger.Logger)

	outdated, current := postgresqlVersion(2), postgresqlVersion(3)
	outdated.Spec.TeamID, current.Spec.TeamID = "outdated", "current"
	require.NoError(t, c.postgresqlInformer.GetStore().Add(current))
	c.processEvent(ClusterEvent{EventType: EventSync, NewSpec: outdated})
	require.Contains(t, log.LastEntry().Message, "current")
}
