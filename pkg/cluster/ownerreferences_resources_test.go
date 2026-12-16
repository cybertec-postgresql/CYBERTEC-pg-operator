package cluster

import (
	"context"
	"testing"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func newFakeOwnerReferenceKubeClient(objs ...runtime.Object) (k8sutil.KubernetesClient, *fake.Clientset) {
	clientset := fake.NewSimpleClientset(objs...)
	return k8sutil.KubernetesClient{
		SecretsGetter:                clientset.CoreV1(),
		ConfigMapsGetter:             clientset.CoreV1(),
		ServicesGetter:               clientset.CoreV1(),
		EndpointsGetter:              clientset.CoreV1(),
		PodsGetter:                   clientset.CoreV1(),
		PersistentVolumeClaimsGetter: clientset.CoreV1(),
		StatefulSetsGetter:           clientset.AppsV1(),
	}, clientset
}

func newOwnerReferenceClusterWithClient(enabled bool, client k8sutil.KubernetesClient) *Cluster {
	cluster := newOwnerReferenceTestCluster(enabled)
	cluster.KubeClient = client
	return cluster
}

func TestSecretOwnerReferencesForTDESecret(t *testing.T) {
	tests := []struct {
		name                  string
		enableOwnerReferences *bool
		enableSecretsDeletion *bool
		wantOwnerReferences   bool
	}{
		{
			name:                  "owner references enabled and secrets deletion enabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.True(),
			wantOwnerReferences:   true,
		},
		{
			name:                  "owner references enabled and secrets deletion disabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.False(),
			wantOwnerReferences:   false,
		},
		{
			name:                  "owner references enabled and secrets deletion unset",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: nil,
			wantOwnerReferences:   true,
		},
		{
			name:                  "owner references disabled",
			enableOwnerReferences: util.False(),
			enableSecretsDeletion: util.True(),
			wantOwnerReferences:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, clientset := newFakeOwnerReferenceKubeClient()
			cluster := newOwnerReferenceClusterWithClient(true, client)
			cluster.OpConfig.EnableOwnerReferences = tt.enableOwnerReferences
			cluster.OpConfig.EnableSecretsDeletion = tt.enableSecretsDeletion
			cluster.Spec.TDE = &cpov1.TDE{Enable: true}

			require.NoError(t, cluster.createTDESecret())

			secret, err := clientset.CoreV1().Secrets(cluster.Namespace).Get(
				context.TODO(), cluster.getTDESecretName(), metav1.GetOptions{})
			require.NoError(t, err)
			if tt.wantOwnerReferences {
				assert.Equal(t, cluster.ownerReferences(), secret.OwnerReferences)
			} else {
				assert.Empty(t, secret.OwnerReferences)
			}
		})
	}
}

func TestSecretOwnerReferencesForPgbackrestCertSecret(t *testing.T) {
	tests := []struct {
		name                  string
		enableOwnerReferences *bool
		enableSecretsDeletion *bool
		wantOwnerReferences   bool
	}{
		{
			name:                  "owner references enabled and secrets deletion enabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.True(),
			wantOwnerReferences:   true,
		},
		{
			name:                  "owner references enabled and secrets deletion disabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.False(),
			wantOwnerReferences:   false,
		},
		{
			name:                  "owner references disabled",
			enableOwnerReferences: util.False(),
			enableSecretsDeletion: util.True(),
			wantOwnerReferences:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, clientset := newFakeOwnerReferenceKubeClient()
			cluster := newOwnerReferenceClusterWithClient(true, client)
			cluster.OpConfig.EnableOwnerReferences = tt.enableOwnerReferences
			cluster.OpConfig.EnableSecretsDeletion = tt.enableSecretsDeletion

			require.NoError(t, cluster.createPgbackrestCertSecret(cluster.getPgbackrestCertSecretName()))

			secret, err := clientset.CoreV1().Secrets(cluster.Namespace).Get(
				context.TODO(), cluster.getPgbackrestCertSecretName(), metav1.GetOptions{})
			require.NoError(t, err)
			if tt.wantOwnerReferences {
				assert.Equal(t, cluster.ownerReferences(), secret.OwnerReferences)
			} else {
				assert.Empty(t, secret.OwnerReferences)
			}
		})
	}
}

