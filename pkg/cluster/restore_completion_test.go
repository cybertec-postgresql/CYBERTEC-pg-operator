package cluster

import (
	"context"
	"errors"
	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/sirupsen/logrus"
	app "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kt "k8s.io/client-go/testing"
	"testing"
	"time"
)

func TestRestoreCompletionErrors(t *testing.T) {
	for _, mode := range []string{"patchFailed", "listFailed"} {
		t.Run(mode, func(t *testing.T) { checkRestore(t, mode) })
	}
}
func checkRestore(t *testing.T, mode string) {
	t.Helper()
	ctx := context.Background()
	client, kube := newFakeK8sAnnotationsClient()
	client.PodsGetter = kube.CoreV1()
	client.ConfigMapsGetter = kube.CoreV1()
	c := &Cluster{KubeClient: client, logger: logrus.NewEntry(logrus.New())}
	c.Name, c.Namespace = "demo", "default"
	c.OpConfig.ClusterNameLabel = "version"
	c.OpConfig.PodRoleLabel = "spilo-role"
	c.OpConfig.ResourceCheckTimeout = time.Second / 10
	c.OpConfig.ResourceCheckInterval = time.Millisecond
	cleanup := mode == "deleteFailed" || mode == "disableFailed" || mode == "legacy"
	replicas := int32(1)
	if cleanup || mode == "twoMasters" || mode == "complete" || mode == "unready" || mode == "wrongOrdinal" {
		replicas = 3
	}
	c.Spec.NumberOfInstances = 3
	if mode == "onlyReplica" {
		c.Spec.NumberOfInstances = 1
	}
	c.Spec.Backup = &cpov1.Backup{Pgbackrest: &cpov1.Pgbackrest{Restore: cpov1.Restore{ID: "42", Repo: "repo1"}}}
	c.Statefulset = &app.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: c.Name, Namespace: c.Namespace}, Spec: app.StatefulSetSpec{Replicas: &replicas}}
	if _, err := kube.AppsV1().StatefulSets(c.Namespace).Create(ctx, c.Statefulset, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.RestoreCM = &core.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: c.getPgbackrestRestoreConfigmapName(), Annotations: map[string]string{restoreSpecAnnotation: `{"id":"42","repo":"repo1"}`}}, Data: map[string]string{"restore_id": "42", "restore_enable": "true", "restore_command": "--repo=1"}}
	kube.CoreV1().ConfigMaps(c.Namespace).Create(ctx, c.RestoreCM, metav1.CreateOptions{})
	pg := client.PostgresqlsGetter.Postgresqls(c.Namespace)
	if _, err := pg.Create(ctx, &c.Postgresql, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	labels := c.labelsSetWithType(false, TYPE_POSTGRESQL, false)
	labels["spilo-role"] = "master"
	if mode == "onlyReplica" || mode == "beforeScale" {
		labels["spilo-role"] = "replica"
	}
	pod := &core.Pod{ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Labels: labels}, Status: core.PodStatus{ContainerStatuses: []core.ContainerStatus{{Name: "postgres", Ready: true}}}}
	kube.CoreV1().Pods(c.Namespace).Create(ctx, pod, metav1.CreateOptions{})
	if cleanup || mode == "twoMasters" || mode == "complete" || mode == "unready" || mode == "wrongOrdinal" {
		for i, name := range []string{"demo-1", "demo-2"} {
			replica := pod.DeepCopy()
			replica.Name = name
			replica.Labels["spilo-role"] = "replica"
			if i == 1 && mode == "twoMasters" {
				replica.Labels["spilo-role"] = "master"
			}
			if i == 1 && mode == "wrongOrdinal" {
				replica.Name = "demo-3"
			}
			if i == 1 && mode == "unready" {
				replica.Status.ContainerStatuses[0].Ready = false
			}
			if _, err := kube.CoreV1().Pods(c.Namespace).Create(ctx, replica, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	calls := 0
	if mode == "patchFailed" {
		kube.PrependReactor("patch", "statefulsets", func(kt.Action) (bool, runtime.Object, error) { calls++; return true, nil, errors.New("scale failed") })
	}
	if mode == "listFailed" {
		kube.PrependReactor("list", "pods", func(kt.Action) (bool, runtime.Object, error) {
			calls++
			if calls > 1 {
				return true, nil, errors.New("list failed")
			}
			return false, nil, nil
		})
	}
	if mode == "legacy" {
		c.Status.RestoreID = "42"
		if err := c.refreshRestoreConfigMap(); err != nil || c.RestoreCM != nil {
			t.Fatalf("legacy cleanup: %v", err)
		}
		return
	}
	if cleanup {
		verb := "delete"
		if mode == "disableFailed" {
			verb = "update"
		}
		kube.PrependReactor(verb, "configmaps", func(kt.Action) (bool, runtime.Object, error) {
			calls++
			if calls == 1 {
				return true, nil, errors.New("temporary cleanup error")
			}
			return false, nil, nil
		})
	}
	err := c.processRestore(c.Postgresql.DeepCopy())
	after, getErr := pg.Get(ctx, c.Name, metav1.GetOptions{})

	if mode == "deleteFailed" {
		if err == nil || getErr != nil || after.Status.RestoreID != "42" {
			t.Fatalf("expected recorded completion with cleanup pending: %v, %v", err, getErr)
		}
		saved, e := kube.CoreV1().ConfigMaps(c.Namespace).Get(ctx, c.getPgbackrestRestoreConfigmapName(), metav1.GetOptions{})
		if e != nil || saved.Data["restore_enable"] != "false" || saved.Data["restore_command"] != "" || saved.Annotations[restoreCleanupAnnotation] != "42" {
			t.Fatalf("restore still armed: %v", e)
		}
		c.RestoreCM = nil
		c.setSpec(after)
		if e := c.refreshRestoreConfigMap(); e != nil || c.RestoreCM != nil || calls != 2 {
			t.Fatalf("cleanup retry failed: %v, attempts %d", e, calls)
		}
		return
	}
	if mode == "disableFailed" && calls != 1 {
		t.Fatal("did not attempt durable disable")
	}
	if mode == "beforeScale" {
		for _, action := range kube.Actions() {
			if action.Matches("patch", "statefulsets") {
				t.Fatal("scaled up before primary election")
			}
		}
	}
	if getErr != nil {
		t.Fatal(getErr)
	}
	if (mode == "patchFailed" || mode == "listFailed") && calls == 0 {
		t.Fatal("failure was not injected")
	}
	if mode == "complete" {
		if err != nil || after.Status.RestoreID != "42" || c.RestoreCM != nil {
			t.Fatalf("restore did not finish: %v", err)
		}
		return
	}
	if err == nil || after.Status.RestoreID != "" || c.RestoreCM == nil {
		t.Fatalf("expected retryable restore, got err=%v id=%q cm=%v", err, after.Status.RestoreID, c.RestoreCM)
	}
}

func TestRestoreWaitsForAllOrdinals(t *testing.T) {
	for _, mode := range []string{"complete", "missingReplicas", "unready", "wrongOrdinal"} {
		t.Run(mode, func(t *testing.T) { checkRestore(t, mode) })
	}
}

func TestRestoreRequiresOnePrimary(t *testing.T) {
	for _, mode := range []string{"beforeScale", "onlyReplica", "twoMasters"} {
		t.Run(mode, func(t *testing.T) { checkRestore(t, mode) })
	}
}

func TestRestoreDisarmsBeforeCompletionAndRetriesCleanup(t *testing.T) {
	for _, mode := range []string{"disableFailed", "deleteFailed", "legacy"} {
		t.Run(mode, func(t *testing.T) { checkRestore(t, mode) })
	}
}
