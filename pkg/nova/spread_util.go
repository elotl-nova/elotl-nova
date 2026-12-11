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
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"encoding/json"

	"github.com/elotl-nova/elotl-nova/pkg/nova/fieldpath"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/klog/v2"
)

// applyObjectSpreadMutations applies per-cluster spread mutations in place:
// spread labels/annotations, replica/parallelism count, and fieldpath overrides.
func applyObjectSpreadMutations(u *unstructured.Unstructured, clusterName string, targetClustersReplicas map[string]int64) {
	annotations, labels := spreadAnnotationAndLabels(u) // will only insert these for kinds that support status merge
	gvk := u.GroupVersionKind()
	overrideReplicas := targetClustersReplicas[clusterName]
	switch gvk.Kind {
	case DeploymentKind, StatefulSetKind, ReplicaSetKind, NIMServiceKind:
		u.SetLabels(labels)
		u.SetAnnotations(annotations)
		if err := unstructured.SetNestedField(u.UnstructuredContent(), overrideReplicas, "spec", "replicas"); err != nil {
			klog.Errorf("cannot override replicas for %s %s", u.GetName(), err)
		}
	case JobKind:
		u.SetLabels(labels)
		u.SetAnnotations(annotations)
		if err := unstructured.SetNestedField(u.UnstructuredContent(), overrideReplicas, "spec", "parallelism"); err != nil {
			klog.Errorf("cannot override replicas for %s %s", u.GetName(), err)
		}
	case ServiceKind, NIMCacheKind:
		u.SetLabels(labels)
		u.SetAnnotations(annotations)
	}

	if overrides, ok := u.GetAnnotations()[SpreadPerClusterOverrides]; ok {
		or := make([]policyv1alpha1.Override, 0)
		err := json.Unmarshal([]byte(overrides), &or)
		if err != nil {
			klog.Error(err)
			return
		}
		setOverridesForObject(u, or, clusterName)
	}
}

// getDefaultedInt64Field reads the int64 field at spec.<fieldName> from u,
// defaulting to 1 when the field is absent (matching Kubernetes API semantics).
func getDefaultedInt64Field(u *unstructured.Unstructured, fieldName string) (int64, error) {
	v, found, err := unstructured.NestedInt64(u.UnstructuredContent(), "spec", fieldName)
	if err != nil {
		return 0, fmt.Errorf("cannot get %s for %s %w", fieldName, u.GetName(), err)
	}
	if !found {
		return 1, nil
	}
	return v, nil
}

// getParallelism returns the Job's spec.parallelism, defaulting to 1 when the
// field is absent.
func getParallelism(u *unstructured.Unstructured) (int64, error) {
	return getDefaultedInt64Field(u, "parallelism")
}

// addMissingReplicas brings the total allocation up to replicas. Leftover
// replicas lost to rounding down are handed out one at a time to the clusters
// with the largest rounding remainders (ties broken by cluster name), so they
// are spread across clusters instead of piling onto one. Any shortfall that
// rounding does not account for (e.g. percentages summing to less than 100%)
// goes to the alphabetically first cluster. It returns the clusters that
// received additional replicas.
func addMissingReplicas(
	targetClustersReplicas map[string]int64,
	remainders map[string]int64,
	allocatedReplicas int64,
	replicas int64,
) []string {
	missing := replicas - allocatedReplicas
	if missing <= 0 || len(targetClustersReplicas) == 0 {
		return nil
	}
	targetClustersKeys := slices.Sorted(maps.Keys(targetClustersReplicas))
	byRemainder := slices.Clone(targetClustersKeys)
	slices.SortStableFunc(byRemainder, func(a, b string) int {
		return cmp.Compare(remainders[b], remainders[a])
	})

	var updated []string
	for _, name := range byRemainder {
		if missing == 0 || remainders[name] == 0 {
			break
		}
		targetClustersReplicas[name]++
		missing--
		updated = append(updated, name)
	}
	if missing > 0 {
		name := targetClustersKeys[0]
		targetClustersReplicas[name] += missing
		if !slices.Contains(updated, name) {
			updated = append(updated, name)
		}
	}
	return updated
}

