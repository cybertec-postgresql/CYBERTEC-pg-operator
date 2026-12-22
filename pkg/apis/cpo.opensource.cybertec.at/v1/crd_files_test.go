package v1

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"sigs.k8s.io/yaml"
)

// Helm does not render files in crds/, and the API server refuses schemas that are not structural: both made a fresh
// install fail.
func TestCRDFilesAreValid(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	files, err := filepath.Glob(filepath.Join(root, "charts", "postgres-operator", "crds", "*.yaml"))
	require.NoError(t, err)
	manifests, err := filepath.Glob(filepath.Join(root, "manifests", "*.crd.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	require.NotEmpty(t, manifests)

	for _, file := range append(files, manifests...) {
		t.Run(filepath.Base(filepath.Dir(file))+"/"+filepath.Base(file), func(t *testing.T) {
			content, err := os.ReadFile(file)
			require.NoError(t, err)
			require.NotContains(t, string(content), "{{", "not a template")
			crd := &apiextv1.CustomResourceDefinition{}
			require.NoError(t, yaml.UnmarshalStrict(content, crd), "unknown or duplicate keys")
			require.NotEmpty(t, crd.Spec.Versions)
			for _, version := range crd.Spec.Versions {
				internal := &apiextensions.JSONSchemaProps{}
				require.NoError(t, apiextv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(version.Schema.OpenAPIV3Schema, internal, nil))
				schema, err := structuralschema.NewStructural(internal)
				require.NoError(t, err)
				require.Empty(t, structuralschema.ValidateStructural(nil, schema))
			}
		})
	}
}
