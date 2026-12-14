package cluster

import (
	"context"
	batchv1 "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	"strings"
	"testing"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sFake "k8s.io/client-go/kubernetes/fake"
)

func newFakeK8sAnnotationsClient() (k8sutil.KubernetesClient, *k8sFake.Clientset) {
	clientSet := k8sFake.NewSimpleClientset()
	acidClientSet := fakecpov1.NewSimpleClientset()

	return k8sutil.KubernetesClient{
		PodDisruptionBudgetsGetter: clientSet.PolicyV1(),
		ServicesGetter:             clientSet.CoreV1(),
		StatefulSetsGetter:         clientSet.AppsV1(),
		PostgresqlsGetter:          acidClientSet.CpoV1(),
	}, clientSet
}

func TestInheritedAnnotations(t *testing.T) {
	testName := "test inheriting annotations from manifest"
	client, _ := newFakeK8sAnnotationsClient()
	clusterName := "acid-test-cluster"
	namespace := "default"
	annotationValue := "acid"
	role := Master

	pg := cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterName,
			Annotations: map[string]string{
				"owned-by": annotationValue,
			},
		},
		Spec: cpov1.PostgresSpec{
			EnableReplicaConnectionPooler: boolToPointer(true),
			Volume: cpov1.Volume{
				Size: "1Gi",
			},
		},
	}

	var cluster = New(
		Config{
			OpConfig: config.Config{
				ConnectionPooler: config.ConnectionPooler{
					ConnectionPoolerDefaultCPURequest:    "100m",
					ConnectionPoolerDefaultCPULimit:      "100m",
					ConnectionPoolerDefaultMemoryRequest: "100Mi",
					ConnectionPoolerDefaultMemoryLimit:   "100Mi",
					NumberOfInstances:                    k8sutil.Int32ToPointer(1),
				},
				PodManagementPolicy: "ordered_ready",
				Resources: config.Resources{
					ClusterLabels:        map[string]string{"application": "cpo"},
					ClusterNameLabel:     "cluster.cpo.opensource.cybertec.at/name",
					DefaultCPURequest:    "300m",
					DefaultCPULimit:      "300m",
					DefaultMemoryRequest: "300Mi",
					DefaultMemoryLimit:   "300Mi",
					InheritedAnnotations: []string{"owned-by"},
					PodRoleLabel:         "member.cpo.opensource.cybertec.at/role",
				},
			},
		}, client, pg, logger, eventRecorder)

	cluster.Name = clusterName
	cluster.Namespace = namespace

	// test annotationsSet function
	inheritedAnnotations := cluster.annotationsSet(nil)

	listOptions := metav1.ListOptions{
		LabelSelector: cluster.labelsSet(false).String(),
	}

	// check statefulset annotations
	_, err := cluster.createStatefulSet()
	assert.NoError(t, err)

	stsList, err := client.StatefulSets(namespace).List(context.TODO(), listOptions)
	assert.NoError(t, err)
	for _, sts := range stsList.Items {
		if !(util.MapContains(sts.ObjectMeta.Annotations, inheritedAnnotations)) {
			t.Errorf("%s: StatefulSet %v not inherited annotations %#v, got %#v", testName, sts.ObjectMeta.Name, inheritedAnnotations, sts.ObjectMeta.Annotations)
		}
		// pod template
		if !(util.MapContains(sts.Spec.Template.ObjectMeta.Annotations, inheritedAnnotations)) {
			t.Errorf("%s: pod template %v not inherited annotations %#v, got %#v", testName, sts.ObjectMeta.Name, inheritedAnnotations, sts.ObjectMeta.Annotations)
		}
		// pvc template
		if !(util.MapContains(sts.Spec.VolumeClaimTemplates[0].Annotations, inheritedAnnotations)) {
			t.Errorf("%s: PVC template %v not inherited annotations %#v, got %#v", testName, sts.ObjectMeta.Name, inheritedAnnotations, sts.ObjectMeta.Annotations)
		}
	}

	// check service annotations
	cluster.createService(Master)
	svcList, err := client.Services(namespace).List(context.TODO(), listOptions)
	assert.NoError(t, err)
	for _, svc := range svcList.Items {
		if !(util.MapContains(svc.ObjectMeta.Annotations, inheritedAnnotations)) {
			t.Errorf("%s: Service %v not inherited annotations %#v, got %#v", testName, svc.ObjectMeta.Name, inheritedAnnotations, svc.ObjectMeta.Annotations)
		}
	}

	// check pod disruption budget annotations
	cluster.createPodDisruptionBudget()
	pdbList, err := client.PodDisruptionBudgets(namespace).List(context.TODO(), listOptions)
	assert.NoError(t, err)
	for _, pdb := range pdbList.Items {
		if !(util.MapContains(pdb.ObjectMeta.Annotations, inheritedAnnotations)) {
			t.Errorf("%s: Pod Disruption Budget %v not inherited annotations %#v, got %#v", testName, pdb.ObjectMeta.Name, inheritedAnnotations, pdb.ObjectMeta.Annotations)
		}
	}

	// check pooler deployment annotations
	cluster.ConnectionPooler = map[PostgresRole]*ConnectionPoolerObjects{}
	cluster.ConnectionPooler[role] = &ConnectionPoolerObjects{
		Name:        cluster.connectionPoolerName(role),
		ClusterName: cluster.Name,
		Namespace:   cluster.Namespace,
		Role:        role,
	}
	deploy, err := cluster.generateConnectionPoolerDeployment(cluster.ConnectionPooler[role])
	assert.NoError(t, err)

	if !(util.MapContains(deploy.ObjectMeta.Annotations, inheritedAnnotations)) {
		t.Errorf("%s: Deployment %v not inherited annotations %#v, got %#v", testName, deploy.ObjectMeta.Name, inheritedAnnotations, deploy.ObjectMeta.Annotations)
	}

}