func TestDeleteSecretRespectsSecretsDeletion(t *testing.T) {
	tests := []struct {
		name                  string
		enableSecretsDeletion *bool
		wantDeleted           bool
	}{
		{
			name:                  "secrets deletion enabled",
			enableSecretsDeletion: util.True(),
			wantDeleted:           true,
		},
		{
			name:                  "secrets deletion disabled",
			enableSecretsDeletion: util.False(),
			wantDeleted:           false,
		},
		{
			name:                  "secrets deletion unset defaults to enabled",
			enableSecretsDeletion: nil,
			wantDeleted:           true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := &v1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-secret",
					Namespace: "default",
					UID:       "test-secret-uid",
				},
			}
			client, clientset := newFakeOwnerReferenceKubeClient(secret)
			cluster := newOwnerReferenceClusterWithClient(true, client)
			cluster.OpConfig.EnableSecretsDeletion = tt.enableSecretsDeletion

			require.NoError(t, cluster.deleteSecret(secret.UID, *secret))

			_, err := clientset.CoreV1().Secrets(secret.Namespace).Get(context.TODO(), secret.Name, metav1.GetOptions{})
			if tt.wantDeleted {
				assert.True(t, apierrors.IsNotFound(err))
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestDeletePgbackrestRepoHostObjectsRespectsSecretsDeletion(t *testing.T) {
	tests := []struct {
		name                  string
		enableSecretsDeletion *bool
		wantSecretDeleted     bool
	}{
		{
			name:                  "secrets deletion enabled",
			enableSecretsDeletion: util.True(),
			wantSecretDeleted:     true,
		},
		{
			name:                  "secrets deletion disabled",
			enableSecretsDeletion: util.False(),
			wantSecretDeleted:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := &v1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-cluster-pgbackrest-cert",
					Namespace: "default",
				},
			}
			client, clientset := newFakeOwnerReferenceKubeClient(secret)
			cluster := newOwnerReferenceClusterWithClient(true, client)
			cluster.OpConfig.EnableSecretsDeletion = tt.enableSecretsDeletion

			require.NoError(t, cluster.deletePgbackrestRepoHostObjects())

			_, err := clientset.CoreV1().Secrets(secret.Namespace).Get(context.TODO(), secret.Name, metav1.GetOptions{})
			if tt.wantSecretDeleted {
				assert.True(t, apierrors.IsNotFound(err))
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestSyncSecretOwnerReferences(t *testing.T) {
	tests := []struct {
		name                  string
		enableOwnerReferences *bool
		enableSecretsDeletion *bool
		existingOwnerRefs     []metav1.OwnerReference
		wantOwnerReferences   bool
	}{
		{
			name:                  "adds owner reference when enabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.True(),
			wantOwnerReferences:   true,
		},
		{
			name:                  "removes owner reference when secrets deletion is disabled",
			enableOwnerReferences: util.True(),
			enableSecretsDeletion: util.False(),
			existingOwnerRefs:     []metav1.OwnerReference{{Name: "old-owner"}},
			wantOwnerReferences:   false,
		},
		{
			name:                  "removes owner reference when owner references are disabled",
			enableOwnerReferences: util.False(),
			enableSecretsDeletion: util.True(),
			existingOwnerRefs:     []metav1.OwnerReference{{Name: "old-owner"}},
			wantOwnerReferences:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := &v1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:            "test-cluster-tde",
					Namespace:       "default",
					OwnerReferences: tt.existingOwnerRefs,
				},
			}
			client, clientset := newFakeOwnerReferenceKubeClient(secret)
			cluster := newOwnerReferenceClusterWithClient(true, client)
			cluster.OpConfig.EnableOwnerReferences = tt.enableOwnerReferences
			cluster.OpConfig.EnableSecretsDeletion = tt.enableSecretsDeletion

			require.NoError(t, cluster.syncSecretOwnerReferences(secret.Name))

			updated, err := clientset.CoreV1().Secrets(secret.Namespace).Get(
				context.TODO(), secret.Name, metav1.GetOptions{})
			require.NoError(t, err)
			if tt.wantOwnerReferences {
				assert.Equal(t, cluster.ownerReferences(), updated.OwnerReferences)
			} else {
				assert.Empty(t, updated.OwnerReferences)
			}
		})
	}

	t.Run("missing secret is ignored", func(t *testing.T) {
		client, _ := newFakeOwnerReferenceKubeClient()
		cluster := newOwnerReferenceClusterWithClient(true, client)
		require.NoError(t, cluster.syncSecretOwnerReferences("missing-secret"))
	})
}

func newOwnerReferenceClusterWithPgbackrest() *Cluster {
	cluster := newOwnerReferenceTestCluster(true)
	cluster.Spec.Backup = &cpov1.Backup{
		Pgbackrest: &cpov1.Pgbackrest{
			Repos: []cpov1.Repo{{
				Name:     "repo1",
				Storage:  "s3",
				Resource: "test-bucket",
				Endpoint: "https://s3.example.com",
				Region:   "eu-central-1",
			}},
		},
	}
	cluster.Spec.Clone = &cpov1.CloneDescription{
		Pgbackrest: &cpov1.PgbackrestClone{
			Repo: cpov1.Repo{
				Name:     "repo1",
				Storage:  "s3",
				Resource: "test-bucket",
				Endpoint: "https://s3.example.com",
				Region:   "eu-central-1",
			},
		},
	}
	return cluster
}

func TestOwnerReferencesForPgbackrestConfigMaps(t *testing.T) {
	cluster := newOwnerReferenceClusterWithPgbackrest()
	references := cluster.ownerReferences()
	require.Len(t, references, 1)

	configMap, err := cluster.generatePgbackrestConfigmap()
	require.NoError(t, err)
	assert.Equal(t, references, configMap.OwnerReferences)

	repoHostConfigMap, err := cluster.generatePgbackrestRepoHostConfigmap()
	require.NoError(t, err)
	assert.Equal(t, references, repoHostConfigMap.OwnerReferences)

	cloneConfigMap, err := cluster.generatePgbackrestCloneConfigmap(cluster.Spec.Clone)
	require.NoError(t, err)
	assert.Equal(t, references, cloneConfigMap.OwnerReferences)

	restoreConfigMap, err := cluster.generatePgbackrestRestoreConfigmap(&cpov1.Restore{ID: "1", Repo: "repo1"})
	require.NoError(t, err)
	assert.Equal(t, references, restoreConfigMap.OwnerReferences)

	cluster.OpConfig.EnableOwnerReferences = util.False()
	configMap, err = cluster.generatePgbackrestConfigmap()
	require.NoError(t, err)
	assert.Empty(t, configMap.OwnerReferences)
}

func TestSyncPgbackrestConfigMapOwnerReferences(t *testing.T) {
	cluster := newOwnerReferenceClusterWithPgbackrest()
	client, clientset := newFakeOwnerReferenceKubeClient()
	cluster.KubeClient = client

	existing := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cluster.getPgbackrestConfigmapName(),
			Namespace: cluster.Namespace,
		},
		Data: map[string]string{"pgbackrest_instance.conf": "old"},
	}
	_, err := clientset.CoreV1().ConfigMaps(cluster.Namespace).Create(context.TODO(), existing, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, cluster.updatePgbackrestConfig(existing))

	updated, err := clientset.CoreV1().ConfigMaps(cluster.Namespace).Get(
		context.TODO(), existing.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, cluster.ownerReferences(), updated.OwnerReferences)
	assert.Contains(t, updated.Data["pgbackrest_instance.conf"], "repo1-type = s3")
}

