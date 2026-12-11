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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
)

// fakeEventSink is a minimal events.EventSink that returns a canned result/error
// for every call, recording whether it was invoked.
type fakeEventSink struct {
	result *eventsv1.Event
	err    error
	called int
}

func (s *fakeEventSink) Create(ctx context.Context, event *eventsv1.Event) (*eventsv1.Event, error) {
	s.called++
	return s.result, s.err
}

func (s *fakeEventSink) Update(ctx context.Context, event *eventsv1.Event) (*eventsv1.Event, error) {
	s.called++
	return s.result, s.err
}

func (s *fakeEventSink) Patch(ctx context.Context, oldEvent *eventsv1.Event, data []byte) (*eventsv1.Event, error) {
	s.called++
	return s.result, s.err
}

var _ events.EventSink = (*fakeEventSink)(nil)

func TestQuietEventSink_Create(t *testing.T) {
	event := &eventsv1.Event{}
	event.Namespace = "jobset-system"
	event.Name = "jobset-controller-manager.18d3f976b0a3a155"
	event.Regarding.Namespace = "jobset-system"
	event.Regarding.Name = "jobset-controller-manager"

	t.Run("drops the event and returns no error when its namespace is gone", func(t *testing.T) {
		inner := &fakeEventSink{err: apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "jobset-system")}
		sink := &quietEventSink{EventSink: inner}

		result, err := sink.Create(context.TODO(), event)
		assert.NoError(t, err)
		assert.Nil(t, result)
		assert.Equal(t, 1, inner.called)
	})

	t.Run("passes through success", func(t *testing.T) {
		want := &eventsv1.Event{}
		inner := &fakeEventSink{result: want}
		sink := &quietEventSink{EventSink: inner}

		result, err := sink.Create(context.TODO(), event)
		assert.NoError(t, err)
		assert.Same(t, want, result)
	})

	t.Run("passes through unrelated errors", func(t *testing.T) {
		boom := errors.New("boom")
		inner := &fakeEventSink{err: boom}
		sink := &quietEventSink{EventSink: inner}

		result, err := sink.Create(context.TODO(), event)
		assert.Equal(t, boom, err)
		assert.Nil(t, result)
	})

	t.Run("passes through a NotFound for something other than the namespace", func(t *testing.T) {
		notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "events"}, event.Name)
		inner := &fakeEventSink{err: notFound}
		sink := &quietEventSink{EventSink: inner}

		result, err := sink.Create(context.TODO(), event)
		assert.Equal(t, notFound, err)
		assert.Nil(t, result)
	})
}

func TestQuietEventSink_Patch(t *testing.T) {
	event := &eventsv1.Event{}
	event.Namespace = "jobset-system"
	event.Name = "jobset-controller-manager.18d3f976b0a3a155"

	inner := &fakeEventSink{err: apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "jobset-system")}
	sink := &quietEventSink{EventSink: inner}

	result, err := sink.Patch(context.TODO(), event, []byte("{}"))
	assert.NoError(t, err)
	assert.Nil(t, result)
	assert.Equal(t, 1, inner.called)
}
