package cluster

import (
	"context"
	"errors"
	"github.com/sirupsen/logrus"
	batch "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kt "k8s.io/client-go/testing"
	"testing"
)

func TestDisabledBackupScheduleDeletion(t *testing.T) {
	for _, fail := range []bool{false, true} {
		client, kube := newFakeK8sAnnotationsClient()
		client.CronJobsGetter = kube.BatchV1()
		c := &Cluster{KubeClient: client, logger: logrus.NewEntry(logrus.New())}
		c.Name, c.Namespace = "demo", "default"
		jobs := kube.BatchV1().CronJobs(c.Namespace)
		j := &batch.CronJob{}
		j.Name = c.getPgbackrestJobName("repo1", "full")
		_, err := jobs.Create(context.Background(), j, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if fail {
			kube.PrependReactor("delete", "cronjobs", func(kt.Action) (bool, runtime.Object, error) { return true, nil, errors.New("API unavailable") })
			err = c.syncPgbackrestJob(true)
			_, gerr := jobs.Get(context.Background(), j.Name, metav1.GetOptions{})
			if err == nil || gerr != nil {
				t.Fatalf("expected deletion failure and retained schedule, sync=%v get=%v", err, gerr)
			}
		} else {
			removed, err := c.deletePgbackrestJob("repo1", "full")
			_, gerr := jobs.Get(context.Background(), j.Name, metav1.GetOptions{})
			if !removed || err != nil || gerr == nil {
				t.Fatalf("expected deletion, removed=%v err=%v get=%v", removed, err, gerr)
			}
			if removed, err = c.deletePgbackrestJob("repo1", "full"); removed || err != nil {
				t.Fatal("absent schedule should be a no-op")
			}
		}
	}
}
