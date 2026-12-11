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
	"context"

	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/runtime"
	typedeventsv1 "k8s.io/client-go/kubernetes/typed/events/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2"
)

// NewQuietEventRecorder builds an events.EventRecorder backed by its own
// events.EventBroadcaster, rather than the shared one from a controller-runtime
// Manager: controller-runtime offers no hook to customize the sink used by the
// (non-deprecated) structured events.EventBroadcaster it constructs internally,
// and that customization is exactly what's needed here.
//
// The sink this recorder uses drops -- rather than logging as an Error -- a
// rejection caused solely by the event's own namespace being unavailable,
// either because it no longer exists or because it is terminating.
// client-go's structured event broadcaster batches/aggregates isomorphic
// events for up to 6 minutes (events.finishTime) before attempting to write
// them to the API server. If a scheduling group's Namespace member is deleted
// in that window -- an expected race during scheduling-group teardown, since
// other members of the group may still be pending deletion -- every event
// buffered for an object in that namespace fails, either with a "namespaces
// ... not found" error (namespace already gone) or a "forbidden ... because
// it is being terminated" error (namespace still finalizing), both of which
// client-go logs unconditionally as an Error, producing log spew for what is
// a normal, harmless teardown race.
func NewQuietEventRecorder(
	ctx context.Context,
	config *rest.Config,
	scheme *runtime.Scheme,
	logger klog.Logger,
	reportingController string,
) (events.EventRecorder, error) {
	client, err := typedeventsv1.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	broadcaster := events.NewBroadcaster(&quietEventSink{EventSink: &events.EventSinkImpl{Interface: client}})
	if err := broadcaster.StartRecordingToSinkWithContext(ctx); err != nil {
		return nil, err
	}
	if _, err := broadcaster.StartLogging(logger.V(1)); err != nil {
		return nil, err
	}
	return broadcaster.NewRecorder(scheme, reportingController), nil
}

// quietEventSink wraps an events.EventSink, suppressing rejections caused
// solely by the event's own namespace no longer existing. See
// NewQuietEventRecorder for why this is needed.
type quietEventSink struct {
	events.EventSink
}

func (s *quietEventSink) Create(ctx context.Context, event *eventsv1.Event) (*eventsv1.Event, error) {
	result, err := s.EventSink.Create(ctx, event)
	return dropIfEventNamespaceMissing(event, result, err)
}

func (s *quietEventSink) Update(ctx context.Context, event *eventsv1.Event) (*eventsv1.Event, error) {
	result, err := s.EventSink.Update(ctx, event)
	return dropIfEventNamespaceMissing(event, result, err)
}

func (s *quietEventSink) Patch(ctx context.Context, oldEvent *eventsv1.Event, data []byte) (*eventsv1.Event, error) {
	result, err := s.EventSink.Patch(ctx, oldEvent, data)
	return dropIfEventNamespaceMissing(oldEvent, result, err)
}

// dropIfEventNamespaceMissing reports success for an event write that failed
// only because the event's own namespace is unavailable (gone or
// terminating), so that client-go's broadcaster neither logs the rejection
// as an Error nor retries it (retrying can't help: the namespace, and thus
// the event, is going away).
func dropIfEventNamespaceMissing(event, result *eventsv1.Event, err error) (*eventsv1.Event, error) {
	if err == nil || !isNamespaceMissingError(err, event.Namespace) {
		return result, err
	}
	klog.V(2).Infof("dropping event %s/%s (regarding %s/%s): namespace unavailable: %s",
		event.Namespace, event.Name, event.Regarding.Namespace, event.Regarding.Name, err)
	return nil, nil
}