func Test_trimCronjobName(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "short name",
			args: args{
				name: "short-name",
			},
			want: "short-name",
		},
		{
			name: "long name",
			args: args{
				name: "very-very-very-very-very-very-very-very-very-long-db-name",
			},
			want: "very-very-very-very-very-very-very-very-very-long-db",
		},
		{
			name: "long name should not end with dash",
			args: args{
				name: "very-very-very-very-very-very-very-very-very-----------long-db-name",
			},
			want: "very-very-very-very-very-very-very-very-very",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := trimCronjobName(tt.args.name); got != tt.want {
				t.Errorf("trimCronjobName() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPrimaryAddressWaitsForUsableIngress(t *testing.T) {
	client, kube := newFakeK8sAnnotationsClient()
	c := &Cluster{KubeClient: client}
	c.Name, c.Namespace = "db", "default"
	c.OpConfig.ResourceCheckInterval = time.Millisecond
	c.OpConfig.ResourceCheckTimeout = 2 * time.Millisecond
	assert.Error(t, c.waitForPrimaryLoadBalancerIp())
	svc := &v1.Service{ObjectMeta: metav1.ObjectMeta{Name: c.Name, Namespace: c.Namespace}}
	svc.Status.LoadBalancer.Ingress = []v1.LoadBalancerIngress{{}}
	services := kube.CoreV1().Services(c.Namespace)
	_, err := services.Create(context.Background(), svc, metav1.CreateOptions{})
	assert.NoError(t, err)
	assert.Error(t, c.waitForPrimaryLoadBalancerIp())
	svc.Status.LoadBalancer.Ingress = append(svc.Status.LoadBalancer.Ingress, v1.LoadBalancerIngress{Hostname: "db.example.org"})
	_, err = services.UpdateStatus(context.Background(), svc, metav1.UpdateOptions{})
	assert.NoError(t, err)
	assert.NoError(t, c.waitForPrimaryLoadBalancerIp())
	address, err := c.getPrimaryLoadBalancerIp()
	assert.NoError(t, err)
	assert.Equal(t, "db.example.org", address)
}

func TestBackupScheduleNames(t *testing.T) {
	c := &Cluster{}
	c.Name = "short"
	assert.Equal(t, "pgbackrest-short-repo1-full", c.getPgbackrestJobName("repo1", "full"))
	c.Name = strings.Repeat("a", 35)
	assert.Equal(t, "pgbackrest-aaaaaaaaaaaaaaaaa-629362afc62c-repo1-full", c.getPgbackrestJobName("repo1", "full"))
	for _, length := range []int{30, 31, 34, 35, 63} {
		c.Name = strings.Repeat("a", length)
		seen := map[string]bool{}
		for _, repo := range []string{"repo1", "repo2"} {
			for _, kind := range []string{"full", "incr", "diff"} {
				name := c.getPgbackrestJobName(repo, kind)
				assert.LessOrEqual(t, len(name), 52)
				assert.False(t, seen[name], name)
				seen[name] = true
			}
		}
	}
}

func TestLegacyBackupScheduleOwnership(t *testing.T) {
	client, kube := newFakeK8sAnnotationsClient()
	client.CronJobsGetter = kube.BatchV1()
	c := &Cluster{KubeClient: client}
	c.Name, c.Namespace = strings.Repeat("a", 35), "default"
	c.OpConfig.ClusterNameLabel = "version"
	jobs := kube.BatchV1().CronJobs(c.Namespace)
	repos := []string{"repo1", "repo2"}
	for i, owner := range []string{c.Name, "other"} {
		job := &batchv1.CronJob{}
		job.Name = "pgbackrest-" + c.Name + "-" + repos[i]
		job.Labels = map[string]string{"version": owner, "member.cpo.opensource.cybertec.at/type": "backup-job"}
		_, err := jobs.Create(context.Background(), job, metav1.CreateOptions{})
		assert.NoError(t, err)
	}
	assert.NoError(t, c.removeLegacyBackupSchedules(repos, []string{"full"}))
	list, err := jobs.List(context.Background(), metav1.ListOptions{})
	assert.NoError(t, err)
	if assert.Len(t, list.Items, 1) {
		assert.Equal(t, "other", list.Items[0].Labels["version"])
	}
}
