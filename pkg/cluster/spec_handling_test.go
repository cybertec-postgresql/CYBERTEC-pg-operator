package cluster

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
)

// The API server fills in the defaults of a probe, this must not look like a change of the manifest.
func TestProbeDefaultsAreNoDifference(t *testing.T) {
	c, _ := newRepoHostTestCluster("db", nil)
	httpGet := func(path string, scheme v1.URIScheme) v1.ProbeHandler {
		return v1.ProbeHandler{HTTPGet: &v1.HTTPGetAction{Path: path, Port: intstr.FromInt32(8080), Scheme: scheme}}
	}
	service := ""
	defaulted := func(handler v1.ProbeHandler) *v1.Probe {
		return &v1.Probe{ProbeHandler: handler, TimeoutSeconds: 1, PeriodSeconds: 10, SuccessThreshold: 1, FailureThreshold: 3}
	}
	for _, tt := range []struct {
		name          string
		live, desired *v1.Probe
		update        bool
	}{
		{"http defaults", defaulted(httpGet("/", v1.URISchemeHTTP)), &v1.Probe{ProbeHandler: httpGet("", "")}, false},
		{"grpc defaults", defaulted(v1.ProbeHandler{GRPC: &v1.GRPCAction{Port: 1, Service: &service}}),
			&v1.Probe{ProbeHandler: v1.ProbeHandler{GRPC: &v1.GRPCAction{Port: 1}}}, false},
		{"changed value", defaulted(httpGet("/", v1.URISchemeHTTP)), &v1.Probe{ProbeHandler: httpGet("", ""), PeriodSeconds: 5}, true},
		{"changed path", defaulted(httpGet("/", v1.URISchemeHTTP)), &v1.Probe{ProbeHandler: httpGet("/health", "")}, true},
		{"probe added", nil, &v1.Probe{ProbeHandler: httpGet("", "")}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			update, reasons := c.compareContainers("containers",
				[]v1.Container{{Name: "sidecar", ReadinessProbe: tt.live, LivenessProbe: tt.live}},
				[]v1.Container{{Name: "sidecar", ReadinessProbe: tt.desired, LivenessProbe: tt.desired}}, false, nil)
			assert.Equal(t, tt.update, update, reasons)
		})
	}
}

// An update generates the statefulset of the old spec after the new one has been stored.
func TestStatefulSetOfOldSpecWithTDE(t *testing.T) {
	c, _ := newRepoHostTestCluster("db", nil)
	bits := int32(128)
	oldSpec := c.Spec.DeepCopy()
	oldSpec.TDE = &cpov1.TDE{Enable: true, Keybits: &bits}

	sts, err := c.generateStatefulSet(oldSpec)
	require.NoError(t, err)
	var configuration string
	for _, env := range sts.Spec.Template.Spec.Containers[0].Env {
		if env.Name == "SPILO_CONFIGURATION" {
			configuration = env.Value
		}
	}
	assert.Contains(t, configuration, "128")
}

// The key of the clone configuration has to be in the directory where the clone secret is mounted.
func TestCloneGcsKeyPath(t *testing.T) {
	c, _ := newRepoHostTestCluster("db", nil)
	clone := &cpov1.CloneDescription{ClusterName: "source", Pgbackrest: &cpov1.PgbackrestClone{
		Repo:          cpov1.Repo{Name: "repo1", Storage: "gcs", Resource: "bucket", Key: "gcs.json", KeyType: "service"},
		Configuration: cpov1.Configuration{Secret: "gcs-secret"},
	}}
	cm, err := c.generatePgbackrestCloneConfigmap(clone)
	require.NoError(t, err)
	mountPath := c.generatePgbackrestCloneConfigVolumes(clone)[0].MountPath
	assert.Contains(t, cm.Data["pgbackrest_clone.conf"], "repo1-gcs-key = "+mountPath+"/gcs.json")
}

