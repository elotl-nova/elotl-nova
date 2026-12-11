// Copyright The Nova Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"

	"github.com/spf13/cobra"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/printers"
)

func initGetSchedulegroupCommand(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	getSchedulegroupsCmd := &cobra.Command{
		Use:     "schedulegroup",
		Aliases: []string{"schedulegroups"},
		Short:   "get schedulegroups",
		Long:    "get schedulegroups list existing ScheduleGroup objects, and shows to which workload cluster given ScheduleGroup was assigned, as well as SchedulePolicy that was used to pick a target cluster.",
		Example: `
$ kubectl nova get schedulegroups
  NAME                                       NOVA WORKLOAD CLUSTER                   NOVA POLICY NAME    
  ------------------                         --------------------------------------  --------------------------------------

  test-schedule-policy-worker1-dd30999a      wlc-1                                   test-schedule-policy-worker1
  ------------------                         --------------------------------------  --------------------------------------

`,
		RunE: func(cmd *cobra.Command, args []string) error {
			clientset, err := newNovaCRDClient(configFlags)
			if err != nil {
				return err
			}

			groups, err := clientset.PolicyV1alpha1().ScheduleGroups().List(cmd.Context(), v1.ListOptions{})
			if err != nil {
				return err
			}

			template, err := kubectlTemplates.ReadFile("kubectl_templates/schedulegroups.gotemplate")
			if err != nil {
				return err
			}

			tp, err := printers.NewGoTemplatePrinter(template)
			if err != nil {
				return err
			}
			err = tp.PrintObj(groups, os.Stdout)
			if err != nil {
				return err
			}
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	getSchedulegroupsCmd.PersistentFlags().StringVarP(configFlags.Context, "context", "", "nova", "Nova context")
	rootCmd.AddCommand(getSchedulegroupsCmd)
}
