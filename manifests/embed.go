// Package manifests provides manifests the operator applies itself.
package manifests

import _ "embed"

// OperatorConfigurationCRD is the CustomResourceDefinition of the operator configuration.
//
//go:embed operatorconfiguration.crd.yaml
var OperatorConfigurationCRD []byte
