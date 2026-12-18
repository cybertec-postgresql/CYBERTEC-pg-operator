package cluster

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const testRoleLabel = "member.cpo.opensource.cybertec.at/role"

func newRoleTestCluster(client k8sutil.KubernetesClient) *Cluster {
	cl := New(
		Config{OpConfig: config.Config{
			KubernetesUseConfigMaps: true,
			Resources: config.Resources{
				ClusterNameLabel: "cluster.cpo.opensource.cybertec.at/name",
				PodRoleLabel:     testRoleLabel,
			},
		}}, client, cpov1.Postgresql{}, logger, eventRecorder)
	cl.Name = "acid"
	cl.Namespace = "default"
	return cl
}

func TestPodRoleAcceptsPrimaryAndMaster(t *testing.T) {
	cl := newRoleTestCluster(k8sutil.KubernetesClient{})

	for label, want := range map[string]PostgresRole{
		"primary": Master,
		"master":  Master,
		"replica": Replica,
		"":        "",
	} {
		pod := &v1.Pod{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{testRoleLabel: label}}}
		assert.Equal(t, want, cl.podRole(pod), "label %q", label)
	}
}

func TestGetRolePodsFindsPrimaryAndMaster(t *testing.T) {
	client, clientSet := newFakeK8sTestClient()
	cl := newRoleTestCluster(client)

	for name, role := range map[string]string{"acid-0": "primary", "acid-1": "replica"} {
		_, err := clientSet.CoreV1().Pods("default").Create(context.TODO(), &v1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "default",
				Labels: map[string]string{
					"cluster.cpo.opensource.cybertec.at/name": "acid",
					testRoleLabel:                             role,
				},
			},
		}, metav1.CreateOptions{})
		assert.NoError(t, err)
	}

	pods, err := cl.getRolePods(Master)
	assert.NoError(t, err)
	if assert.Len(t, pods, 1) {
		assert.Equal(t, "acid-0", pods[0].Name)
	}

	// an older image still labels the leader "master"
	pod, _ := clientSet.CoreV1().Pods("default").Get(context.TODO(), "acid-0", metav1.GetOptions{})
	pod.Labels[testRoleLabel] = "master"
	_, err = clientSet.CoreV1().Pods("default").Update(context.TODO(), pod, metav1.UpdateOptions{})
	assert.NoError(t, err)

	pods, err = cl.getRolePods(Master)
	assert.NoError(t, err)
	if assert.Len(t, pods, 1) {
		assert.Equal(t, "acid-0", pods[0].Name)
	}

	pods, err = cl.getRolePods(Replica)
	assert.NoError(t, err)
	if assert.Len(t, pods, 1) {
		assert.Equal(t, "acid-1", pods[0].Name)
	}
}

func TestMasterServiceSelectsPrimaryByDefault(t *testing.T) {
	cl := newRoleTestCluster(k8sutil.KubernetesClient{})
	spec := cpov1.PostgresSpec{}

	selector := cl.generateService(Master, &spec).Spec.Selector
	assert.Equal(t, "primary", selector[testRoleLabel])

	// object labels and the replica service are unchanged
	assert.Equal(t, "master", cl.generateService(Master, &spec).Labels[testRoleLabel])
	assert.Equal(t, "replica", cl.generateService(Replica, &spec).Spec.Selector[testRoleLabel])
}

func TestLeaderRoleForImage(t *testing.T) {
	for image, want := range map[string]PostgresRole{
		"containers.cybertec.at/cybertec-pg-container/postgres:rocky9-18.6-1": Master,
		"containers.cybertec.at/cybertec-pg-container/postgres:rocky9-18.6-2": Master,
		"containers.cybertec.at/cybertec-pg-container/postgres:rocky9-18.7-2": Master,
		"containers.cybertec.at/cybertec-pg-container/postgres:rocky9-19.0-1": Primary,
		"registry/fi-postgresql:17.12-2":                                      Primary,
		"registry/postgres:latest":                                            Primary,
		"": Primary,
	} {
		assert.Equal(t, want, leaderRoleForImage(image), "image %q", image)
	}
}

func TestMasterServiceKeepsLeaderLabelDuringImageUpdate(t *testing.T) {
	client, clientSet := newFakeK8sTestClient()
	cl := newRoleTestCluster(client)
	cl.OpConfig.DockerImage = "registry/postgres:rocky9-19.0-1"
	spec := cpov1.PostgresSpec{}

	// no leader yet, the image in the manifest decides
	assert.Equal(t, "primary", cl.generateService(Master, &spec).Spec.Selector[testRoleLabel])

	// manifest already points to the new image, the leader still carries master
	_, err := clientSet.CoreV1().Pods("default").Create(context.TODO(), &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "acid-0",
			Namespace: "default",
			Labels: map[string]string{
				"cluster.cpo.opensource.cybertec.at/name": "acid",
				testRoleLabel:                             "master",
			},
		},
	}, metav1.CreateOptions{})
	assert.NoError(t, err)
	assert.Equal(t, "master", cl.generateService(Master, &spec).Spec.Selector[testRoleLabel])

	// after the switchover the new leader carries primary
	pod, _ := clientSet.CoreV1().Pods("default").Get(context.TODO(), "acid-0", metav1.GetOptions{})
	pod.Labels[testRoleLabel] = "primary"
	_, err = clientSet.CoreV1().Pods("default").Update(context.TODO(), pod, metav1.UpdateOptions{})
	assert.NoError(t, err)
	assert.Equal(t, "primary", cl.generateService(Master, &spec).Spec.Selector[testRoleLabel])
}
