package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	fakeapiext "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cybertec-postgresql/cybertec-pg-operator/manifests"
	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned"
	fakecpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/generated/clientset/versioned/fake"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
)

func TestCreateOperatorCRD(t *testing.T) {
	established := func(action k8stesting.Action) (bool, runtime.Object, error) {
		crd := action.(k8stesting.CreateAction).GetObject().(*apiextv1.CustomResourceDefinition)
		crd.Status.Conditions = []apiextv1.CustomResourceDefinitionCondition{{Type: apiextv1.Established, Status: apiextv1.ConditionTrue}}
		return false, nil, nil // the default reaction stores the object
	}
	client := fakeapiext.NewSimpleClientset()
	client.PrependReactor("create", "*", established)
	first := true
	client.PrependReactor("get", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if !first {
			return false, nil, nil
		}
		first = false
		// the real client returns an empty object together with the error
		name := action.(k8stesting.GetAction).GetName()
		return true, &apiextv1.CustomResourceDefinition{}, apierrors.NewNotFound(action.GetResource().GroupResource(), name)
	})
	client.PrependReactor("patch", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &apiextv1.CustomResourceDefinition{}, nil // the API server ignores the status in the patch
	})
	c := NewController(&spec.ControllerConfig{CRDReadyWaitInterval: time.Millisecond, CRDReadyWaitTimeout: time.Second}, "")
	c.KubeClient.CustomResourceDefinitionsGetter = client.ApiextensionsV1()

	countPatches := func() (patches int) {
		for _, action := range client.Actions() {
			if action.GetVerb() == "patch" {
				patches++
			}
		}
		return patches
	}
	require.NoError(t, c.createPostgresCRD(), "first start")
	require.Zero(t, countPatches())
	require.NoError(t, c.createPostgresCRD(), "second start")
	require.Equal(t, 1, countPatches())
}

// The CRD of the configuration has default values, which an update from the code would drop.
func TestCreateMissingConfigurationCRD(t *testing.T) {
	client := fakeapiext.NewSimpleClientset()
	client.PrependReactor("create", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		crd := action.(k8stesting.CreateAction).GetObject().(*apiextv1.CustomResourceDefinition)
		crd.Status.Conditions = []apiextv1.CustomResourceDefinitionCondition{{Type: apiextv1.Established, Status: apiextv1.ConditionTrue}}
		return false, nil, nil
	})
	c := NewController(&spec.ControllerConfig{CRDReadyWaitInterval: time.Millisecond, CRDReadyWaitTimeout: time.Second}, "")
	c.KubeClient.CustomResourceDefinitionsGetter = client.ApiextensionsV1()

	require.NoError(t, c.createMissingConfigurationCRD())
	crd, err := client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), cpov1.OperatorConfigCRDResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "operatorconfiguration", crd.Spec.Names.Singular)
	users := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["configuration"].Properties["users"]
	require.JSONEq(t, `"postgres"`, string(users.Properties["super_username"].Default.Raw))

	client.ClearActions()
	require.NoError(t, c.createMissingConfigurationCRD(), "it exists")
	for _, action := range client.Actions() {
		require.Equal(t, "get", action.GetVerb())
	}
}

func TestMissingConfigurationObjectIsRecognized(t *testing.T) {
	c := NewController(&spec.ControllerConfig{}, "")
	c.KubeClient.OperatorConfigurationsGetter = fakecpov1.NewSimpleClientset().CpoV1()
	_, err := c.readOperatorConfigurationFromCRD("default", "config")
	require.True(t, k8sutil.ResourceNotFound(err), "%v", err)
}

// The API server refuses a CRD whose singular name has capital letters.
func TestCRDNamesAreLowercase(t *testing.T) {
	for _, crd := range []*apiextv1.CustomResourceDefinition{cpov1.PostgresCRD(nil), cpov1.ConfigurationCRD(nil)} {
		require.Equal(t, strings.ToLower(crd.Spec.Names.Singular), crd.Spec.Names.Singular)
	}
}

func newRolesTestController(data map[string]string) *Controller {
	secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "roles"}, Data: map[string][]byte{}}
	for key, value := range data {
		secret.Data[key] = []byte(value)
	}
	client := fake.NewSimpleClientset(secret)
	c := NewController(&spec.ControllerConfig{}, "")
	c.KubeClient.SecretsGetter = client.CoreV1()
	c.KubeClient.ConfigMapsGetter = client.CoreV1()
	return c
}