func trimExcessReplicas(targetClustersReplicas map[string]int64, excess int64) {
	targetClustersKeys := make([]string, 0, len(targetClustersReplicas))
	for key := range targetClustersReplicas {
		targetClustersKeys = append(targetClustersKeys, key)
	}
	sort.Strings(targetClustersKeys)
	for _, name := range targetClustersKeys {
		if excess <= 0 {
			return
		}
		trim := min(targetClustersReplicas[name], excess)
		targetClustersReplicas[name] -= trim
		excess -= trim
	}
}

func getReplicasNameCount(
	cluster string,
	replicas int64,
	rayKind string,
) (string, int64) {
	name, count, _ := getReplicasNameCountRemainder(cluster, replicas, rayKind)
	return name, count
}

// getReplicasNameCountRemainder is getReplicasNameCount that also returns the
// remainder lost when a percentage value is rounded down, in hundredths of a
// replica. Absolute values have no remainder.
func getReplicasNameCountRemainder(
	cluster string,
	replicas int64,
	rayKind string,
) (string, int64, int64) {
	name, value, found := strings.Cut(cluster, "=")
	if !found {
		klog.Warningf("Ignoring spread target %s: expected "+
			"\"<cluster>=<value>\"", cluster)
		return "", 0, 0
	}
	if IsRayMultiClusterSpreadAnnotation(value) {
		valueParts := strings.Split(value, RayMultiClusterSpreadDelimiter)
		if len(valueParts) != 2 || !strings.HasPrefix(valueParts[1], rayKind) {
			return "", 0, 0
		}
		valueInt, err := strconv.ParseInt(valueParts[0], 10, 64)
		if err != nil {
			klog.Warningf("Ignoring spread value %s for cluster %s due to conversion error: %s",
				value, name, err)
			return "", 0, 0
		}
		return name, valueInt, 0
	}
	valueInt, err := strconv.ParseInt(strings.TrimSuffix(value, "%"), 10, 64)
	if err != nil {
		klog.Warningf("Ignoring spread value %s for cluster %s due to conversion error: %s",
			value, name, err)
		return "", 0, 0
	}
	if strings.HasSuffix(value, "%") {
		return name, replicas * valueInt / 100, replicas * valueInt % 100
	}
	return name, valueInt, 0
}

func getTargetClustersReplicas(
	targetClusters []string,
	replicas int64,
	rayKind string,
) map[string]int64 {
	targetClustersReplicas := map[string]int64{}

	for _, cluster := range targetClusters {
		name, value := getReplicasNameCount(cluster, replicas, rayKind)
		if len(name) > 0 {
			targetClustersReplicas[name] = value
		}
	}

	return targetClustersReplicas
}

func getSpread(
	unstr *unstructured.Unstructured,
	eachClusterHasAssignedValue bool,
	targetClusters []string,
	spreadMode policyv1alpha1.SpreadMode,
	replicas int64,
) map[string]int64 {
	klog.V(4).Infof("Spreading replicas of %s to %d clusters", unstr.GetName(), len(targetClusters))
	targetClustersReplicas := map[string]int64{}
	// remainders holds the fraction of a replica each cluster lost to
	// rounding down, as numerators over a denominator shared by all clusters.
	remainders := map[string]int64{}

	if eachClusterHasAssignedValue {
		for _, cluster := range targetClusters {
			name, value, remainder := getReplicasNameCountRemainder(cluster, replicas, RayHeadPod)
			if len(name) > 0 {
				targetClustersReplicas[name] = value
				remainders[name] = remainder
			}
		}
	} else {

		clustersCount := int64(len(targetClusters))
		overrideReplicas := replicas / clustersCount
		remainder := replicas % clustersCount
		if spreadMode == policyv1alpha1.SpreadModeDuplicate {
			overrideReplicas = replicas
			remainder = 0
		}

		for _, cluster := range targetClusters {
			parts := strings.Split(cluster, "=")
			name := parts[0]
			targetClustersReplicas[name] = overrideReplicas
			remainders[name] = remainder
		}
	}

	allocatedReplicas := int64(0)

	for _, replicasToAllocate := range targetClustersReplicas {
		allocatedReplicas += replicasToAllocate
	}

	if allocatedReplicas < replicas {
		clustersWithAdditionalReplicas := addMissingReplicas(targetClustersReplicas, remainders, allocatedReplicas, replicas)
		if len(clustersWithAdditionalReplicas) > 0 {
			klog.Infof(
				"cannot spread replicas evenly over selected clusters: %s. %d extra replicas of %s added to clusters %s",
				targetClusters,
				replicas-allocatedReplicas,
				unstr.GetName(),
				clustersWithAdditionalReplicas,
			)
		}
	} else if allocatedReplicas > replicas && spreadMode == policyv1alpha1.SpreadModeDivide {
		trimExcessReplicas(targetClustersReplicas, allocatedReplicas-replicas)
	}

	return targetClustersReplicas
}

