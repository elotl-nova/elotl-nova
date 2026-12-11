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

package nova

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/klog/v2"
	"k8s.io/utils/lru"
)

// IgnoreAllDRADeviceClasses, given to SetIgnoredDRADeviceClasses, makes Nova treat every DRA request for
// a device class it does not capacity-check as satisfied, as well as claims it can't fetch from the control
// plane (see PodClaims.Unresolved) -- Nova's original, fail-open behavior.
const IgnoreAllDRADeviceClasses = "*"

// ignoredDRADeviceClasses holds the operator-configured device classes (beyond the built-in
// ComputeDomain ones) whose DRA requests Nova treats as satisfied without checking capacity.
var ignoredDRADeviceClasses atomic.Pointer[map[string]struct{}]

// draWarningInterval is the minimum time between repeats of one DRA warning (see warnDRARateLimited).
const draWarningInterval = 10 * time.Minute

// maxDRACacheEntries bounds the DRA caches keyed by strings from workloads (device class names, selector
// expressions), so workloads with many distinct values can't grow scheduler memory without limit; the least
// recently used entries are evicted.
const maxDRACacheEntries = 1000

// draWarningLastLogged maps a DRA warning's key to when it was last logged at warning level. draWarningMu
// makes checking and updating an entry atomic, so concurrent callers don't each log the same warning.
var (
	draWarningMu         sync.Mutex
	draWarningLastLogged = lru.New(maxDRACacheEntries)
)

// builtinIgnoredDRADeviceClasses are device classes Nova knows about but deliberately does not
// capacity-check, because placement for them is handled by other means.
var builtinIgnoredDRADeviceClasses = map[string]struct{}{
	NvidiaDRAComputeDomainChannelDeviceClass: {},
	NvidiaDRAComputeDomainDaemonDeviceClass:  {},
}

// Possible future improvement: rather than recognizing device classes by name (the supported and ignored
// lists here), Nova could read each DeviceClass and evaluate its CEL selectors against the gpu.nvidia.com
// devices it already tracks (see GetDevicesMatchingSelector), so that e.g. a custom DeviceClass selecting
// NVIDIA GPUs by productName gets a real capacity check without operator configuration. DeviceClasses are
// cluster-scoped objects in each workload cluster, so agents would need to report them to the control
// plane. Classes Nova still couldn't evaluate (e.g. other drivers') would keep the behavior here.

// SetIgnoredDRADeviceClasses configures the DRA device classes, beyond the ones Nova capacity-checks
// (gpu.nvidia.com, mig.nvidia.com) and the NVIDIA ComputeDomain classes, whose requests Nova treats as
// satisfied on every node. Requests for any other device class are treated as unsatisfiable, so a
// workload Nova cannot verify fits is not placed. IgnoreAllDRADeviceClasses ignores every class.
// Blank entries are skipped. It is meant to be called once at startup.
func SetIgnoredDRADeviceClasses(classes []string) {
	set := make(map[string]struct{}, len(classes))
	for _, class := range classes {
		if class = strings.TrimSpace(class); class != "" {
			set[class] = struct{}{}
		}
	}
	ignoredDRADeviceClasses.Store(&set)

	if len(set) == 0 {
		return
	}
	names := slices.Sorted(maps.Keys(set))
	klog.Infof("DRA requests for device classes %v are treated as satisfied without checking capacity", names)
	for _, class := range names {
		if isSupportedDeviceClass(class) {
			klog.Warningf("ignored DRA device class %s has no effect: Nova always checks capacity for it", class)
		}
	}
}

func isSupportedDeviceClass(devClass string) bool {
	return devClass == NvidiaDRAGPUDeviceClass || devClass == NvidiaDRAMIGDeviceClass
}

// isUnknownDeviceClass reports whether requests for devClass are unsatisfiable: Nova neither checks its
// capacity nor is configured to ignore it.
func isUnknownDeviceClass(devClass string) bool {
	return !isSupportedDeviceClass(devClass) && !isIgnoredDeviceClass(devClass)
}

// ignoresAllDRADeviceClasses reports whether IgnoreAllDRADeviceClasses is configured.
func ignoresAllDRADeviceClasses() bool {
	configured := ignoredDRADeviceClasses.Load()
	if configured == nil {
		return false
	}
	_, ok := (*configured)[IgnoreAllDRADeviceClasses]
	return ok
}

// isIgnoredDeviceClass reports whether requests for devClass, which Nova does not capacity-check, should
// nonetheless be treated as satisfied rather than unsatisfiable.
func isIgnoredDeviceClass(devClass string) bool {
	if _, ok := builtinIgnoredDRADeviceClasses[devClass]; ok || ignoresAllDRADeviceClasses() {
		return true
	}
	configured := ignoredDRADeviceClasses.Load()
	if configured == nil {
		return false
	}
	_, ok := (*configured)[devClass]
	return ok
}

// warnDRARateLimited logs a warning for key at most once per draWarningInterval, and otherwise at V(4).
// DRA requests are checked on the capacity-estimation hot path, once per node per placement attempt, so
// logging every occurrence would flood the scheduler log, while logging only once could lose the
// explanation for a workload that stays unplaced.
func warnDRARateLimited(key, format string, args ...any) {
	now := time.Now()
	draWarningMu.Lock()
	last, ok := draWarningLastLogged.Get(key)
	recent := ok && now.Sub(last.(time.Time)) < draWarningInterval
	if !recent {
		draWarningLastLogged.Add(key, now)
	}
	draWarningMu.Unlock()
	if recent {
		klog.V(4).Infof(format, args...)
		return
	}
	klog.Warningf(format, args...)
}

// warnUnknownDeviceClass logs that requests for devClass make workloads unplaceable.
func warnUnknownDeviceClass(devClass string) {
	warnDRARateLimited(devClass, "cannot satisfy requests for device class %s unknown to Nova, so workloads "+
		"requesting it will not be placed; use --dra-ignored-device-classes to treat it as satisfied", devClass)
}
