package apiserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/cluster"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
)

const (
	clusterStatusTest        = "/clusters/test-namespace/testcluster/"
	clusterStatusNumericTest = "/clusters/test-namespace-1/testcluster/"
	clusterLogsTest          = "/clusters/test-namespace/testcluster/logs/"
	teamTest                 = "/clusters/test-id/"
)

func TestUrlRegexps(t *testing.T) {
	if clusterStatusURL.FindStringSubmatch(clusterStatusTest) == nil {
		t.Errorf("clusterStatusURL can't match %s", clusterStatusTest)
	}

	if clusterStatusURL.FindStringSubmatch(clusterStatusNumericTest) == nil {
		t.Errorf("clusterStatusURL can't match %s", clusterStatusNumericTest)
	}

	if clusterLogsURL.FindStringSubmatch(clusterLogsTest) == nil {
		t.Errorf("clusterLogsURL can't match %s", clusterLogsTest)
	}

	if teamURL.FindStringSubmatch(teamTest) == nil {
		t.Errorf("teamURL can't match %s", teamTest)
	}
}

type fakeController struct {
	controllerInformer
	config         *spec.ControllerConfig
	operatorConfig *config.Config
	manifest       *cpov1.Postgresql
}

func (f *fakeController) GetConfig() *spec.ControllerConfig { return f.config }

func (f *fakeController) GetOperatorConfig() *config.Config { return f.operatorConfig }

func (f *fakeController) GetWorkersCnt() uint32 { return 1 }

func (f *fakeController) ListQueue(uint32) (*spec.QueueDump, error) {
	return &spec.QueueDump{List: []interface{}{struct{ NewSpec *cpov1.Postgresql }{f.manifest}}}, nil
}

func (f *fakeController) ClusterStatus(string, string) (*cluster.ClusterStatus, error) {
	statefulSet := &appsv1.StatefulSet{}
	statefulSet.Spec.Template.Spec.Containers = []v1.Container{{
		Name: "visible", Env: []v1.EnvVar{{Name: "MULTISITE_ETCD_PASSWORD", Value: "hidden"}},
	}}
	return &cluster.ClusterStatus{Spec: f.manifest.Spec, StatefulSet: statefulSet}, nil
}

func (f *fakeController) ClusterLogs(string, string) ([]*spec.LogEntry, error) {
	return []*spec.LogEntry{{Message: "+    s3_secret_access_key: hidden,"}, {Message: "visible"}}, nil
}

func (f *fakeController) ClusterHistory(string, string) ([]*spec.Diff, error) {
	return []*spec.Diff{{Diff: []string{`Spec.Clone.S3SecretAccessKey: "hidden" != "hidden2"`, "visible"}}}, nil
}

// Everyone who reaches the port can read the answers.
func TestResponsesHaveNoSecrets(t *testing.T) {
	t.Setenv("OPERATOR_NAMESPACE", "default")
	controller := &fakeController{
		config: &spec.ControllerConfig{InfrastructureRoles: map[string]spec.PgUser{
			"visible": {Name: "visible", Password: "hidden"},
		}},
		operatorConfig: config.NewFromMap(map[string]string{
			"scalyr_api_key":                           "hidden",
			"logical_backup_s3_access_key_id":          "hidden",
			"logical_backup_s3_secret_access_key":      "hidden",
			"logical_backup_azure_storage_account_key": "hidden",
			"multisite_etcd_password":                  "hidden",
		}),
		manifest: &cpov1.Postgresql{Spec: cpov1.PostgresSpec{
			TeamID: "visible",
			Clone:  &cpov1.CloneDescription{S3SecretAccessKey: "hidden"},
		}},
	}
	handler := New(controller, 8080, logrus.New()).http.Handler
	for _, path := range []string{
		"/config/", "/workers/all/queue/", "/workers/0/queue/",
		"/clusters/ns/c1/", "/clusters/ns/c1/logs/", "/clusters/ns/c1/history/",
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, response.Code, path)
		require.Contains(t, response.Body.String(), "visible", path)
		require.NotContains(t, response.Body.String(), "hidden", path)
	}
	// the operator itself still has the values
	require.Equal(t, "hidden", controller.config.InfrastructureRoles["visible"].Password)
	require.Equal(t, "hidden", controller.operatorConfig.ScalyrAPIKey)
	require.Equal(t, "hidden", controller.operatorConfig.Multisite.Etcd.Password)
}
