---
title: kubectl nova status
description: kubectl nova status command documentation
---
## kubectl-nova status

Check status of Nova Control Plane installation

### Synopsis

kubectl nova status runs a set of checks against two clusters: a cluster that hosts Nova Control Plane, and the Nova Control Plane itself.

```
kubectl-nova status hosting-cluster-context=hosting-cluster-context hosting-cluster-nova-namespace=control-plane-components-namespace [flags]
```

### Examples

```

If everything works properly, but you haven't defined any SchedulePolicies yet, you will see following output:

$ kubectl nova --context=nova --hosting-cluster-context=kind-cp --hosting-cluster-nova-namespace=elotl status  

Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... Running √
* ETCD status... Running √
* Nova scheduler status... Running √
Nova Control Plane is healthy √

Checking presence of Nova Custom Resource Definitions

* Cluster CRD presence... installed √
        * Cluster wlc-1 connected and ready √
        * Cluster wlc-2 connected and ready √
* SchedulePolicy CRD presence... installed √
        * 0 SchedulePolicies defined ‼
                please create at least one SchedulePolicy, otherwise Nova does not know where to run your workloads. SchedulePolicy spec: https://docs.elotl.co/nova/intro
* ScheduleGroup CRD presence... installed √
All Nova Custom Resource Definitions installed √



If Nova Control Plane cannot be found in given --hosting-cluster-context / --hosting-cluster-nova-namespace you will see following output:

$ kubectl nova --context=nova --hosting-cluster-context=nova--hosting-cluster-nova-namespace=elotl status

Checking status of Nova Control Plane Components

* API Server status... not ready ×
* Kube-controller-manager status... not ready ×
* ETCD status... not ready ×
* Nova scheduler status... not ready ×
* API Server not running : (deployment not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)
* kube-controller-manager not running : (deployment not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)
* etcd not running : (statefulset not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)
* nova-scheduler not running : (deployment not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)
```

### Options

```
      --context string                          Nova context (default "nova")
  -h, --help                                    help for status
      --hosting-cluster-context string          Nova hosting cluster context
      --hosting-cluster-nova-namespace string   Nova installation namespace in hosting cluster context
```

### Options inherited from parent commands

```
      --add_dir_header                      If true, adds the file directory to the header of the log messages
      --alsologtostderr                     log to standard error as well as files (no effect when -logtostderr=true)
      --alsologtostderrthreshold severity   logs at or above this threshold go to stderr when -alsologtostderr=true (no effect when -logtostderr=true)
      --kubeconfig string                   Paths to a kubeconfig. Only required if out-of-cluster.
      --legacy_stderr_threshold_behavior    If true, stderrthreshold is ignored when logtostderr=true (legacy behavior). If false, stderrthreshold is honored even when logtostderr=true (default true)
      --log_backtrace_at traceLocation      when logging hits line file:N, emit a stack trace (default :0)
      --log_dir string                      If non-empty, write log files in this directory (no effect when -logtostderr=true)
      --log_file string                     If non-empty, use this log file (no effect when -logtostderr=true)
      --log_file_max_size uint              Defines the maximum size a log file can grow to (no effect when -logtostderr=true). Unit is megabytes. If the value is 0, the maximum file size is unlimited. (default 1800)
      --logtostderr                         log to standard error instead of files (default true)
      --one_output                          If true, only write logs to their native severity level (vs also writing to each lower severity level; no effect when -logtostderr=true)
      --skip_headers                        If true, avoid header prefixes in the log messages
      --skip_log_headers                    If true, avoid headers when opening log files (no effect when -logtostderr=true)
      --stderrthreshold severity            logs at or above this threshold go to stderr when writing to files and stderr (no effect when -logtostderr=true or -alsologtostderr=true unless -legacy_stderr_threshold_behavior=false) (default 2)
  -v, --v Level                             number for the log level verbosity
      --vmodule moduleSpec                  comma-separated list of pattern=N settings for file-filtered logging
```

### SEE ALSO

* [kubectl-nova](./kubectl-nova.md)	 - kubectl nova is a tool for installing Nova Control Plane, connecting workload clusters to Nova Control Plane, troubleshooting existing installation etc.

###### Auto generated by spf13/cobra on 13-Dec-2026
