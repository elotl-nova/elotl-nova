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
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"k8s.io/klog/v2"

	"github.com/elotl-nova/elotl-nova/pkg/bearerauth"
)

const (
	// authTokenEnvVar holds the shared bearer token callers must present.
	// The nova-scheduler JIT Kind path reads the same variable (see
	// hostExecuteAuthTokenEnvVar in pkg/nova/cluster_cloudprovider_scale.go).
	authTokenEnvVar   = "HOST_EXECUTE_AUTH_TOKEN"
	listenAddrEnvVar  = "HOST_EXECUTE_LISTEN_ADDR"
	defaultListenAddr = "127.0.0.1:10000"
	maxRequestBody    = 1 << 20
)

func hostexecute(authToken string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !bearerauth.Authorized(r.Header.Get("Authorization"), authToken) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		reqBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
		if err != nil {
			klog.Warningf("hostexecute: cannot read request body (%d bytes requested): %v", r.ContentLength, err)
			http.Error(w, "cannot read request body", http.StatusBadRequest)
			return
		}

		cmd := exec.Command("/bin/bash", "-c", string(reqBody))
		output, err := cmd.CombinedOutput()
		if err != nil {
			_, _ = fmt.Fprintf(w, "hostexecute err: %v", err)
		}
		// The output of commands like `kind get kubeconfig` contains
		// credentials; never log it. Emit only the size and exit status.
		klog.V(4).Infof("hostexecute ran %d-byte command, got %d bytes of output, exit err: %v", len(reqBody), len(output), err)
		_, _ = fmt.Fprintf(w, "%+v", string(output))
	}
}

func main() {
	// Trim whitespace so a token read from a file with a trailing newline
	// still matches what clients send.
	authToken := strings.TrimSpace(os.Getenv(authTokenEnvVar))
	if authToken == "" {
		klog.Fatalf("%s is not set, refusing to start unauthenticated", authTokenEnvVar)
	}
	listenAddr := os.Getenv(listenAddrEnvVar)
	if listenAddr == "" {
		listenAddr = defaultListenAddr
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/hostexecute", hostexecute(authToken))
	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0,
		IdleTimeout:       120 * time.Second,
	}
	klog.Infof("listening on %s", listenAddr)
	klog.Fatal(srv.ListenAndServe())
}