func TestRefreshRestoreConfigMapUpdatesOwnerReferences(t *testing.T) {
	cluster := newOwnerReferenceClusterWithPgbackrest()
	client, clientset := newFakeOwnerReferenceKubeClient()
	cluster.KubeClient = client

	existing := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:        cluster.getPgbackrestRestoreConfigmapName(),
			Namespace:   cluster.Namespace,
			Annotations: map[string]string{restoreSpecAnnotation: `{"id":"1"}`},
		},
		Data: map[string]string{"restore_enable": "true"},
	}
	_, err := clientset.CoreV1().ConfigMaps(cluster.Namespace).Create(context.TODO(), existing, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, cluster.refreshRestoreConfigMap())

	updated, err := clientset.CoreV1().ConfigMaps(cluster.Namespace).Get(
		context.TODO(), existing.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, cluster.ownerReferences(), updated.OwnerReferences)
	assert.Equal(t, existing.Annotations, updated.Annotations)
	assert.Equal(t, existing.Data, updated.Data)
}

func TestSyncPatroniResourcesOwnerReferences(t *testing.T) {
	tests := []struct {
		name            string
		useConfigMaps   bool
		resourceObjects []runtime.Object
	}{
		{
			name:          "endpoints mode",
			useConfigMaps: false,
			resourceObjects: []runtime.Object{
				&v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test-cluster-config",
						Namespace:   "default",
						Annotations: map[string]string{"patroni": "annotation"},
					},
				},
				&v1.Endpoints{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test-cluster-leader",
						Namespace:   "default",
						Annotations: map[string]string{"patroni": "annotation"},
					},
					Subsets: []v1.EndpointSubset{{Addresses: []v1.EndpointAddress{{IP: "10.0.0.1"}}}},
				},
			},
		},
		{
			name:          "configmaps mode",
			useConfigMaps: true,
			resourceObjects: []runtime.Object{
				&v1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test-cluster-config",
						Namespace:   "default",
						Annotations: map[string]string{"patroni": "annotation"},
					},
				},
				&v1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test-cluster-leader",
						Namespace:   "default",
						Annotations: map[string]string{"patroni": "annotation"},
					},
					Data: map[string]string{"leader": "pod-0"},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, clientset := newFakeOwnerReferenceKubeClient(tt.resourceObjects...)
			cluster := newOwnerReferenceClusterWithClient(true, client)
			cluster.OpConfig.KubernetesUseConfigMaps = tt.useConfigMaps

			require.NoError(t, cluster.syncPatroniResources())

			service, err := clientset.CoreV1().Services(cluster.Namespace).Get(
				context.TODO(), "test-cluster-config", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, cluster.ownerReferences(), service.OwnerReferences)
			assert.Equal(t, "annotation", service.Annotations["patroni"])

			if tt.useConfigMaps {
				cm, err := clientset.CoreV1().ConfigMaps(cluster.Namespace).Get(
					context.TODO(), "test-cluster-leader", metav1.GetOptions{})
				require.NoError(t, err)
				assert.Equal(t, cluster.ownerReferences(), cm.OwnerReferences)
				assert.Equal(t, "pod-0", cm.Data["leader"])
				assert.Equal(t, "annotation", cm.Annotations["patroni"])
			} else {
				ep, err := clientset.CoreV1().Endpoints(cluster.Namespace).Get(
					context.TODO(), "test-cluster-leader", metav1.GetOptions{})
				require.NoError(t, err)
				assert.Equal(t, cluster.ownerReferences(), ep.OwnerReferences)
				assert.Len(t, ep.Subsets, 1)
				assert.Equal(t, "annotation", ep.Annotations["patroni"])
			}
		})
	}

	t.Run("missing resources are ignored", func(t *testing.T) {
		client, _ := newFakeOwnerReferenceKubeClient()
		cluster := newOwnerReferenceClusterWithClient(true, client)
		require.NoError(t, cluster.syncPatroniResources())
	})
}
