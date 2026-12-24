package v1

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

var jsonUnmarshaler = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()

// the clone uses the types of the backup, but not these fields
var unusedFields = map[string]bool{
	"spec.clone.pgbackrest.repo.name":                true,
	"spec.clone.pgbackrest.repo.schedule":            true,
	"spec.clone.pgbackrest.repo.volume":              true,
	"spec.clone.pgbackrest.configuration.protection": true,
}

// missingFields returns the paths of all fields of the type that the schema does not know
func missingFields(path string, typ reflect.Type, schema *apiextv1.JSONSchemaProps) []string {
	if schema.XPreserveUnknownFields != nil && *schema.XPreserveUnknownFields {
		return nil
	}
	switch typ.Kind() {
	case reflect.Pointer:
		return missingFields(path, typ.Elem(), schema)
	case reflect.Slice:
		if schema.Items == nil || schema.Items.Schema == nil {
			return nil // a string for []byte
		}
		return missingFields(path+"[]", typ.Elem(), schema.Items.Schema)
	case reflect.Map:
		if len(schema.Properties) > 0 {
			return nil // the known keys
		}
		if schema.AdditionalProperties == nil || schema.AdditionalProperties.Schema == nil {
			return []string{path + ".*"}
		}
		return missingFields(path+".*", typ.Elem(), schema.AdditionalProperties.Schema)
	case reflect.Struct:
	default:
		return nil
	}
	// types like quantities, times and maintenance windows are written as a single value
	if typ.PkgPath() != reflect.TypeOf(PostgresSpec{}).PkgPath() && reflect.PointerTo(typ).Implements(jsonUnmarshaler) ||
		typ == reflect.TypeOf(MaintenanceWindow{}) {
		return nil
	}
	var missing []string
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" || !field.IsExported() {
			continue
		}
		if name == "" {
			if field.Anonymous {
				missing = append(missing, missingFields(path, field.Type, schema)...)
			}
			continue
		}
		property, ok := schema.Properties[name]
		if !ok {
			missing = append(missing, path+"."+name)
			continue
		}
		missing = append(missing, missingFields(path+"."+name, field.Type, &property)...)
	}
	return missing
}

// The API server drops the fields that the schema does not know: a field of the spec that is missing there can not be
// used.
func TestSpecFieldsAreInTheSchemas(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, tt := range []struct {
		name  string
		typ   reflect.Type
		field string
		code  *apiextv1.CustomResourceValidation
		files []string
	}{
		{"postgresqls", reflect.TypeOf(PostgresSpec{}), "spec", &PostgresCRDResourceValidation,
			[]string{"manifests/postgresql.crd.yaml", "charts/postgres-operator/crds/postgresqls.yaml"}},
		{"operatorconfigurations", reflect.TypeOf(OperatorConfigurationData{}), "configuration", &OperatorConfigCRDResourceValidation,
			[]string{"manifests/operatorconfiguration.crd.yaml", "charts/postgres-operator/crds/operatorconfigurations.yaml"}},
		{"postgresteams", reflect.TypeOf(PostgresTeamSpec{}), "spec", nil,
			[]string{"manifests/postgresteam.crd.yaml", "charts/postgres-operator/crds/postgresteams.yaml"}},
	} {
		schemas := map[string]*apiextv1.JSONSchemaProps{}
		if tt.code != nil {
			schemas["crds.go"] = tt.code.OpenAPIV3Schema
		}
		for _, file := range tt.files {
			content, err := os.ReadFile(filepath.Join(root, file))
			require.NoError(t, err)
			crd := &apiextv1.CustomResourceDefinition{}
			require.NoError(t, yaml.Unmarshal(content, crd))
			schemas[file] = crd.Spec.Versions[0].Schema.OpenAPIV3Schema
		}
		for name, schema := range schemas {
			property, ok := schema.Properties[tt.field]
			require.True(t, ok, name)
			for _, field := range missingFields(tt.field, tt.typ, &property) {
				if !unusedFields[field] {
					t.Errorf("%s (%s): %s is missing", name, tt.name, field)
				}
			}
		}
	}
}
