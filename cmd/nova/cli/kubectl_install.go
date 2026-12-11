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
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func createOrOverwriteSymlink(oldname, newname string) error {
	// Remove the existing symlink if it exists
	if err := os.Remove(newname); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove existing symlink: %w", err)
	}

	// Create a new symlink
	if err := os.Symlink(oldname, newname); err != nil {
		return fmt.Errorf("failed to create symlink: %w", err)
	}

	return nil
}

func initKubectlInstallCommand(rootCmd *cobra.Command) {
	initCmd := &cobra.Command{
		Use:     "kubectl-install",
		Aliases: []string{"l"},
		Short:   "kubectl-install installs this binary as kubectl plugin",
		Long:    "kubectl-install creates a symlink to the /usr/local/bin/kubectl-nova, so the Nova CLI can be used as kubectl plugin",
		Args:    cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			progPath, err := getProgramPath()
			if err != nil {
				return err
			}
			return createOrOverwriteSymlink(progPath, "/usr/local/bin/kubectl-nova")
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	rootCmd.AddCommand(initCmd)
}

func getProgramPath() (string, error) {
	return os.Executable()
}
