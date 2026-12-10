package cluster

import (
	"context"
	"strings"
	"testing"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPersistMajorVersionUpgradeLog(t *testing.T) {
	client, _, _ := newFakeK8sClientForLifecycle()
	c := newLifecycleCluster(client, cpov1.ClusterStatusRunning, 1, "", 0, nil)
	c.OpConfig.ClusterLabels = map[string]string{"application": "cpo"}
	c.OpConfig.ClusterNameLabel = "cluster.cpo.opensource.cybertec.at/name"

	started := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	finished := started.Add(2 * time.Minute)
	configMapName := c.Name + cpov1.LastMajorUpgradeLogConfigMapSuffix

	require.NoError(t, c.persistMajorVersionUpgradeLog(
		"upgrade line 1\nupgrade line 2", true, 150000, 160000, started, finished))

	cm, err := client.ConfigMaps(c.Namespace).Get(context.Background(), configMapName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "success", cm.Data["status"])
	assert.Equal(t, "15", cm.Data["from-version"])
	assert.Equal(t, "16", cm.Data["to-version"])
	assert.Equal(t, "upgrade line 1\nupgrade line 2", cm.Data["log"])
	assert.Equal(t, "2026-12-10T10:00:00Z", cm.Data["started-at"])
	assert.Equal(t, "2026-12-10T10:02:00Z", cm.Data["finished-at"])
	assert.Equal(t, "cpo", cm.Labels["application"])
	assert.Equal(t, c.Name, cm.Labels["cluster.cpo.opensource.cybertec.at/name"])
	assert.Equal(t, "last-major-upgrade", cm.Labels["type"])

	require.NoError(t, c.persistMajorVersionUpgradeLog(
		"failure output", false, 150000, 160000, started, finished))

	cm, err = client.ConfigMaps(c.Namespace).Get(context.Background(), configMapName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "failure", cm.Data["status"])
	assert.Equal(t, "failure output", cm.Data["log"])

	longLog := strings.Repeat("x", lastMajorUpgradeLogMaxBytes+10)
	require.NoError(t, c.persistMajorVersionUpgradeLog(
		longLog, false, 150000, 160000, started, finished))

	cm, err = client.ConfigMaps(c.Namespace).Get(context.Background(), configMapName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(cm.Data["log"], "[log truncated]\n"))
	assert.LessOrEqual(t, len(cm.Data["log"]), lastMajorUpgradeLogMaxBytes+len("[log truncated]\n"))

	require.NoError(t, c.persistMajorVersionUpgradeLog(
		"bad \xff byte", false, 150000, 160000, started, finished))

	cm, err = client.ConfigMaps(c.Namespace).Get(context.Background(), configMapName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "bad \uFFFD byte", cm.Data["log"])
}
