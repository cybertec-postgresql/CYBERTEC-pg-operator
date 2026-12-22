package controller

import (
	"fmt"
	"sync"
	"testing"

	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/cluster"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/ringlog"
	"github.com/stretchr/testify/require"
)

// The hook looked for another field name than the loggers set: the logs of clusters and workers were always empty.
func TestClusterAndWorkerLogs(t *testing.T) {
	c := newUtilTestController()
	name := spec.NamespacedName{Namespace: "ns", Name: "c1"}
	c.clusterLogs[name] = ringlog.New(10)
	c.workerLogs = map[uint32]ringlog.RingLogger{2: ringlog.New(10)}

	c.logger.Warn("no cluster")
	c.logger.WithField("worker", uint32(2)).WithField(cluster.LogFieldName, name).Warn("of the worker")
	c.logger.WithField(cluster.LogFieldName, name).Warn("of the cluster")
	c.logger.WithField("worker", uint32(7)).WithField(cluster.LogFieldName, name).Warn("unknown worker")

	for range 2 { // reading a log must not change the other one
		logs, err := c.ClusterLogs("ns", "c1")
		require.NoError(t, err)
		require.Len(t, logs, 3)
		require.Equal(t, "of the worker", logs[0].Message)
		require.Nil(t, logs[0].ClusterName)
		require.EqualValues(t, 2, *logs[0].Worker)

		logs, err = c.WorkerLogs(2)
		require.NoError(t, err)
		require.Len(t, logs, 1)
		require.Nil(t, logs[0].Worker)
		require.Equal(t, name, *logs[0].ClusterName)
	}
}

// The informer, the resync and the status requests ask for the worker of a cluster at the same time.
func TestClusterWorkerIDConcurrently(t *testing.T) {
	c := newUtilTestController()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 500 {
				c.clusterWorkerID(spec.NamespacedName{Namespace: "ns", Name: fmt.Sprint(i)})
			}
		}()
	}
	wg.Wait()
	require.Len(t, c.clusterWorkers, 500)
	perWorker := map[uint32]int{}
	for _, id := range c.clusterWorkers {
		perWorker[id]++
	}
	require.Len(t, perWorker, 4)
	for id, n := range perWorker {
		require.Equal(t, 125, n, "worker %d", id)
	}
}