// getReplicas returns the workload's spec.replicas, defaulting to 1 when the
// field is absent.
func getReplicas(u *unstructured.Unstructured) (int64, error) {
	return getDefaultedInt64Field(u, "replicas")
}

// spreadAnnotationAndLabels returns clones of the object's annotations and labels
// with spread-specific keys added.
func spreadAnnotationAndLabels(u *unstructured.Unstructured) (annotations map[string]string, labels map[string]string) {
	extraAnnotations := map[string]string{
		MergeStatusTrialAnnotation: u.GetName(),
	}
	extraLabels := map[string]string{
		SpreadProductLabel: "true",
	}
	// Clone to avoid mutating the informer cache.
	annotations = maps.Clone(u.GetAnnotations())
	labels = maps.Clone(u.GetLabels())

	if annotations == nil {
		annotations = extraAnnotations
	} else {
		for k, v := range extraAnnotations {
			annotations[k] = v
		}
	}
	if labels == nil {
		labels = extraLabels
	} else {
		for k, v := range extraLabels {
			labels[k] = v
		}
	}
	return annotations, labels
}

func spreadConstraintsToAnnotation(clusterList *v1alpha1.ClusterList, spreadConstraints *policyv1alpha1.SpreadConstraints) (string, string) {
	klog.V(4).Infof("spreadConstraints to Annotation called")
	if len(spreadConstraints.PercentageSplit) == 0 {
		klog.V(4).Infof("percentageSplit len is 0 and spread mode is %s", spreadConstraints.SpreadMode)
		clustersNames := make(map[string]v1alpha1.Cluster, len(clusterList.Items))
		targetClustersList := make([]string, len(clusterList.Items))
		for i, cluster := range clusterList.Items {
			clustersNames[cluster.GetName()] = cluster
			targetClustersList[i] = cluster.GetName()
		}
		targetClusters := strings.Join(targetClustersList, ",")
		targetClusters += fmt.Sprintf("::%s", spreadConstraints.SpreadMode)
		overrideAnnotation := ""
		spreadConstraintsCopy := spreadConstraints.DeepCopy()
		if spreadConstraintsCopy != nil {
			overrideAnnotation = spreadOverridesToAnnotation(spreadConstraintsCopy, clustersNames)
		}
		klog.V(4).Infof("return annotation %s and %s", targetClusters, overrideAnnotation)
		return targetClusters, overrideAnnotation

	}

	buckets := make(map[string]v1alpha1.Cluster, len(clusterList.Items))
	for _, cluster := range clusterList.Items {
		if val, ok := cluster.GetLabels()[spreadConstraints.TopologyKey]; ok {
			if _, ok := buckets[val]; ok {
				// Note: for topologyKey w/percentageSplit, the first cluster found for
				// the topology value takes that group's share, as documented in the API.
				// Could consider spreading the group's share across the clusters in the
				// bucket if a relevant use case arises; this would be an API change.
				continue
			} else {
				buckets[val] = cluster
			}
		}
	}
	var annotation string
	klog.V(4).Infof("got buckets: %v", buckets)
	for _, cfg := range spreadConstraints.PercentageSplit {
		if cluster, ok := buckets[cfg.TopologyValue]; ok {
			annotation += fmt.Sprintf("%s=%d%%,", cluster.GetName(), cfg.Percentage)

		}
	}
	var overrideAnnotation string
	if spreadConstraints.OverridesDefined() {

		spreadConstraintsCopy := spreadConstraints.DeepCopy()
		if spreadConstraintsCopy != nil {
			overrideAnnotation = spreadOverridesToAnnotation(spreadConstraintsCopy, buckets)
			klog.V(4).Infof("overrides defined, got override annotation: %s", overrideAnnotation)
		}
	}

	annotation = strings.TrimSuffix(annotation, ",")
	annotation += fmt.Sprintf("::%s", spreadConstraints.SpreadMode)
	return annotation, overrideAnnotation
}

