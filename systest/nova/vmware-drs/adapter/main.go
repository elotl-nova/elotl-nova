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

// Command vmware-drs-adapter is a prototype bridge that lets Nova, running in schedule-only mode, choose a
// VMware DRS cluster for each VM. See ../README.md.
//
//	sim    serve a vCenter simulator (vcsim) with DRS clusters, hosts and running VMs
//	sync   mirror one DRS cluster into a shadow Kubernetes cluster (hosts -> KWOK Nodes, VMs -> Pods)
//	place  act on Nova's decisions: create/destroy VMs in the DRS cluster Nova picked
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: vmware-drs-adapter sim|sync|place [flags]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "sim":
		err = runSim(ctx, os.Args[2:])
	case "sync":
		err = runSync(ctx, os.Args[2:])
	case "place":
		err = runPlace(ctx, os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}
