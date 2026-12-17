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
	"log"
	"os"
	user "os/user"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// connectCmd represents the kubectl pg connect command
var connectCmd = &cobra.Command{
	Use:   "connect",
	Short: "Connects to the shell prompt, psql prompt of postgres cluster",
	Long:  `Connects to the shell prompt, psql prompt of postgres cluster and also to specified replica or master.`,
	Run: func(cmd *cobra.Command, args []string) {
		clusterName, _ := cmd.Flags().GetString("cluster")
		master, _ := cmd.Flags().GetBool("master")
		replica, _ := cmd.Flags().GetString("replica")
		psql, _ := cmd.Flags().GetBool("psql")
		userName, _ := cmd.Flags().GetString("user")
		dbName, _ := cmd.Flags().GetString("database")

		if psql {
			if userName == "" {
				userInfo, err := user.Current()
				if err != nil {
					log.Fatal(err)
				}
				userName = userInfo.Username
			}
		}
		if dbName == "" {
			dbName = userName
		}

		connect(clusterName, master, replica, psql, userName, dbName)
	},
	Example: `
#connects to the master of postgres cluster
kubectl pg connect -c cluster -m

#connects to the random replica of postgres cluster
kubectl pg connect -c cluster

#connects to the provided replica number of postgres cluster
kubectl pg connect -c cluster -r 2

#connects to psql prompt of master for provided postgres cluster with current shell user
kubectl pg connect -c cluster -p -m

#connects to psql prompt of random replica for provided postgres cluster with provided user and db
kubectl pg connect -c cluster -p -u user01 -d db01
`,
}

func connect(clusterName string, master bool, replica string, psql bool, user string, dbName string) {
	config := getConfig()
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}

	podName := getPodName(clusterName, master, replica)
	var execRequest *rest.Request

	if psql {
		execRequest = client.CoreV1().RESTClient().Post().Resource("pods").
			Name(podName).
			Namespace(getCurrentNamespace()).
			SubResource("exec").
			Param("container", "postgres").
			Param("command", "psql").
			Param("command", dbName).
			Param("command", user).
			Param("stdin", "true").
			Param("stdout", "true").
			Param("stderr", "true").
			Param("tty", "true")
	} else {
		execRequest = client.CoreV1().RESTClient().Post().Resource("pods").
			Name(podName).
			Namespace(getCurrentNamespace()).
			SubResource("exec").
			Param("container", "postgres").
			Param("command", "su").
			Param("command", "postgres").
			Param("stdin", "true").
			Param("stdout", "true").
			Param("stderr", "true").
			Param("tty", "true")
	}

	exec, err := remotecommand.NewSPDYExecutor(config, "POST", execRequest.URL())
	if err != nil {
		log.Fatal(err)
	}

	err = exec.Stream(remotecommand.StreamOptions{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Tty:    true,
	})
	if err != nil {
		log.Fatal(err)
	}
}

func init() {
	connectCmd.Flags().StringP("cluster", "c", "", "provide the cluster name.")
	connectCmd.Flags().BoolP("master", "m", false, "connect to master.")
	connectCmd.Flags().StringP("replica", "r", "", "connect to replica. Specify replica number.")
	connectCmd.Flags().BoolP("psql", "p", false, "connect to psql prompt.")
	connectCmd.Flags().StringP("user", "u", "", "provide user.")
	connectCmd.Flags().StringP("database", "d", "", "provide database name.")
	rootCmd.AddCommand(connectCmd)
}
