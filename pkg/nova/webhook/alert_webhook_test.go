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

package webhook

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/util/validation"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testAuthToken = "alert-webhook-token"

func newAuthedAlertHandler(t *testing.T) *AlertHandler {
	t.Helper()
	fakeClient := runtimefake.NewClientBuilder().Build()
	_ = v1alpha1.Install(fakeClient.Scheme())
	return &AlertHandler{
		Context:   context.TODO(),
		Client:    fakeClient,
		AuthToken: testAuthToken,
	}
}

func TestRecoveryRunGeneratedThroughWebhook(t *testing.T) {
	alertHandler := newAuthedAlertHandler(t)
	fakeClient := alertHandler.Client

	alertPayload := `{
		"receiver": "webhook",
		"status": "firing",
		"alerts": [
			{
				"status": "firing",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-1"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				},
                "fingerprint": "123"
			}
		]
	}`
	req, err := http.NewRequest("POST", "/alerts", bytes.NewBuffer([]byte(alertPayload)))
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)

	rr := httptest.NewRecorder()
	alertHandler.ServeHTTP(rr, req)

	status := rr.Code
	assert.Equal(t, http.StatusAccepted, status, "handler returned wrong status code: got %v want %v", status, http.StatusAccepted)

	receivedAlertList := &v1alpha1.ReceivedAlertList{}
	err = fakeClient.List(context.TODO(), receivedAlertList)
	assert.NoError(t, err)

	assert.Len(t, receivedAlertList.Items, 1)
	assert.True(t, strings.HasPrefix(receivedAlertList.Items[0].Name, "higherrorrate"))
}

func TestRecoveryRunGeneratedThroughWebhook_WithoutDuplicate(t *testing.T) {
	alertHandler := newAuthedAlertHandler(t)
	fakeClient := alertHandler.Client

	alertPayload := `{
		"receiver": "webhook",
		"status": "firing",
		"alerts": [
			{
				"status": "firing",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-1"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				},
				"fingerprint": "123"
			},
			{
				"status": "firing",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-1"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				},
				"fingerprint": "123"
			}
		]
	}`
	req, err := http.NewRequest("POST", "/alerts", bytes.NewBuffer([]byte(alertPayload)))
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)

	rr := httptest.NewRecorder()
	alertHandler.ServeHTTP(rr, req)

	status := rr.Code
	assert.Equal(t, http.StatusAccepted, status, "handler returned wrong status code: got %v want %v", status, http.StatusAccepted)

	receivedAlertList := &v1alpha1.ReceivedAlertList{}
	err = fakeClient.List(context.TODO(), receivedAlertList)
	assert.NoError(t, err)

	assert.Len(t, receivedAlertList.Items, 1)
	assert.True(t, strings.HasPrefix(receivedAlertList.Items[0].Name, "higherrorrate"))
}

func TestRecoveryRunGeneratedThroughWebhook_TwoDifferentAlerts(t *testing.T) {
	alertHandler := newAuthedAlertHandler(t)
	fakeClient := alertHandler.Client

	alertPayload := `{
		"receiver": "webhook",
		"status": "firing",
		"alerts": [
			{
				"status": "firing",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-1"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				},
				"fingerprint": "123"
			},
			{
				"status": "firing",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-2"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				},
				"fingerprint": "456"
			}
		]
	}`
	req, err := http.NewRequest("POST", "/alerts", bytes.NewBuffer([]byte(alertPayload)))
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)

	rr := httptest.NewRecorder()
	alertHandler.ServeHTTP(rr, req)

	status := rr.Code
	assert.Equal(t, http.StatusAccepted, status, "handler returned wrong status code: got %v want %v", status, http.StatusAccepted)

	receivedAlertList := &v1alpha1.ReceivedAlertList{}
	err = fakeClient.List(context.TODO(), receivedAlertList)
	assert.NoError(t, err)

	assert.Len(t, receivedAlertList.Items, 2)
	assert.True(t, strings.HasPrefix(receivedAlertList.Items[0].Name, "higherrorrate"))
	assert.True(t, strings.HasPrefix(receivedAlertList.Items[1].Name, "higherrorrate"))
}

func TestRecoveryRunGeneratedThroughWebhook_ResolvedSkipped(t *testing.T) {
	alertHandler := newAuthedAlertHandler(t)
	fakeClient := alertHandler.Client

	alertPayload := `{
		"receiver": "webhook",
		"status": "firing",
		"alerts": [
			{
				"status": "resolved",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-1"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				}
			}
		]
	}`
	req, err := http.NewRequest("POST", "/alerts", bytes.NewBuffer([]byte(alertPayload)))
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)

	rr := httptest.NewRecorder()
	alertHandler.ServeHTTP(rr, req)

	status := rr.Code
	assert.Equal(t, http.StatusAccepted, status, "handler returned wrong status code: got %v want %v", status, http.StatusAccepted)

	receivedAlertList := &v1alpha1.ReceivedAlertList{}
	err = fakeClient.List(context.TODO(), receivedAlertList)
	assert.NoError(t, err)

	assert.Len(t, receivedAlertList.Items, 0)
}

