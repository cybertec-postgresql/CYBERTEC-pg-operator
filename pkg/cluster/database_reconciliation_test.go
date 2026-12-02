package cluster

import (
	"context"
	"errors"

	"slices"

	"testing"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/patroni"

	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
)

type databaseReconciliationPatroni struct {
	patroni.Interface
}

func (databaseReconciliationPatroni) GetConfig(*v1.Pod) (cpov1.Patroni, map[string]string, error) {
	return cpov1.Patroni{LoopWait: 10}, map[string]string{"max_connections": "100"}, nil
}

func (databaseReconciliationPatroni) GetMemberData(*v1.Pod) (patroni.MemberData, error) {
	return patroni.MemberData{State: "running"}, nil
}

func (databaseReconciliationPatroni) IsLeader(*v1.Pod) (bool, error) {
	return true, nil
}
func newDatabaseReconciliationTestCluster(spec cpov1.PostgresSpec) *Cluster {
	spec.PostgresqlParam.PgVersion = "17"
	pg := cpov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{Name: "db-reconciliation", Namespace: "default"},
		Spec:       spec,
	}
	pgClient := fakecpov1.NewSimpleClientset(&pg)
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		sts := action.(k8stesting.CreateAction).GetObject().(*appsv1.StatefulSet)
		sts.Status.Replicas = *sts.Spec.Replicas
		return false, nil, nil
	})
	return New(Config{OpConfig: config.Config{
		PodManagementPolicy:     "ordered_ready",
		PatroniAPICheckInterval: time.Millisecond,
		PatroniAPICheckTimeout:  time.Second,
		Auth: config.Auth{
			SecretNameTemplate:  "{username}.{cluster}.credentials",
			SuperUsername:       "postgres",
			ReplicationUsername: "standby",
		},
		Resources: config.Resources{
			MaxInstances:          -1,
			ClusterNameLabel:      "cluster.cpo.opensource.cybertec.at/name",
			PodRoleLabel:          "member.cpo.opensource.cybertec.at/role",
			DefaultCPURequest:     "300m",
			DefaultCPULimit:       "300m",
			DefaultMemoryRequest:  "300Mi",
			DefaultMemoryLimit:    "300Mi",
			ResourceCheckInterval: time.Millisecond,
			ResourceCheckTimeout:  time.Second,
		},
	}}, k8sutil.KubernetesClient{
		PostgresqlsGetter:            pgClient.CpoV1(),
		ServicesGetter:               client.CoreV1(),
		EndpointsGetter:              client.CoreV1(),
		SecretsGetter:                client.CoreV1(),
		ConfigMapsGetter:             client.CoreV1(),
		PodsGetter:                   client.CoreV1(),
		PersistentVolumeClaimsGetter: client.CoreV1(),
		StatefulSetsGetter:           client.AppsV1(),
		DeploymentsGetter:            client.AppsV1(),
		PodDisruptionBudgetsGetter:   client.PolicyV1(),
		CronJobsGetter:               client.BatchV1(),
	}, pg, logger, record.NewFakeRecorder(32))
}

func TestCreateContinuesAfterMonitoringError(t *testing.T) {
	cluster := newDatabaseReconciliationTestCluster(cpov1.PostgresSpec{
		NumberOfInstances: 1,
		Volume:            cpov1.Volume{Size: "1Gi"},
		Monitoring:        &cpov1.Monitoring{},
		Patroni: cpov1.Patroni{Slots: map[string]map[string]string{
			"existing_slot": {"type": "physical"},
		}},
	})

	called := false
	err := cluster.create(func() error {
		called = true
		return errors.New("monitoring DDL failed")
	})
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if _, slotRecorded := cluster.replicationSlots["existing_slot"]; !called || !slotRecorded {
		t.Fatal("expected monitoring setup to run and the replication slot to be recorded")
	}
	pg, err := cluster.KubeClient.Postgresqls(cluster.Namespace).Get(context.Background(), cluster.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !pg.Status.Running() {
		t.Fatalf("expected Running status, got %+v", pg.Status)
	}
}

func TestSyncReturnsDatabaseErrorsAndSkipsMajorUpgrade(t *testing.T) {
	rolesErr := errors.New("role sync failed")
	databasesErr := errors.New("database sync failed")
	preparedErr := errors.New("prepared database sync failed")
	for _, tc := range []struct {
		name       string
		stepErrors [3]error
	}{
		{name: "roles", stepErrors: [3]error{rolesErr, nil, nil}},
		{name: "databases", stepErrors: [3]error{nil, databasesErr, nil}},
		{name: "prepared databases", stepErrors: [3]error{nil, nil, preparedErr}},
		{name: "multiple errors", stepErrors: [3]error{rolesErr, nil, preparedErr}},
		{name: "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newDatabaseReconciliationTestCluster(cpov1.PostgresSpec{
				NumberOfInstances: 1,
				Volume:            cpov1.Volume{Size: "1Gi"},
			})
			if err := cluster.Create(); err != nil {
				t.Fatalf("could not create fixture: %v", err)
			}
			cluster.OpConfig.EnableDBAccess = true
			labels := cluster.labelsSetWithType(false, TYPE_POSTGRESQL, false)
			labels[cluster.OpConfig.PodRoleLabel] = string(Master)
			pod := &v1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:   cluster.Name + "-0",
					Labels: labels,
				},
				Spec: cluster.Statefulset.Spec.Template.Spec,
			}
			if _, err := cluster.KubeClient.Pods(cluster.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}

			cluster.patroni = databaseReconciliationPatroni{}

			// The upgrade step clears its failure annotation when the cluster is up to date.
			pgClient := cluster.KubeClient.Postgresqls(cluster.Namespace)
			spec, err := pgClient.Get(context.Background(), cluster.Name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			spec.Annotations = map[string]string{majorVersionUpgradeFailureAnnotation: "previous failure"}
			spec, err = pgClient.Update(context.Background(), spec, metav1.UpdateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			cluster.currentMajorVersion = 170000

			var called []int
			step := func(i int) func() error {
				return func() error {
					called = append(called, i)
					return tc.stepErrors[i]
				}
			}
			err = cluster.sync(spec, step(0), step(1), step(2))
			if !slices.Equal(called, []int{0, 1, 2}) {
				t.Fatalf("expected every database sync step to run in order, got %v (sync error: %v)", called, err)
			}
			expectFailure := false
			for _, cause := range tc.stepErrors {
				if cause != nil {
					expectFailure = true
					if !errors.Is(err, cause) {
						t.Errorf("sync error %v lost cause %v", err, cause)
					}
				}
			}
			if !expectFailure && err != nil {
				t.Fatalf("successful sync returned an error: %v", err)
			}
			spec, err = pgClient.Get(context.Background(), cluster.Name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			expectedStatus := cpov1.ClusterStatusRunning
			if expectFailure {
				expectedStatus = cpov1.ClusterStatusSyncFailed
			}
			if spec.Status.PostgresClusterStatus != expectedStatus {
				t.Errorf("expected cluster status %s, got %+v", expectedStatus, spec.Status)
			}
			if _, exists := spec.Annotations[majorVersionUpgradeFailureAnnotation]; exists != expectFailure {
				t.Errorf("expected upgrade failure annotation present=%t, got %t", expectFailure, exists)
			}
		})
	}
}
