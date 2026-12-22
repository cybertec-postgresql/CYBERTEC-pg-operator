package util_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
)

func postgresqlWithSecrets(suffix string) *cpov1.Postgresql {
	password := "hidden-etcd" + suffix
	pg := &cpov1.Postgresql{}
	pg.Name = "c1"
	pg.Annotations = map[string]string{
		"kubectl.kubernetes.io/last-applied-configuration": `{"spec":{"env":[{"name":"X_TOKEN","value":"hidden"}]}}`,
		"note": `visible {"password": "hidden"}`,
	}
	pg.Spec.Clone = &cpov1.CloneDescription{ClusterName: "visible", S3SecretAccessKey: "hidden-s3" + suffix}
	pg.Spec.Env = []v1.EnvVar{
		{Name: "MY_PASSWORD", Value: "hidden, with \"quotes\"" + suffix},
		{Name: "LANG", Value: "visible"},
		{Name: "REF_TOKEN", ValueFrom: &v1.EnvVarSource{SecretKeyRef: &v1.SecretKeySelector{Key: "visible"}}},
	}
	pg.Spec.Multisite = &cpov1.Multisite{Etcd: cpov1.EtcdConfig{Password: &password}}
	pg.Spec.Backup = &cpov1.Backup{Pgbackrest: &cpov1.Pgbackrest{
		Global: map[string]string{"repo1-cipher-pass": "hidden", "repo1-s3-key-secret": "hidden", "repo1-path": "visible"},
		Repos:  []cpov1.Repo{{Name: "repo1", Storage: "azure", Account: "visible", Key: "hidden-azure" + suffix, KeyType: "visible"}},
	}}
	return pg
}

func TestRedactSecrets(t *testing.T) {
	pg := postgresqlWithSecrets("")
	before := pg.DeepCopy()
	redactedObject, err := util.RedactSecrets(map[string]interface{}{"List": []interface{}{pg}})
	require.NoError(t, err)
	encoded, err := json.Marshal(redactedObject)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "hidden")
	require.Equal(t, 7, strings.Count(string(encoded), "visible"), string(encoded))
	require.Equal(t, before, pg, "the object must not change")
}

func TestRedactSecretsInDiff(t *testing.T) {
	full := postgresqlWithSecrets("")
	for name, old := range map[string]*cpov1.Postgresql{"changed": postgresqlWithSecrets("-old"), "added": {}} {
		diff := util.Diff(old, full)
		require.Contains(t, strings.Join(diff, "\n"), "hidden")
		for _, line := range diff {
			require.NotContains(t, util.RedactSecretsInText(line), "hidden", "%s: %s", name, line)
		}
	}
}

func TestRedactSecretsInText(t *testing.T) {
	for in, want := range map[string]string{
		`"ScalyrAPIKey": "abc",`:                      `"ScalyrAPIKey": "***",`,
		`"ScalyrAPIKey": "",`:                         `"ScalyrAPIKey": "",`,
		`-         value: abc def,`:                   `-         value: "***"`,
		`+       key: abc,`:                           `+       key: "***"`,
		`+   s3_secret_access_key: abc,`:              `+   s3_secret_access_key: "***",`,
		`secretname: x, passwordkey: y`:               `secretname: x, passwordkey: y`,
		`"PasswordRotationInterval": 90,`:             `"PasswordRotationInterval": 90,`,
		`"PodEnvironmentSecret": "name",`:             `"PodEnvironmentSecret": "name",`,
		`could not sync: password authentication`:     `could not sync: password authentication`,
		"a\n  \"value\": \"abc\",\n  \"name\": \"b\"": "a\n  \"value\": \"***\",\n  \"name\": \"b\"",
	} {
		require.Equal(t, want, util.RedactSecretsInText(in))
	}
}
