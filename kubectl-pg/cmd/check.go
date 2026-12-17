/*
Copyright © 2019 Vineeth Pothulapati <vineethpothulapati@outlook.com>

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

Portions of this project were originally released under the MIT License;
see the NOTICE file for the retained notices.
*/

package cmd

import (
	"context"
	"fmt"
	"log"

	"github.com/spf13/cobra"
	postgresConstants "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	v1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/typed/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// checkCmd represent kubectl pg check.
var checkCmd = &cobra.Command{
	Use:   "check",
	Short: "Checks the Postgres operator is installed in the k8s cluster",
	Long: `Checks that the Postgres CRD is registered in a k8s cluster.
This means that the operator pod was able to start normally.`,
	Run: func(cmd *cobra.Command, args []string) {
		check()
	},
	Example: `
kubectl pg check
`,
}

// check validates postgresql CRD registered or not.
func check() *v1.CustomResourceDefinition {
	config := getConfig()
	apiExtClient, err := apiextv1.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}

	crdInfo, err := apiExtClient.CustomResourceDefinitions().Get(context.TODO(), postgresConstants.PostgresCRDResouceName, metav1.GetOptions{})
	if err != nil {
		log.Fatal(err)
	}

	if crdInfo.Name == postgresConstants.PostgresCRDResouceName {
		fmt.Printf("Postgres Operator is installed in the k8s cluster.\n")
	} else {
		fmt.Printf("Postgres Operator is not installed in the k8s cluster.\n")
	}
	return crdInfo
}

func init() {
	rootCmd.AddCommand(checkCmd)
}
