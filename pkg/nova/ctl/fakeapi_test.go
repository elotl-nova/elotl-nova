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

package ctl

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// newFakeAPIServer returns a clientset talking to a test HTTP server that answers each
// "METHOD /path" in routes. Any other request fails the test.
//
// The ctl helpers take a concrete *kubernetes.Clientset, so client-go's fake clientset can't be used.
func newFakeAPIServer(t *testing.T, routes map[string]http.HandlerFunc) *kubernetes.Clientset {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected API request: %s %s", r.Method, r.URL.Path)
			notFound(w, r)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	clientset, err := kubernetes.NewForConfig(&rest.Config{
		Host:          srv.URL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
	})
	if err != nil {
		t.Fatalf("creating clientset: %v", err)
	}
	return clientset
}

// respondWith returns a handler that answers with obj as JSON.
func respondWith(obj any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, obj)
	}
}

// respondError returns a handler that answers with a Kubernetes Status error, which client-go
// turns into the matching error (e.g. apierrors.IsNotFound for 404). The reason is also the message.
func respondError(code int, reason metav1.StatusReason) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, code, metav1.Status{
			TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status:   metav1.StatusFailure,
			Reason:   reason,
			Code:     int32(code),
			Message:  string(reason),
		})
	}
}

var (
	notFound      = respondError(http.StatusNotFound, metav1.StatusReasonNotFound)
	forbidden     = respondError(http.StatusForbidden, metav1.StatusReasonForbidden)
	internalError = respondError(http.StatusInternalServerError, metav1.StatusReasonInternalError)
	deleted       = respondWith(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess})
)

func writeJSON(w http.ResponseWriter, code int, obj any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(obj)
}
