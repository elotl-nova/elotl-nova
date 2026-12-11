/*
Copyright 2018 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package dynamicinformer

import (
	"context"
	"sync"
	"time"

	"k8s.io/klog/v2"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamiclister"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
)

// NewDynamicSharedInformerFactory constructs a new instance of dynamicSharedInformerFactory for all namespaces.
func NewDynamicSharedInformerFactory(client dynamic.Interface) DynamicSharedInformerFactory {
	// (Paweł): setting defaultResync to 10 hours, because it's a default for all controllers
	// in the controller-runtime/pkg/manager.
	// Comment from config there:
	// // SyncPeriod determines the minimum frequency at which watched resources are
	//	// reconciled. A lower period will correct entropy more quickly, but reduce
	//	// responsiveness to change if there are many watched resources. Change this
	//	// value only if you know what you are doing. Defaults to 10 hours if unset.
	//	// there will a 10 percent jitter between the SyncPeriod of all controllers
	//	// so that all controllers will not send list requests simultaneously
	// (Paweł): I think we were missing events because we had it set to 5 seconds before
	defaultResync := 10 * time.Hour
	return NewFilteredDynamicSharedInformerFactory(client, defaultResync, metav1.NamespaceAll, nil)
}

type informerContext struct {
	started bool
	cancel  context.CancelFunc
}

// NewFilteredDynamicSharedInformerFactory constructs a new instance of dynamicSharedInformerFactory.
// Listers obtained via this factory will be subject to the same filters as specified here.
func NewFilteredDynamicSharedInformerFactory(client dynamic.Interface, defaultResync time.Duration, namespace string, tweakListOptions TweakListOptionsFunc) DynamicSharedInformerFactory {
	return &dynamicSharedInformerFactory{
		client:           client,
		defaultResync:    defaultResync,
		namespace:        namespace,
		informers:        map[schema.GroupVersionResource]informers.GenericInformer{},
		startedInformers: make(map[schema.GroupVersionResource]informerContext),
		tweakListOptions: tweakListOptions,
	}
}

type dynamicSharedInformerFactory struct {
	client        dynamic.Interface
	defaultResync time.Duration
	namespace     string

	lock      sync.RWMutex
	informers map[schema.GroupVersionResource]informers.GenericInformer
	// startedInformers is used for tracking which informers have been started.
	// This allows Start() to be called multiple times safely.
	startedInformers map[schema.GroupVersionResource]informerContext
	tweakListOptions TweakListOptionsFunc
}

var _ DynamicSharedInformerFactory = &dynamicSharedInformerFactory{}

func (f *dynamicSharedInformerFactory) ForResource(gvr schema.GroupVersionResource) (informers.GenericInformer, bool) {
	f.lock.Lock()
	defer f.lock.Unlock()

	key := gvr
	informer, exists := f.informers[key]
	if exists {
		return informer, false
	}

	informer = NewFilteredDynamicInformer(f.client, gvr, f.namespace, f.defaultResync, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc}, f.tweakListOptions)
	f.informers[key] = informer

	return informer, true
}

// Start initializes all requested informers.
func (f *dynamicSharedInformerFactory) Start(ctx context.Context) {
	f.lock.Lock()
	defer f.lock.Unlock()

	for informerType, informer := range f.informers {
		if !f.startedInformers[informerType].started {
			// create a child context off the parent context, calling the cancelFunc will stop the informer
			childContext, canelFunc := context.WithCancel(ctx)
			go informer.Informer().Run(childContext.Done()) // starts the informer
			f.startedInformers[informerType] = informerContext{started: true, cancel: canelFunc}
			klog.Infof("started informer for gvr(%v)", informerType)
		}
	}
}

// WaitForCacheSync waits for all started informers' cache were synced.
func (f *dynamicSharedInformerFactory) WaitForCacheSync(stopCh <-chan struct{}) map[schema.GroupVersionResource]bool {
	informers := func() map[schema.GroupVersionResource]cache.SharedIndexInformer {
		f.lock.RLock()
		defer f.lock.RUnlock()

		informers := map[schema.GroupVersionResource]cache.SharedIndexInformer{}
		for informerType, informer := range f.informers {
			if f.startedInformers[informerType].started {
				informers[informerType] = informer.Informer()
			}
		}
		return informers
	}()

	res := map[schema.GroupVersionResource]bool{}
	for informType, informer := range informers {
		res[informType] = cache.WaitForCacheSync(stopCh, informer.HasSynced)
	}
	return res
}

func (f *dynamicSharedInformerFactory) HasResource(gvr schema.GroupVersionResource) bool {
	f.lock.RLock()
	defer f.lock.RUnlock()
	_, exists := f.informers[gvr]
	return exists
}

func (f *dynamicSharedInformerFactory) RemoveResource(gvr schema.GroupVersionResource) {
	f.lock.Lock()
	defer f.lock.Unlock()

	if informer, ok := f.startedInformers[gvr]; ok && informer.started {
		informer.cancel()
		klog.Infof("stopped informer for gvr(%v)", gvr)
		delete(f.startedInformers, gvr)
	}

	delete(f.informers, gvr)
}

// NewFilteredDynamicInformer constructs a new informer for a dynamic type.
func NewFilteredDynamicInformer(client dynamic.Interface, gvr schema.GroupVersionResource, namespace string, resyncPeriod time.Duration, indexers cache.Indexers, tweakListOptions TweakListOptionsFunc) informers.GenericInformer {
	listWatch := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			if tweakListOptions != nil {
				tweakListOptions(&options)
			}
			return client.Resource(gvr).Namespace(namespace).List(ctx, options)
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			if tweakListOptions != nil {
				tweakListOptions(&options)
			}
			return client.Resource(gvr).Namespace(namespace).Watch(ctx, options)
		},
	}

	informer := cache.NewSharedIndexInformerWithOptions(
		cache.ToListWatcherWithWatchListSemantics(listWatch, client),
		&unstructured.Unstructured{},
		cache.SharedIndexInformerOptions{
			ResyncPeriod:      resyncPeriod,
			Indexers:          indexers,
			ObjectDescription: gvr.String(),
		},
	)

	// Strip managedFields from the in-memory cache store to reduce memory usag
	if err := informer.SetTransform(StripCacheFields); err != nil {
		klog.Errorf("Failed to set transform function for memory optimization: %v", err)
	}

	return &dynamicInformer{
		gvr:      gvr,
		informer: informer,
	}
}

// StripCacheFields strips managedFields, selfLink, creationTimestamp, and status from
// the in-memory cache. For pod workload kinds it also projects the spec down to only
// scheduling-relevant fields (replicas, tolerations, resources, etc.); the full object
// is re-fetched in upsertSchedule when writing the schedule ConfigMap.
func StripCacheFields(obj interface{}) (interface{}, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return obj, nil
	}
	u.SetManagedFields(nil)
	content := u.UnstructuredContent()
	if meta, ok := content["metadata"].(map[string]interface{}); ok {
		delete(meta, "selfLink")
		delete(meta, "creationTimestamp")
	}
	delete(content, "status")
	projectWorkloadSpec(u)
	return u, nil
}

// projectedKind describes a workload kind whose spec is slimmed in the informer cache.
type projectedKind struct {
	resource string
	project  func(spec map[string]interface{}) map[string]interface{}
}

// projectedWorkloadKinds maps workload kinds to their API resource name and
// projection function. Drives both spec projection and ProjectedKindResource.
var projectedWorkloadKinds = map[string]projectedKind{
	"Deployment":  {"deployments", slimPodWorkloadSpec},
	"StatefulSet": {"statefulsets", slimPodWorkloadSpec},
	"ReplicaSet":  {"replicasets", slimPodWorkloadSpec},
	"DaemonSet":   {"daemonsets", slimPodWorkloadSpec},
	"Job":         {"jobs", slimJobSpec},
	"CronJob":     {"cronjobs", slimCronJobSpec},
	"Pod":         {"pods", slimPodSpec},
}

// ProjectedKindResource reports the API resource name for projected kinds,
// or false if the kind keeps its full spec in the cache.
func ProjectedKindResource(kind string) (resource string, projected bool) {
	pk, projected := projectedWorkloadKinds[kind]
	return pk.resource, projected
}

// projectWorkloadSpec replaces spec with a slim version containing only
// the fields the scheduler reads for placement decisions.
func projectWorkloadSpec(u *unstructured.Unstructured) {
	content := u.UnstructuredContent()
	spec, ok := content["spec"].(map[string]interface{})
	if !ok {
		return
	}
	if pk, ok := projectedWorkloadKinds[u.GetKind()]; ok {
		content["spec"] = pk.project(spec)
	}
}

// slimJobSpec returns a minimal Job spec: slimPodWorkloadSpec plus parallelism and completions.
func slimJobSpec(jobSpec map[string]interface{}) map[string]interface{} {
	slim := slimPodWorkloadSpec(jobSpec)
	for _, field := range []string{"parallelism", "completions"} {
		if v, ok := jobSpec[field]; ok {
			slim[field] = v
		}
	}
	return slim
}

// slimCronJobSpec slims the nested Job spec at spec.jobTemplate.spec;
// the outer CronJob fields (schedule, suspend, etc.) are kept as-is.
func slimCronJobSpec(spec map[string]interface{}) map[string]interface{} {
	if jobTmpl, ok := spec["jobTemplate"].(map[string]interface{}); ok {
		if jobSpec, ok := jobTmpl["spec"].(map[string]interface{}); ok {
			jobTmpl["spec"] = slimJobSpec(jobSpec)
			spec["jobTemplate"] = jobTmpl
		}
	}
	return spec
}

// slimPodWorkloadSpec returns a minimal spec for Deployment/StatefulSet/etc.
// containing only replicas and a slimmed template. The selector field is
// intentionally omitted since the scheduler doesn't need it for placement.
func slimPodWorkloadSpec(spec map[string]interface{}) map[string]interface{} {
	slim := map[string]interface{}{}
	if r, ok := spec["replicas"]; ok {
		slim["replicas"] = r
	}
	if tmpl, ok := spec["template"].(map[string]interface{}); ok {
		slimTmpl := map[string]interface{}{}
		if meta, ok := tmpl["metadata"]; ok {
			slimTmpl["metadata"] = meta
		}
		if podSpec, ok := tmpl["spec"].(map[string]interface{}); ok {
			slimTmpl["spec"] = slimPodSpec(podSpec)
		}
		slim["template"] = slimTmpl
	}
	return slim
}

// slimPodSpec returns a minimal pod spec containing only nodeSelector,
// tolerations, resourceClaims, node/pod/pod-anti affinity, and per-container resources.
func slimPodSpec(podSpec map[string]interface{}) map[string]interface{} {
	slim := map[string]interface{}{}
	for _, field := range []string{"nodeSelector", "tolerations", "resourceClaims"} {
		if v, ok := podSpec[field]; ok {
			slim[field] = v
		}
	}
	if affinity, ok := podSpec["affinity"].(map[string]interface{}); ok {
		slimAffinity := map[string]interface{}{}
		for _, field := range []string{"nodeAffinity", "podAffinity", "podAntiAffinity"} {
			if v, ok := affinity[field]; ok {
				slimAffinity[field] = v
			}
		}
		if len(slimAffinity) > 0 {
			slim["affinity"] = slimAffinity
		}
	}
	for _, containerField := range []string{"containers", "initContainers"} {
		if containers, ok := podSpec[containerField].([]interface{}); ok {
			slimContainers := make([]interface{}, 0, len(containers))
			for _, c := range containers {
				cm, ok := c.(map[string]interface{})
				if !ok {
					klog.V(4).Infof("skipping malformed %s entry in slimPodSpec", containerField)
					continue
				}
				slimC := map[string]interface{}{"name": cm["name"]}
				if r, ok := cm["resources"]; ok {
					slimC["resources"] = r
				}
				slimContainers = append(slimContainers, slimC)
			}
			slim[containerField] = slimContainers
		}
	}
	return slim
}

type dynamicInformer struct {
	informer cache.SharedIndexInformer
	gvr      schema.GroupVersionResource
}

var _ informers.GenericInformer = &dynamicInformer{}

func (d *dynamicInformer) Informer() cache.SharedIndexInformer {
	return d.informer
}

func (d *dynamicInformer) Lister() cache.GenericLister {
	return dynamiclister.NewRuntimeObjectShim(dynamiclister.New(d.informer.GetIndexer(), d.gvr))
}
