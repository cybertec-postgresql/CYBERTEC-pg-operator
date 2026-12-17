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
	"fmt"
	"log"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"
)

var KubectlPgVersion string = "1.0"

// versionCmd represents the version command
var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "version of kubectl-pg & postgres-operator",
	Long:  `version of kubectl-pg and current running postgres-operator`,
	Run: func(cmd *cobra.Command, args []string) {
		namespace, err := cmd.Flags().GetString("namespace")
		if err != nil {
			log.Fatal(err)
		}
		version(namespace)
	},
	Example: `
#Lists the version of kubectl pg plugin and postgres operator in current namespace
kubectl pg version

#Lists the version of kubectl pg plugin and postgres operator in provided namespace
kubectl pg version -n namespace01
`,
}

func version(namespace string) {
	fmt.Printf("kubectl-pg: %s\n", KubectlPgVersion)

	config := getConfig()
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}

	operatorDeployment := getPostgresOperator(client)
	if operatorDeployment.Name == "" {
		log.Fatal("make sure zalando's postgres operator is running")
	}
	operatorImage := operatorDeployment.Spec.Template.Spec.Containers[0].Image
	imageDetails := strings.Split(operatorImage, ":")
	imageSplit := len(imageDetails)
	imageVersion := imageDetails[imageSplit-1]
	fmt.Printf("Postgres-Operator: %s\n", imageVersion)
}

func init() {
	rootCmd.AddCommand(versionCmd)
	versionCmd.Flags().StringP("namespace", "n", DefaultNamespace, "provide the namespace.")
}
