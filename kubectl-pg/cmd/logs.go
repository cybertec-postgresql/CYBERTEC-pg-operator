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
	"io"
	"log"
	"os"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// logsCmd represents the logs command
var logsCmd = &cobra.Command{
	Use:   "logs",
	Short: "This will fetch the logs of the specified postgres cluster & postgres operator",
	Long:  `Fetches the logs of the postgres cluster (i.e master( with -m flag) & replica with (-r 1 pod number) and without -m or -r connects to random replica`,
	Run: func(cmd *cobra.Command, args []string) {
		opLogs, _ := cmd.Flags().GetBool("operator")
		clusterName, _ := cmd.Flags().GetString("cluster")
		master, _ := cmd.Flags().GetBool("master")
		replica, _ := cmd.Flags().GetString("replica")

		if opLogs {
			operatorLogs()
		} else {
			clusterLogs(clusterName, master, replica)
		}
	},
	Example: `
#Fetch the logs of the postgres operator
kubectl pg logs -o

#Fetch the logs of the master for provided cluster
kubectl pg logs -c cluster01 -m

#Fetch the logs of the random replica for provided cluster
kubectl pg logs -c cluster01

#Fetch the logs of the provided replica number of the cluster
kubectl pg logs -c cluster01 -r 3
`,
}

func operatorLogs() {
	config := getConfig()
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}

	operator := getPostgresOperator(client)
	allPods, err := client.CoreV1().Pods(operator.Namespace).List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		log.Fatal(err)
	}

	var operatorPodName string
	for _, pod := range allPods.Items {
		for key, value := range pod.Labels {
			if (key == "name" && value == OperatorName) || (key == "app.kubernetes.io/name" && value == OperatorName) {
				operatorPodName = pod.Name
				break
			}
		}
	}

	execRequest := client.CoreV1().RESTClient().Get().Namespace(operator.Namespace).
		Name(operatorPodName).
		Resource("pods").
		SubResource("log").
		Param("follow", "--follow").
		Param("container", OperatorName)

	readCloser, err := execRequest.Stream(context.TODO())
	if err != nil {
		log.Fatal(err)
	}

	defer readCloser.Close()
	_, err = io.Copy(os.Stdout, readCloser)
	if err != nil {
		log.Fatal(err)
	}
}

func clusterLogs(clusterName string, master bool, replica string) {
	config := getConfig()
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}

	podName := getPodName(clusterName, master, replica)
	execRequest := client.CoreV1().RESTClient().Get().Namespace(getCurrentNamespace()).
		Name(podName).
		Resource("pods").
		SubResource("log").
		Param("follow", "--follow").
		Param("container", "postgres")

	readCloser, err := execRequest.Stream(context.TODO())
	if err != nil {
		log.Fatal(err)
	}

	defer readCloser.Close()
	_, err = io.Copy(os.Stdout, readCloser)
	if err != nil {
		log.Fatal(err)
	}
}

func init() {
	rootCmd.AddCommand(logsCmd)
	logsCmd.Flags().BoolP("operator", "o", false, "logs of operator")
	logsCmd.Flags().StringP("cluster", "c", "", "logs for the provided cluster")
	logsCmd.Flags().BoolP("master", "m", false, "Patroni logs of master")
	logsCmd.Flags().StringP("replica", "r", "", "Patroni logs of replica. Specify replica number.")
}