func spreadOverridesToAnnotation(spreadConstraints *policyv1alpha1.SpreadConstraints, buckets map[string]v1alpha1.Cluster) string {
	for _, override := range spreadConstraints.Overrides {
		if cluster, ok := buckets[override.TopologyValue]; ok {
			override.TopologyValue = cluster.GetName()
		}
	}
	var output []byte
	output, err := json.Marshal(spreadConstraints.Overrides)
	if err != nil {
		klog.Error(err)
		return ""
	}
	return string(output)
}

func removePerClusterValuesFromAnnotation(annotation string) string {
	annotationParts := strings.Split(annotation, "::")
	annotation = annotationParts[0]
	clusters := strings.Split(annotation, ",")
	clusterNames := make([]string, len(clusters))
	for i, cluster := range clusters {
		clusterNames[i] = getTargetClusterNameFromAnnotation(cluster)
	}
	return strings.Join(clusterNames, ",")

}

func getTargetClusterNameFromAnnotation(annotation string) string {
	annotationParts := strings.Split(annotation, "::")
	annotation = annotationParts[0]
	if !strings.Contains(annotation, "=") {
		return annotation
	}
	return annotation[:strings.Index(annotation, "=")] //nolint:gocritic

}

func spreadConstraintsOrClusterSelectorChanged(old *policyv1alpha1.SchedulePolicy, new *policyv1alpha1.SchedulePolicy) bool {

	klog.V(4).Infof("checking if ClusterSelector changed...")
	if !labelSelectorEqual(old.Spec.ClusterSelector, new.Spec.ClusterSelector) {
		return true
	}

	klog.V(4).Infof("checking if OrderedClusterSelector changed...")
	if !labelSelectorEqual(old.Spec.OrderedClusterSelector, new.Spec.OrderedClusterSelector) {
		return true
	}

	klog.V(4).Infof("checking if spreadConstraints changed...")
	if !old.SpreadEnabled() || !new.SpreadEnabled() {
		// do nothing
		return false
	}
	oldSpreadConstraints := old.Spec.SpreadConstraints
	newSpreadConstraints := new.Spec.SpreadConstraints
	if oldSpreadConstraints.TopologyKey != newSpreadConstraints.TopologyKey {
		return true
	}

	if len(oldSpreadConstraints.Overrides) != len(newSpreadConstraints.Overrides) {
		return true
	}

	// Deep-copy before sorting: these structs alias the shared policy informer
	// cache, and sorting the slices in place would corrupt the cache.
	oldSpreadConstraintsCopy := oldSpreadConstraints.DeepCopy()
	newSpreadConstraintsCopy := newSpreadConstraints.DeepCopy()
	sort.SliceStable(oldSpreadConstraintsCopy.PercentageSplit, func(i, j int) bool {
		return oldSpreadConstraintsCopy.PercentageSplit[i].TopologyValue > oldSpreadConstraintsCopy.PercentageSplit[j].TopologyValue
	})
	sort.SliceStable(newSpreadConstraintsCopy.PercentageSplit, func(i, j int) bool {
		return newSpreadConstraintsCopy.PercentageSplit[i].TopologyValue > newSpreadConstraintsCopy.PercentageSplit[j].TopologyValue
	})
	return !reflect.DeepEqual(oldSpreadConstraintsCopy, newSpreadConstraintsCopy)
}