func TestAllRolesOfATemplatedSecret(t *testing.T) {
	for _, keys := range [][3]string{{"user", "password", "inrole"}, {"login", "pw", "group"}} {
		data := map[string]string{}
		for i := 1; i <= 9; i++ {
			data[fmt.Sprintf("%s%d", keys[0], i)] = fmt.Sprintf("role%d", i)
			data[fmt.Sprintf("%s%d", keys[1], i)] = "secret"
			data[fmt.Sprintf("%s%d", keys[2], i)] = "member"
		}
		roles, err := newRolesTestController(data).getInfrastructureRole(&config.InfrastructureRole{
			SecretName: spec.NamespacedName{Namespace: "default", Name: "roles"},
			UserKey:    keys[0], PasswordKey: keys[1], RoleKey: keys[2], Template: true,
		})
		require.NoError(t, err)
		require.Len(t, roles, 9)
		require.Equal(t, "role9", roles[8].Name)
		require.Equal(t, "secret", roles[8].Password)
		require.Equal(t, []string{"member"}, roles[8].MemberOf)
	}
}

func TestInfrastructureRolesOfTheOperatorConfiguration(t *testing.T) {
	want := config.InfrastructureRole{
		SecretName: spec.NamespacedName{Namespace: "default", Name: "roles"},
		UserKey:    "user", PasswordKey: "password", RoleKey: "inrole",
		DefaultUserValue: "u", DefaultRoleValue: "r", Details: "d", Template: true,
	}
	fromCRD := &cpov1.OperatorConfigurationData{}
	role := want
	fromCRD.Kubernetes.InfrastructureRolesDefs = []*config.InfrastructureRole{&role}
	roles := newQueueTestController().importConfigurationFromCRD(fromCRD).InfrastructureRoles
	require.Equal(t, []*config.InfrastructureRole{&want}, roles)
}

// The keys are those of the CRD, the client compares them case-sensitively.
func TestInfrastructureRolesFromTheResource(t *testing.T) {
	t.Setenv("OPERATOR_NAMESPACE", "default")
	fromCRD := &cpov1.OperatorConfigurationData{}
	require.NoError(t, utiljson.Unmarshal([]byte(`{"kubernetes":{"infrastructure_roles_secrets":[{"secretname":"roles",
		"userkey":"user","passwordkey":"password","rolekey":"inrole","defaultuservalue":"u","defaultrolevalue":"r",
		"details":"d","template":true}]}}`), fromCRD))
	roles := newQueueTestController().importConfigurationFromCRD(fromCRD).InfrastructureRoles
	require.Equal(t, []*config.InfrastructureRole{{
		SecretName: spec.NamespacedName{Namespace: "default", Name: "roles"},
		UserKey:    "user", PasswordKey: "password", RoleKey: "inrole",
		DefaultUserValue: "u", DefaultRoleValue: "r", Details: "d", Template: true,
	}}, roles)
}

func TestInfrastructureRoleMembershipAndDetails(t *testing.T) {
	details := "inrole: [admin]\nuser_flags: [createdb]\ndb_parameters: {log_statement: all}"
	for name, tt := range map[string]struct {
		change func(*config.InfrastructureRole)
		data   map[string]string
		want   spec.PgUser
	}{
		"no role":      {func(*config.InfrastructureRole) {}, nil, spec.PgUser{}},
		"empty role":   {func(r *config.InfrastructureRole) { r.RoleKey = "inrole" }, map[string]string{"inrole": ""}, spec.PgUser{}},
		"default role": {func(r *config.InfrastructureRole) { r.DefaultRoleValue = "x" }, nil, spec.PgUser{MemberOf: []string{"x"}}},
		"details": {func(r *config.InfrastructureRole) { r.Details, r.DefaultRoleValue = "d", "x" }, map[string]string{"d": details},
			spec.PgUser{MemberOf: []string{"admin"}, Flags: []string{"createdb"}, Parameters: map[string]string{"log_statement": "all"}}},
		"details and role": {func(r *config.InfrastructureRole) { r.Details, r.RoleKey = "d", "inrole" }, map[string]string{"d": details, "inrole": "y"},
			spec.PgUser{MemberOf: []string{"admin", "y"}, Flags: []string{"createdb"}, Parameters: map[string]string{"log_statement": "all"}}},
		"empty details":   {func(r *config.InfrastructureRole) { r.Details = "d" }, map[string]string{"d": ""}, spec.PgUser{}},
		"missing details": {func(r *config.InfrastructureRole) { r.Details = "d" }, nil, spec.PgUser{}},
	} {
		t.Run(name, func(t *testing.T) {
			role := config.InfrastructureRole{SecretName: spec.NamespacedName{Namespace: "default", Name: "roles"}, UserKey: "user", PasswordKey: "password"}
			tt.change(&role)
			data := map[string]string{"user": "monitor", "password": "secret"}
			for key, value := range tt.data {
				data[key] = value
			}
			roles, err := newRolesTestController(data).getInfrastructureRole(&role)
			require.NoError(t, err)
			tt.want.Name, tt.want.Password, tt.want.Origin = "monitor", "secret", spec.RoleOriginInfrastructure
			require.Equal(t, []spec.PgUser{tt.want}, roles)
		})
	}
}

