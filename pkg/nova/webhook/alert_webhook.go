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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"encoding/json"

	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/bearerauth"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// AlertWebhookAuthTokenEnvVar holds the shared bearer token Alertmanager must
// present (http_config.authorization in the Alertmanager receiver config).
// When unset the handler rejects every request.
const AlertWebhookAuthTokenEnvVar = "ALERT_WEBHOOK_AUTH_TOKEN"

// invalidDNS1123Chars matches runs of characters a DNS-1123 name cannot
// contain, including ".": dots would survive as name separators but make
// names like "Disk_.Full" invalid ("disk-.full" has a label ending in '-'),
// so they are collapsed like any other invalid character.
var invalidDNS1123Chars = regexp.MustCompile(`[^a-z0-9-]+`)

// maxAlertWebhookBodyBytes caps the JSON payload accepted per request; 5 MiB
// is far above any real Alertmanager batch and well below what the decode
// would otherwise buffer without limit.
const maxAlertWebhookBodyBytes = 5 << 20

// maxRecoveryRunNameLength bounds generated names at 63 characters, not the
// 253 IsDNS1123Subdomain would allow: the received alert controller copies
// the ReceivedAlert name into the RecoveryRun's
// nova.elotl.co/received-alert-name label, and label values are capped at
// 63 characters.
const maxRecoveryRunNameLength = 63

// emptyNameComponent stands in for a name component that has no DNS-1123
// characters at all (empty or all-non-ASCII input), so the generated name
// never starts or ends with '-'.
const emptyNameComponent = "unnamed"

type AlertHandler struct {
	Context   context.Context
	Client    client.Client
	AuthToken string
}

func (d *AlertHandler) authorized(req *http.Request) bool {
	return bearerauth.Authorized(req.Header.Get("Authorization"), d.AuthToken)
}

func (d *AlertHandler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !d.authorized(req) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	klog.Infof("Start handling request from alertmanager")
	defer func() {
		err := req.Body.Close()
		if err != nil {
			klog.Warningf("Error closing request body: %v", err)
		}
	}()

	klog.Infof("Request Method: %s", req.Method)
	klog.Infof("Request URL: %s", req.URL.String())

	var data Data

	// Cap the decoded body so an authenticated-but-broken sender cannot
	// make the handler buffer an unbounded payload.
	req.Body = http.MaxBytesReader(w, req.Body, maxAlertWebhookBodyBytes)
	decoder := json.NewDecoder(req.Body)
	err := decoder.Decode(&data)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Error parsing JSON", http.StatusBadRequest)
		return
	}

	for _, alert := range data.Alerts {
		klog.Infof("Received alert: %s - %s\n", alert.Status, alert.Labels["alertname"])

		recoveryRunName, err := generateRecoveryRunName(alert.Labels["alertname"], alert.Fingerprint, alert.StartsAt.Unix())
		if err != nil {
			// Alertmanager does not retry 4xx responses, so dropping the
			// rest of the batch over one unusable alert would lose the
			// valid alerts after it. Log and skip instead; the rest are
			// still processed and the batch is still acknowledged.
			klog.Warningf("Skipping alert with unusable name components (alertname %q, fingerprint %q): %v",
				alert.Labels["alertname"], alert.Fingerprint, err)
			continue
		}
		if alert.Status == AlertResolved {
			klog.Infof("Skipping alert, recovery run resolved %s", recoveryRunName)
			continue
		}

		alert := recoveryv1alpha1.ReceivedAlert{
			ObjectMeta: metav1.ObjectMeta{
				Name: recoveryRunName,
			},
			Spec: recoveryv1alpha1.ReceivedAlertSpec{
				Labels: alert.Labels,
			},
		}

		if err := d.Client.Create(d.Context, &alert, &client.CreateOptions{}); err != nil {
			if apierrors.IsAlreadyExists(err) {
				klog.Infof("Skipping, alert %v already exists", recoveryRunName)
				continue
			}
			http.Error(w, fmt.Sprintf("ERROR CREATING RecoveryRun: %v", err), http.StatusInternalServerError)
			return
		}
	}
	klog.Infof("Received alerts created")

	w.WriteHeader(http.StatusAccepted)
}

func generateRecoveryRunName(alertName, fingerprint string, startedAt int64) (string, error) {
	suffix := fmt.Sprintf("-%s-%d-%s",
		sanitizeDNS1123Component(fingerprint), startedAt, rawComponentsHash(alertName, fingerprint))
	namePart := sanitizeDNS1123Component(alertName)
	// Truncate the alertname part to whatever budget the suffix leaves so
	// the whole name fits the label-value cap; the raw-components hash in
	// the suffix keeps truncated names unique.
	if budget := maxRecoveryRunNameLength - len(suffix); len(namePart) > budget {
		namePart = strings.TrimRight(namePart[:max(budget, 0)], "-")
	}
	name := namePart + suffix
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return "", fmt.Errorf("cannot build a valid resource name from alertname %q and fingerprint %q: %s",
			alertName, fingerprint, strings.Join(errs, "; "))
	}
	return name, nil
}

// rawComponentsHash disambiguates the sanitized name: sanitization collapses
// distinct inputs onto the same string ("a-b"+"c" and "a"+"b-c" both sanitize
// to "a-b-c"), which would make one alert's deduped name mask another's. A
// short hash of the raw, NUL-separated values keeps distinct alerts distinct
// while staying deterministic for firing/resolved dedup.
func rawComponentsHash(alertName, fingerprint string) string {
	sum := sha256.Sum256([]byte(alertName + "\x00" + fingerprint))
	return hex.EncodeToString(sum[:4])
}

// Alertmanager alert names are commonly CamelCase, which the API server would
// reject as an object name, so components are normalized to DNS-1123 form
// before use. A component with no usable characters at all falls back to a
// placeholder so the generated name stays valid. Determinism matters
// (firing/resolved dedup) and is preserved.
func sanitizeDNS1123Component(s string) string {
	s = strings.ToLower(s)
	s = invalidDNS1123Chars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return emptyNameComponent
	}
	return s
}