func TestInitContainersOfSpecAreNotChanged(t *testing.T) {
	c, _ := newRepoHostTestCluster("db", nil)
	c.Spec.InitContainers = []v1.Container{{Name: "init", Image: "busybox"}}
	c.Spec.AdditionalVolumes = []cpov1.AdditionalVolume{{Name: "extra", MountPath: "/extra", TargetContainers: []string{"all"}}}

	for i := 0; i < 2; i++ {
		sts, err := c.generateStatefulSet(&c.Spec)
		require.NoError(t, err)
		assert.Len(t, sts.Spec.Template.Spec.InitContainers[0].VolumeMounts, 1)
	}
	assert.Empty(t, c.Spec.InitContainers[0].VolumeMounts)
}

// The first statefulset did not contain the containers of the deprecated name, the next one did.
func TestDeprecatedInitContainers(t *testing.T) {
	c, _ := newRepoHostTestCluster("db", nil)
	c.Spec.InitContainersOld = []v1.Container{{Name: "old", Image: "busybox"}}
	for i := 0; i < 2; i++ {
		sts, err := c.generateStatefulSet(&c.Spec)
		require.NoError(t, err)
		require.Len(t, sts.Spec.Template.Spec.InitContainers, 1)
		assert.Equal(t, "old", sts.Spec.Template.Spec.InitContainers[0].Name)
	}

	c, _ = newRepoHostTestCluster("db", nil)
	c.Spec.InitContainersOld = []v1.Container{{Name: "old", Image: "busybox"}}
	c.OpConfig.EnableInitContainers = util.False()
	_, err := c.createStatefulSet()
	assert.ErrorContains(t, err, "disabled in configuration")
}

// The API server fills in apiVersion and divisor, which must not count as a change.
func TestCompareEnvIgnoresAPIDefaults(t *testing.T) {
	env := func(source v1.EnvVarSource) []v1.EnvVar { return []v1.EnvVar{{Name: "X", ValueFrom: &source}} }
	field := func(version, path string) []v1.EnvVar {
		return env(v1.EnvVarSource{FieldRef: &v1.ObjectFieldSelector{APIVersion: version, FieldPath: path}})
	}
	limit := func(divisor resource.Quantity) []v1.EnvVar {
		return env(v1.EnvVarSource{ResourceFieldRef: &v1.ResourceFieldSelector{Resource: "limits.cpu", Divisor: divisor}})
	}
	spec := field("", "metadata.name")
	assert.True(t, compareEnv(field("v1", "metadata.name"), spec))
	assert.False(t, compareEnv(field("v1", "metadata.name"), field("", "metadata.namespace")))
	assert.True(t, compareEnv(limit(resource.MustParse("0")), limit(resource.Quantity{})))
	assert.False(t, compareEnv(limit(resource.MustParse("1m")), limit(resource.Quantity{})))
	assert.Empty(t, spec[0].ValueFrom.FieldRef.APIVersion, "the compared values are not changed")
}

// Without instances there is no database in which monitoring can be set up.
func TestUpdateWithMonitoringAndNoInstances(t *testing.T) {
	c, clientSet := newRepoHostTestCluster("db", nil)
	c.KubeClient.PodDisruptionBudgetsGetter = clientSet.PolicyV1()
	c.KubeClient.CronJobsGetter = clientSet.BatchV1()
	c.KubeClient.DeploymentsGetter = clientSet.AppsV1()
	c.OpConfig.EnableDBAccess = true
	c.OpConfig.SecretNameTemplate = "{username}.{cluster}"
	c.OpConfig.PDBNameFormat = "x-{cluster}"
	c.OpConfig.SuperUsername, c.OpConfig.ReplicationUsername = "postgres", "standby"
	c.Spec.NumberOfInstances = 0
	c.Spec.Monitoring = &cpov1.Monitoring{Image: "exporter"}
	postgresqls := c.KubeClient.PostgresqlsGetter.Postgresqls("default")
	_, err := postgresqls.Create(context.TODO(), &c.Postgresql, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, c.initUsers())
	newSpec := c.Postgresql.DeepCopy()
	newSpec.Spec.PodAnnotations = map[string]string{"changed": "true"}

	done := make(chan error, 1)
	go func() { done <- c.Update(c.Postgresql.DeepCopy(), newSpec) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("update waits for a database connection")
	}
	pg, err := postgresqls.Get(context.TODO(), "db", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, cpov1.ClusterStatusRunning, pg.Status.PostgresClusterStatus)
}
