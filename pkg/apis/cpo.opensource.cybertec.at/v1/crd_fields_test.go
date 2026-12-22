package v1

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

// The API server drops the fields that the schema does not know: a field of the spec that is missing there can not be
// used.
func TestSpecFieldsAreInTheSchemas(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	schemas := map[string]*apiextv1.JSONSchemaProps{"crds.go": PostgresCRDResourceValidation.OpenAPIV3Schema}
	for _, file := range []string{"manifests/postgresql.crd.yaml", "charts/postgres-operator/crds/postgresqls.yaml"} {
		content, err := os.ReadFile(filepath.Join(root, file))
		require.NoError(t, err)
		crd := &apiextv1.CustomResourceDefinition{}
		require.NoError(t, yaml.Unmarshal(content, crd))
		schemas[file] = crd.Spec.Versions[0].Schema.OpenAPIV3Schema
	}
	spec := reflect.TypeOf(PostgresSpec{})
	for name, schema := range schemas {
		for i := 0; i < spec.NumField(); i++ {
			field, _, _ := strings.Cut(spec.Field(i).Tag.Get("json"), ",")
			if field == "" || field == "-" {
				continue
			}
			if _, ok := schema.Properties["spec"].Properties[field]; !ok {
				t.Errorf("%s: spec.%s is missing", name, field)
			}
		}
	}
}