func TestRecoveryRunGeneratedThroughWebhook_TheSameAlertTriggeredLater(t *testing.T) {
	alertHandler := newAuthedAlertHandler(t)
	fakeClient := alertHandler.Client

	alertPayload := `{
		"receiver": "webhook",
		"status": "firing",
		"alerts": [
			{
				"status": "firing",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-1"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				},
				"startsAt": "2023-12-01T08:00:00Z",
				"fingerprint": "123"
			},
			{
				"status": "firing",
				"labels": {
					"alertname": "HighErrorRate",
					"severity": "critical",
					"instance": "webserver-1"
				},
				"annotations": {
					"summary": "High error rate detected in my-service"
				},
				"startsAt": "2023-12-01T16:00:00Z",
				"fingerprint": "123"
			}
		]
	}`
	req, err := http.NewRequest("POST", "/alerts", bytes.NewBuffer([]byte(alertPayload)))
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)

	rr := httptest.NewRecorder()
	alertHandler.ServeHTTP(rr, req)

	status := rr.Code
	assert.Equal(t, http.StatusAccepted, status, "handler returned wrong status code: got %v want %v", status, http.StatusAccepted)

	receivedAlertList := &v1alpha1.ReceivedAlertList{}
	err = fakeClient.List(context.TODO(), receivedAlertList)
	assert.NoError(t, err)

	assert.Len(t, receivedAlertList.Items, 2)
	assert.NotEqual(t, receivedAlertList.Items[0].Name, receivedAlertList.Items[1].Name)
}

func TestAlertWebhookRequiresAuth(t *testing.T) {
	tests := []struct {
		name       string
		authHeader string
		configured string
		wantStatus int
	}{
		{name: "no authorization header", authHeader: "", configured: testAuthToken, wantStatus: http.StatusUnauthorized},
		{name: "wrong token", authHeader: "Bearer wrong", configured: testAuthToken, wantStatus: http.StatusUnauthorized},
		{name: "token without bearer prefix", authHeader: testAuthToken, configured: testAuthToken, wantStatus: http.StatusUnauthorized},
		{name: "empty configured token fails closed", authHeader: "Bearer " + testAuthToken, configured: "", wantStatus: http.StatusUnauthorized},
		{name: "valid token", authHeader: "Bearer " + testAuthToken, configured: testAuthToken, wantStatus: http.StatusAccepted},
		{name: "lowercase bearer scheme accepted", authHeader: "bearer " + testAuthToken, configured: testAuthToken, wantStatus: http.StatusAccepted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := newAuthedAlertHandler(t)
			handler.AuthToken = tt.configured
			req, err := http.NewRequest("POST", "/alerts", bytes.NewBufferString(`{"alerts": []}`))
			assert.NoError(t, err)
			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			assert.Equal(t, tt.wantStatus, rr.Code)
		})
	}
}

func TestAlertWebhookSkipsUnusableAlertNames(t *testing.T) {
	// A fingerprint so long that the fixed suffix alone exceeds the name
	// length budget is the only remaining way to get an unusable name:
	// the alertname part is truncated and empty components get a
	// placeholder.
	tests := []struct {
		name        string
		alertname   string
		fingerprint string
	}{
		{name: "fingerprint leaves no room for the name", alertname: "HighErrorRate", fingerprint: strings.Repeat("f", 100)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := newAuthedAlertHandler(t)
			payload := fmt.Sprintf(`{"alerts": [{"status": "firing", "labels": {"alertname": %q}, "fingerprint": %q}]}`, tt.alertname, tt.fingerprint)
			req, err := http.NewRequest("POST", "/alerts", bytes.NewBufferString(payload))
			assert.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+testAuthToken)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			// Unusable alerts are skipped, not rejected, so Alertmanager
			// does not lose the valid alerts that follow them in the batch.
			assert.Equal(t, http.StatusAccepted, rr.Code)

			receivedAlertList := &v1alpha1.ReceivedAlertList{}
			assert.NoError(t, handler.Client.List(context.TODO(), receivedAlertList))
			assert.Empty(t, receivedAlertList.Items)
		})
	}
}

