package cluster

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
)

func TestMultisitePrimaryLoadBalancer(t *testing.T) {
	c := New(Config{}, k8sutil.KubernetesClient{}, cpov1.Postgresql{}, logger, eventRecorder)
	c.OpConfig.Multisite.Enable = ptr.To(true)

	tests := []struct {
		name      string
		instances int32
		manifest  *bool
		expected  bool
	}{
		{"instances", 2, nil, true},
		{"instances, load balancer disabled in the manifest", 2, ptr.To(false), true},
		{"no instances", 0, nil, true},
		{"no instances, load balancer enabled", 0, ptr.To(true), true},
		{"no instances, load balancer disabled", 0, ptr.To(false), false},
	}
	for _, tt := range tests {
		spec := cpov1.PostgresSpec{NumberOfInstances: tt.instances, EnableMasterLoadBalancer: tt.manifest}
		assert.Equal(t, tt.expected, c.shouldCreateLoadBalancerForService(Master, &spec), tt.name)
	}
}

func TestWaitForLoadBalancerOfFirstInstances(t *testing.T) {
	clientSet := fake.NewSimpleClientset()
	client := k8sutil.KubernetesClient{ServicesGetter: clientSet.CoreV1()}
	pg := cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{Name: "acid-test", Namespace: "default"},
		Spec:       cpov1.PostgresSpec{NumberOfInstances: 2},
	}
	c := New(Config{OpConfig: config.Config{Resources: config.Resources{
		ResourceCheckInterval: time.Millisecond,
		ResourceCheckTimeout:  20 * time.Millisecond,
	}}}, client, pg, logger, eventRecorder)
	c.Name, c.Namespace = pg.Name, pg.Namespace
	c.OpConfig.Multisite.Enable = ptr.To(true)
	c.Statefulset = &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: ptr.To(int32(0))}}

	svc, err := clientSet.CoreV1().Services(c.Namespace).Create(context.TODO(),
		&v1.Service{ObjectMeta: metav1.ObjectMeta{Name: c.serviceName(Master)}}, metav1.CreateOptions{})
	require.NoError(t, err)
	assert.ErrorContains(t, c.waitForLoadBalancerOfFirstInstances(), "address of the primary load balancer")

	svc.Status.LoadBalancer.Ingress = []v1.LoadBalancerIngress{{IP: "192.0.2.10"}}
	_, err = clientSet.CoreV1().Services(c.Namespace).UpdateStatus(context.TODO(), svc, metav1.UpdateOptions{})
	require.NoError(t, err)
	assert.NoError(t, c.waitForLoadBalancerOfFirstInstances())

	// a statefulset which already runs pods is not held up
	c.Statefulset.Spec.Replicas = ptr.To(int32(2))
	require.NoError(t, clientSet.CoreV1().Services(c.Namespace).Delete(context.TODO(), svc.Name, metav1.DeleteOptions{}))
	assert.NoError(t, c.waitForLoadBalancerOfFirstInstances())
}