func labelSelectorEqual(a, b metav1.LabelSelector) bool {
	if !maps.Equal(a.MatchLabels, b.MatchLabels) {
		return false
	}
	if len(a.MatchExpressions) != len(b.MatchExpressions) {
		return false
	}
	// Sort copies so that semantically equal selectors with differently-ordered
	// expressions are not falsely detected as changed.
	aExprs := slices.Clone(a.MatchExpressions)
	bExprs := slices.Clone(b.MatchExpressions)
	cmpExpr := func(x, y metav1.LabelSelectorRequirement) int {
		return strings.Compare(x.Key, y.Key)
	}
	slices.SortFunc(aExprs, cmpExpr)
	slices.SortFunc(bExprs, cmpExpr)
	for i := range aExprs {
		ae, be := aExprs[i], bExprs[i]
		aVals := slices.Sorted(slices.Values(ae.Values))
		bVals := slices.Sorted(slices.Values(be.Values))
		if ae.Key != be.Key || ae.Operator != be.Operator || !slices.Equal(aVals, bVals) {
			return false
		}
	}
	return true
}

func setOverridesForObject(u *unstructured.Unstructured, overrides []policyv1alpha1.Override, targetCluster string) {
	p, err := fieldpath.PaveObject(u)
	if err != nil {
		klog.Error(err)
		return
	}

	or := getOverrideForUnstr(u, overrides, targetCluster)
	if or == nil {
		return
	}
	for _, override := range or.Override {
		err := p.SetValue(override.FieldPath, override.Value.StaticValue)
		if err != nil {
			klog.Error(err)
		}
	}
}

func overrideForUnstr(u *unstructured.Unstructured, or policyv1alpha1.OverrideResource) bool {
	if u.GetAPIVersion() != or.APIVersion {
		return false
	}
	if u.GroupVersionKind().Kind != or.Kind {
		return false
	}
	if u.GetNamespace() != or.Namespace {
		return false
	}
	if u.GetName() != or.Name {
		return false
	}
	return true
}

func getOverrideForUnstr(u *unstructured.Unstructured, overrides []policyv1alpha1.Override, targetCluster string) *policyv1alpha1.OverrideResource {
	for _, o := range overrides {
		klog.V(4).Infof("u: %s targetCluster: %s o.TopologyValue: %s", u.GetName(), targetCluster, o.TopologyValue)
		if o.TopologyValue == targetCluster {
			for _, rs := range o.Resources {
				if overrideForUnstr(u, rs) {
					klog.V(4).Infof("found override %v for unstr: %s", rs, u.GetName())
					return &rs
				} else {
					klog.V(4).Infof("override %v is not for unstr %s", rs, u.GetName())
				}
			}
		}
	}
	return nil
}

const RayMultiClusterSpreadDelimiter = "@"

func IsRayMultiClusterSpreadAnnotation(spreadOntoValue string) bool {
	return strings.Contains(spreadOntoValue, RayMultiClusterSpreadDelimiter)
}

func IsMultiClusterSpreadAnnotation(spreadOntoValue string) bool {
	return strings.Contains(spreadOntoValue, "=") && !strings.Contains(spreadOntoValue, "%")
}

func isSimpleSpreadDuplicate(spreadOntoValue string) bool {
	mode, clustersAssignedValues, _, rayMultiClusterSpread := parseSpreadOntoAnnotation(spreadOntoValue)
	return mode == policyv1alpha1.SpreadModeDuplicate && !clustersAssignedValues && !rayMultiClusterSpread
}

func parseSpreadOntoAnnotation(
	spreadTargetClusters string,
) (
	mode policyv1alpha1.SpreadMode,
	eachClusterHasAssignedValue bool,
	targetClustersWithAnyValues []string,
	rayWithMultiClusterSpread bool,
) {
	annotationParts := strings.Split(spreadTargetClusters, "::")
	mode = policyv1alpha1.SpreadModeDuplicate // this is default
	if len(annotationParts) == 2 {
		mode = policyv1alpha1.SpreadMode(annotationParts[1])
	}

	targetClustersWithAnyValues = strings.Split(annotationParts[0], ",")
	eachClusterHasAssignedValue = len(targetClustersWithAnyValues) == strings.Count(spreadTargetClusters, "=")
	rayWithMultiClusterSpread = IsRayMultiClusterSpreadAnnotation(spreadTargetClusters)

	return mode, eachClusterHasAssignedValue, targetClustersWithAnyValues, rayWithMultiClusterSpread
}