func TestAlertWebhookProcessesValidAlertAfterUnusableOne(t *testing.T) {
	handler := newAuthedAlertHandler(t)
	payload := fmt.Sprintf(`{
		"alerts": [
			{
				"status": "firing",
				"labels": {"alertname": "HighErrorRate"},
				"fingerprint": %q
			},
			{
				"status": "firing",
				"labels": {"alertname": "HighErrorRate"},
				"fingerprint": "def456"
			}
		]
	}`, strings.Repeat("f", 100))
	req, err := http.NewRequest("POST", "/alerts", bytes.NewBufferString(payload))
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusAccepted, rr.Code)

	receivedAlertList := &v1alpha1.ReceivedAlertList{}
	assert.NoError(t, handler.Client.List(context.TODO(), receivedAlertList))
	assert.Len(t, receivedAlertList.Items, 1)
	assert.True(t, strings.HasPrefix(receivedAlertList.Items[0].Name, "higherrorrate"))
}

func TestAlertWebhookRejectsNonPost(t *testing.T) {
	handler := newAuthedAlertHandler(t)
	req, err := http.NewRequest(http.MethodGet, "/alerts", nil)
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	assert.Equal(t, http.MethodPost, rr.Header().Get("Allow"))
}

func TestAlertWebhookRejectsOversizedBody(t *testing.T) {
	handler := newAuthedAlertHandler(t)
	// Valid JSON that exceeds the size cap: the decoder must hit the
	// MaxBytesReader limit, not a syntax error.
	payload := `{"receiver": "` + strings.Repeat("a", maxAlertWebhookBodyBytes) + `"}`
	req, err := http.NewRequest(http.MethodPost, "/alerts", bytes.NewBufferString(payload))
	assert.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testAuthToken)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rr.Code)

	receivedAlertList := &v1alpha1.ReceivedAlertList{}
	assert.NoError(t, handler.Client.List(context.TODO(), receivedAlertList))
	assert.Empty(t, receivedAlertList.Items)
}

func TestGenerateRecoveryRunNameDistinctInputsDistinctNames(t *testing.T) {
	const startedAt = int64(1700000000)
	// Sanitization collapses these onto the same "a-b-c" string; the raw
	// input hash must keep the names distinct so one alert cannot mask
	// another via AlreadyExists dedup.
	name1, err := generateRecoveryRunName("a-b", "c", startedAt)
	assert.NoError(t, err)
	name2, err := generateRecoveryRunName("a", "b-c", startedAt)
	assert.NoError(t, err)
	assert.NotEqual(t, name1, name2)

	// Determinism: identical inputs produce identical names so
	// firing/resolved and duplicate deliveries still dedup.
	name3, err := generateRecoveryRunName("a-b", "c", startedAt)
	assert.NoError(t, err)
	assert.Equal(t, name1, name3)
}

func TestGenerateRecoveryRunName(t *testing.T) {
	const startedAt = int64(1700000000)
	tests := []struct {
		name      string
		alertname string
		wantPart  string
	}{
		// Dots are collapsed like other invalid characters; a name like
		// "Disk_.Full" must not come out as "disk-.full", which is not a
		// valid DNS-1123 subdomain.
		{name: "dots replaced", alertname: "Disk_.Full", wantPart: "disk-full"},
		{name: "empty alertname gets placeholder", alertname: "", wantPart: emptyNameComponent},
		{name: "all non-ascii alertname gets placeholder", alertname: "!!!", wantPart: emptyNameComponent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := generateRecoveryRunName(tt.alertname, "abc123", startedAt)
			assert.NoError(t, err)
			assert.True(t, strings.HasPrefix(got, tt.wantPart+"-"), "got %q", got)
		})
	}
}

func TestGenerateRecoveryRunNameFitsLabelValueLimit(t *testing.T) {
	const startedAt = int64(1700000000)
	// The received alert controller copies the name into a RecoveryRun
	// label value, which is capped at 63 characters; long alertnames must
	// be truncated, not rejected, or their recovery never starts.
	longNames := []string{
		"PostgresPrimaryReplicationLagHigh",
		"KubePersistentVolumeFillingUp",
		strings.Repeat("a", 250),
	}
	for _, alertname := range longNames {
		got, err := generateRecoveryRunName(alertname, "0123456789abcdef", startedAt)
		assert.NoError(t, err)
		assert.LessOrEqual(t, len(got), maxRecoveryRunNameLength)
		assert.Empty(t, validation.IsValidLabelValue(got), "name %q must be a valid label value", got)
	}

	// Truncated names stay unique via the raw-components hash even when
	// the kept prefixes are identical.
	name1, err := generateRecoveryRunName(strings.Repeat("a", 250)+"X", "abc123", startedAt)
	assert.NoError(t, err)
	name2, err := generateRecoveryRunName(strings.Repeat("a", 250)+"Y", "abc123", startedAt)
	assert.NoError(t, err)
	assert.NotEqual(t, name1, name2)
}