func TestDeletedPostgresTeamIsRevoked(t *testing.T) {
	deleted := make(chan struct{})
	team := `{"apiVersion":"cpo.opensource.cybertec.at/v1","kind":"PostgresTeam","metadata":{"namespace":"ns","name":"t","resourceVersion":"1"},` +
		`"spec":{"additionalTeams":{"a":["b"]}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("watch") != "" {
			w.(http.Flusher).Flush()
			select {
			case <-deleted:
				fmt.Fprintf(w, `{"type":"DELETED","object":%s}`, team)
			case <-r.Context().Done():
			}
			return
		}
		items := team
		select {
		case <-deleted:
			items = ""
		default:
		}
		fmt.Fprintf(w, `{"apiVersion":"cpo.opensource.cybertec.at/v1","kind":"PostgresTeamList","metadata":{"resourceVersion":"1"},"items":[%s]}`, items)
	}))
	defer server.Close()

	c := newQueueTestController()
	c.KubeClient.CpoV1ClientSet = versioned.NewForConfigOrDie(&rest.Config{Host: server.URL})
	c.KubeClient.PostgresTeamsGetter = c.KubeClient.CpoV1ClientSet.CpoV1()
	c.opConfig.EnablePostgresTeamCRD = true
	c.initSharedInformers()
	stop := make(chan struct{})
	defer close(stop)
	go c.postgresTeamInformer.Run(stop)
	teams := func() []string { return c.pgTeamMap.Get().GetAdditionalTeams("a", false) }
	require.Eventually(t, func() bool { return len(teams()) == 1 }, 5*time.Second, time.Millisecond)
	close(deleted)
	require.Eventually(t, func() bool { return len(teams()) == 0 }, 5*time.Second, time.Millisecond)
}

func TestFailedListKeepsThePostgresTeams(t *testing.T) {
	client := fakecpov1.NewSimpleClientset(&cpov1.PostgresTeam{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "t"},
		Spec:       cpov1.PostgresTeamSpec{AdditionalTeams: map[string][]string{"a": {"b"}}},
	})
	c := NewController(&spec.ControllerConfig{}, "")
	c.KubeClient.PostgresTeamsGetter = client.CpoV1()
	c.loadPostgresTeams()
	require.Equal(t, []string{"b"}, c.pgTeamMap.Get().GetAdditionalTeams("a", false))

	client.PrependReactor("list", "postgresteams", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("not now")
	})
	c.loadPostgresTeams()
	require.Equal(t, []string{"b"}, c.pgTeamMap.Get().GetAdditionalTeams("a", false))

	_, err := client.CpoV1().PostgresTeams("ns").List(context.TODO(), metav1.ListOptions{})
	require.Error(t, err)
}

// The manifest and the fallback of the operator have to use the image of the CRD.
func TestDefaultImageIsTheOneOfTheCRD(t *testing.T) {
	crd := &apiextv1.CustomResourceDefinition{}
	require.NoError(t, yaml.Unmarshal(manifests.OperatorConfigurationCRD, crd))
	property := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["configuration"].Properties["docker_image"]
	var image string
	require.NoError(t, utiljson.Unmarshal(property.Default.Raw, &image))
	require.NotEmpty(t, image)
	require.Equal(t, image, newQueueTestController().importConfigurationFromCRD(&cpov1.OperatorConfigurationData{}).DockerImage)

	content, err := os.ReadFile("../../manifests/postgresql-operator-default-configuration.yaml")
	require.NoError(t, err)
	defaults := &cpov1.OperatorConfiguration{}
	t.Setenv("OPERATOR_NAMESPACE", "default")
	require.NoError(t, yaml.Unmarshal(content, defaults))
	require.Equal(t, image, defaults.Configuration.DockerImage)
}
