package k8sutil

import (
	batch "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	"testing"
)

func TestLogicalBackupJobEnvironmentChanges(t *testing.T) {
	a := &batch.CronJob{}
	a.Spec.Schedule = "0 0 * * *"
	a.Spec.JobTemplate.Spec.Template.Spec.Containers = []v1.Container{{Image: "img", Env: []v1.EnvVar{{Name: "LOGICAL_BACKUP_S3_BUCKET", Value: "old"}, {Name: "LOGICAL_BACKUP_S3_RETENTION_TIME", Value: "7 days"}}}}
	if match, reason := SameLogicalBackupJob(a, a.DeepCopy()); !match {
		t.Fatal(reason)
	}
	for i, val := range []string{"new", "30 days"} {
		b := a.DeepCopy()
		env := b.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env
		env[i].Value = val
		match, _ := SameLogicalBackupJob(a, b)
		if match {
			t.Errorf("ignored change to %s", env[i].Name)
		}
	}
}
