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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testAuthToken = "test-token"

func serve(authedToken string, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	hostexecute(authedToken).ServeHTTP(rec, req)
	return rec
}

func postRequest(t *testing.T, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/hostexecute", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testAuthToken)
	return req
}

func TestHostExecuteRejectsUnauthenticatedRequests(t *testing.T) {
	tests := []struct {
		name          string
		authHeader    string
		configuredTok string
	}{
		{name: "no authorization header", authHeader: "", configuredTok: testAuthToken},
		{name: "wrong token", authHeader: "Bearer wrong", configuredTok: testAuthToken},
		{name: "token without bearer prefix", authHeader: testAuthToken, configuredTok: testAuthToken},
		{name: "empty configured token fails closed", authHeader: "Bearer " + testAuthToken, configuredTok: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/hostexecute", strings.NewReader("touch /tmp/should-not-run"))
			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}
			rec := serve(tt.configuredTok, req)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
		})
	}
}

func TestHostExecuteRejectsNonPostMethod(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/hostexecute", nil)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)
	rec := serve(testAuthToken, req)
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestHostExecuteAcceptsLowercaseBearerScheme(t *testing.T) {
	req := postRequest(t, "echo -n hello-nova")
	req.Header.Set("Authorization", "bearer "+testAuthToken)
	rec := serve(testAuthToken, req)
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestHostExecuteRunsCommandWithValidToken(t *testing.T) {
	rec := serve(testAuthToken, postRequest(t, "echo -n hello-nova"))
	require.Equal(t, http.StatusOK, rec.Code)
	body, err := io.ReadAll(rec.Result().Body)
	require.NoError(t, err)
	assert.Equal(t, "hello-nova", string(body))
}

func TestHostExecuteReportsCommandFailure(t *testing.T) {
	rec := serve(testAuthToken, postRequest(t, "exit 3"))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "exit status 3")
}
