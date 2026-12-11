# Nova stress tests

This is a basic stress test for Nova: it will create a bunch of k8s configmaps, secrets, deployments & services and check whether they are running properly.

This test uses [kube-burner](https://cloud-bulldozer.github.io/kube-burner/latest/), and it is a modified version of [kube-burner-api-intensive example](https://github.com/cloud-bulldozer/kube-burner/tree/master/examples/workloads/api-intensive).

How I ran these tests:
1. Created a regional cluster in GKE with at least 3 nodes (1 per zone).
2. Deployed Nova control plane in a highly available configuration.
3. Created two zonal clusters in GKE and connected them to Nova Control Plane.
4. Installed kube-burner CLI
5. Created `kube-burner-match-ns` schedule policy for spreading `api-intensive-*` namespaces across all clusters: `kubectl --context=nova create -f ns-policy.yaml`
6. Created `kube-burner-match-workloads` schedule policy for scheduling workloads from `api-intensive-*` namespaces to one of the available clusters: `kubectl --context=nova create -f policy.yaml`
7. Run `KUBECONFIG=<path-to-nova-kubeconfig> kube-burner init -c api-intensive.yml`

Successful run will show similar output:
```shell
time="2023-11-23 15:39:37" level=info msg="🔥 Starting kube-burner (1.7.12@f0b89ccdbeb2a7d65512f5970d5a25a82ec386b2) with UUID 009d7902-e378-4cfd-8865-2c2639d61a5c" file="job.go:95"
time="2023-11-23 15:39:37" level=info msg="Job api-intensive: 100 iterations with 1 Deployment replicas" file="create.go:96"
time="2023-11-23 15:39:37" level=info msg="Job api-intensive: 100 iterations with 1 ConfigMap replicas" file="create.go:96"
time="2023-11-23 15:39:37" level=info msg="Job api-intensive: 100 iterations with 1 Secret replicas" file="create.go:96"
time="2023-11-23 15:39:37" level=info msg="Job api-intensive: 100 iterations with 1 Service replicas" file="create.go:96"
time="2023-11-23 15:39:37" level=info msg="QPS: 4" file="job.go:106"
time="2023-11-23 15:39:37" level=info msg="Burst: 4" file="job.go:107"
time="2023-11-23 15:39:37" level=info msg="Pre-load: images from job api-intensive" file="pre_load.go:45"
time="2023-11-23 15:39:37" level=info msg="Pre-load: Creating DaemonSet using images [registry.k8s.io/pause:3.1] in namespace preload-kube-burner" file="pre_load.go:152"
time="2023-11-23 15:39:37" level=info msg="Pre-load: Sleeping for 1m0s" file="pre_load.go:58"
time="2023-11-23 15:40:37" level=info msg="Pre-load: Deleting namespace preload-kube-burner" file="pre_load.go:60"
time="2023-11-23 15:40:37" level=info msg="Deleting namespaces with label kube-burner-preload=true" file="namespaces.go:64"
time="2023-11-23 15:40:37" level=info msg="Waiting for namespaces to be definitely deleted" file="namespaces.go:147"
time="2023-11-23 15:40:43" level=info msg="Triggering job: api-intensive" file="job.go:125"
time="2023-11-23 15:40:43" level=info msg="Deleting non-namespace resources specific to this benchmark" file="namespaces.go:110"
time="2023-11-23 15:40:43" level=info msg="Running job api-intensive" file="create.go:112"
time="2023-11-23 15:40:52" level=info msg="10/100 iterations completed" file="create.go:130"
time="2023-11-23 15:41:02" level=info msg="20/100 iterations completed" file="create.go:130"
time="2023-11-23 15:41:12" level=info msg="30/100 iterations completed" file="create.go:130"
time="2023-11-23 15:41:22" level=info msg="40/100 iterations completed" file="create.go:130"
time="2023-11-23 15:41:32" level=info msg="50/100 iterations completed" file="create.go:130"
time="2023-11-23 15:41:42" level=info msg="60/100 iterations completed" file="create.go:130"
time="2023-11-23 15:41:52" level=info msg="70/100 iterations completed" file="create.go:130"
time="2023-11-23 15:42:02" level=info msg="80/100 iterations completed" file="create.go:130"
time="2023-11-23 15:42:12" level=info msg="90/100 iterations completed" file="create.go:130"
time="2023-11-23 15:42:22" level=info msg="Waiting up to 4h0m0s for actions to be completed" file="create.go:164"
time="2023-11-23 15:43:08" level=info msg="Actions in namespace api-intensive-0 completed" file="waiters.go:76"
time="2023-11-23 15:43:09" level=info msg="Actions in namespace api-intensive-6 completed" file="waiters.go:76"
time="2023-11-23 15:43:09" level=info msg="Actions in namespace api-intensive-8 completed" file="waiters.go:76"
time="2023-11-23 15:43:10" level=info msg="Actions in namespace api-intensive-1 completed" file="waiters.go:76"
time="2023-11-23 15:43:11" level=info msg="Actions in namespace api-intensive-3 completed" file="waiters.go:76"
time="2023-11-23 15:43:11" level=info msg="Actions in namespace api-intensive-5 completed" file="waiters.go:76"
time="2023-11-23 15:43:12" level=info msg="Actions in namespace api-intensive-2 completed" file="waiters.go:76"
time="2023-11-23 15:43:13" level=info msg="Actions in namespace api-intensive-4 completed" file="waiters.go:76"
time="2023-11-23 15:43:14" level=info msg="Actions in namespace api-intensive-7 completed" file="waiters.go:76"
time="2023-11-23 15:43:14" level=info msg="Actions in namespace api-intensive-9 completed" file="waiters.go:76"
time="2023-11-23 15:43:32" level=info msg="Actions in namespace api-intensive-13 completed" file="waiters.go:76"
time="2023-11-23 15:44:26" level=info msg="Actions in namespace api-intensive-15 completed" file="waiters.go:76"
time="2023-11-23 15:44:26" level=info msg="Actions in namespace api-intensive-11 completed" file="waiters.go:76"
time="2023-11-23 15:44:29" level=info msg="Actions in namespace api-intensive-17 completed" file="waiters.go:76"
time="2023-11-23 15:44:29" level=info msg="Actions in namespace api-intensive-21 completed" file="waiters.go:76"
time="2023-11-23 15:44:29" level=info msg="Actions in namespace api-intensive-12 completed" file="waiters.go:76"
time="2023-11-23 15:44:30" level=info msg="Actions in namespace api-intensive-22 completed" file="waiters.go:76"
time="2023-11-23 15:44:30" level=info msg="Actions in namespace api-intensive-23 completed" file="waiters.go:76"
time="2023-11-23 15:44:30" level=info msg="Actions in namespace api-intensive-24 completed" file="waiters.go:76"
time="2023-11-23 15:44:31" level=info msg="Actions in namespace api-intensive-25 completed" file="waiters.go:76"
time="2023-11-23 15:44:31" level=info msg="Actions in namespace api-intensive-26 completed" file="waiters.go:76"
time="2023-11-23 15:44:32" level=info msg="Actions in namespace api-intensive-16 completed" file="waiters.go:76"
time="2023-11-23 15:44:32" level=info msg="Actions in namespace api-intensive-27 completed" file="waiters.go:76"
time="2023-11-23 15:44:34" level=info msg="Actions in namespace api-intensive-28 completed" file="waiters.go:76"
time="2023-11-23 15:44:34" level=info msg="Actions in namespace api-intensive-29 completed" file="waiters.go:76"
time="2023-11-23 15:44:34" level=info msg="Actions in namespace api-intensive-31 completed" file="waiters.go:76"
time="2023-11-23 15:44:35" level=info msg="Actions in namespace api-intensive-32 completed" file="waiters.go:76"
time="2023-11-23 15:44:35" level=info msg="Actions in namespace api-intensive-10 completed" file="waiters.go:76"
time="2023-11-23 15:44:35" level=info msg="Actions in namespace api-intensive-33 completed" file="waiters.go:76"
time="2023-11-23 15:44:35" level=info msg="Actions in namespace api-intensive-34 completed" file="waiters.go:76"
time="2023-11-23 15:44:36" level=info msg="Actions in namespace api-intensive-35 completed" file="waiters.go:76"
time="2023-11-23 15:44:36" level=info msg="Actions in namespace api-intensive-36 completed" file="waiters.go:76"
time="2023-11-23 15:44:36" level=info msg="Actions in namespace api-intensive-30 completed" file="waiters.go:76"
time="2023-11-23 15:44:36" level=info msg="Actions in namespace api-intensive-37 completed" file="waiters.go:76"
time="2023-11-23 15:44:37" level=info msg="Actions in namespace api-intensive-38 completed" file="waiters.go:76"
time="2023-11-23 15:44:37" level=info msg="Actions in namespace api-intensive-39 completed" file="waiters.go:76"
time="2023-11-23 15:44:37" level=info msg="Actions in namespace api-intensive-40 completed" file="waiters.go:76"
time="2023-11-23 15:44:37" level=info msg="Actions in namespace api-intensive-41 completed" file="waiters.go:76"
time="2023-11-23 15:44:38" level=info msg="Actions in namespace api-intensive-42 completed" file="waiters.go:76"
time="2023-11-23 15:44:38" level=info msg="Actions in namespace api-intensive-43 completed" file="waiters.go:76"
time="2023-11-23 15:44:38" level=info msg="Actions in namespace api-intensive-44 completed" file="waiters.go:76"
time="2023-11-23 15:44:38" level=info msg="Actions in namespace api-intensive-45 completed" file="waiters.go:76"
time="2023-11-23 15:44:39" level=info msg="Actions in namespace api-intensive-46 completed" file="waiters.go:76"
time="2023-11-23 15:44:39" level=info msg="Actions in namespace api-intensive-47 completed" file="waiters.go:76"
time="2023-11-23 15:44:39" level=info msg="Actions in namespace api-intensive-48 completed" file="waiters.go:76"
time="2023-11-23 15:44:39" level=info msg="Actions in namespace api-intensive-49 completed" file="waiters.go:76"
time="2023-11-23 15:44:40" level=info msg="Actions in namespace api-intensive-50 completed" file="waiters.go:76"
time="2023-11-23 15:44:40" level=info msg="Actions in namespace api-intensive-51 completed" file="waiters.go:76"
time="2023-11-23 15:44:40" level=info msg="Actions in namespace api-intensive-14 completed" file="waiters.go:76"
time="2023-11-23 15:44:40" level=info msg="Actions in namespace api-intensive-52 completed" file="waiters.go:76"
time="2023-11-23 15:44:40" level=info msg="Actions in namespace api-intensive-53 completed" file="waiters.go:76"
time="2023-11-23 15:44:41" level=info msg="Actions in namespace api-intensive-54 completed" file="waiters.go:76"
time="2023-11-23 15:44:41" level=info msg="Actions in namespace api-intensive-55 completed" file="waiters.go:76"
time="2023-11-23 15:44:41" level=info msg="Actions in namespace api-intensive-18 completed" file="waiters.go:76"
time="2023-11-23 15:44:41" level=info msg="Actions in namespace api-intensive-19 completed" file="waiters.go:76"
time="2023-11-23 15:44:41" level=info msg="Actions in namespace api-intensive-56 completed" file="waiters.go:76"
time="2023-11-23 15:44:41" level=info msg="Actions in namespace api-intensive-58 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-59 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-60 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-61 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-62 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-20 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-63 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-64 completed" file="waiters.go:76"
time="2023-11-23 15:44:42" level=info msg="Actions in namespace api-intensive-65 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-66 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-67 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-68 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-69 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-70 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-57 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-71 completed" file="waiters.go:76"
time="2023-11-23 15:44:43" level=info msg="Actions in namespace api-intensive-72 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-73 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-74 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-75 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-76 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-77 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-78 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-79 completed" file="waiters.go:76"
time="2023-11-23 15:44:44" level=info msg="Actions in namespace api-intensive-80 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-81 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-82 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-83 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-84 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-85 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-86 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-87 completed" file="waiters.go:76"
time="2023-11-23 15:44:45" level=info msg="Actions in namespace api-intensive-88 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-89 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-90 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-91 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-92 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-93 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-94 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-95 completed" file="waiters.go:76"
time="2023-11-23 15:44:46" level=info msg="Actions in namespace api-intensive-96 completed" file="waiters.go:76"
time="2023-11-23 15:44:47" level=info msg="Actions in namespace api-intensive-97 completed" file="waiters.go:76"
time="2023-11-23 15:44:47" level=info msg="Actions in namespace api-intensive-98 completed" file="waiters.go:76"
time="2023-11-23 15:44:47" level=info msg="Actions in namespace api-intensive-99 completed" file="waiters.go:76"
time="2023-11-23 15:44:47" level=info msg="Verifying created objects" file="utils.go:86"
time="2023-11-23 15:44:47" level=info msg="deployments found: 100 Expected: 100" file="utils.go:119"
time="2023-11-23 15:44:47" level=info msg="configmaps found: 100 Expected: 100" file="utils.go:119"
time="2023-11-23 15:44:47" level=info msg="secrets found: 100 Expected: 100" file="utils.go:119"
time="2023-11-23 15:44:47" level=info msg="services found: 100 Expected: 100" file="utils.go:119"
time="2023-11-23 15:44:47" level=info msg="Job api-intensive took 4m4s" file="job.go:175"
time="2023-11-23 15:44:47" level=info msg="QPS: 2" file="job.go:106"
time="2023-11-23 15:44:47" level=info msg="Burst: 2" file="job.go:107"
time="2023-11-23 15:44:47" level=info msg="Triggering job: api-intensive-remove" file="job.go:125"
time="2023-11-23 15:44:47" level=info msg="Found 100 deployments with selector kube-burner-job=api-intensive, removing them" file="delete.go:79"
I1123 15:44:51.954123 1094381 request.go:696] Waited for 1.421521752s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/apis/apps/v1/namespaces/api-intensive-26/deployments/api-intensive-1?timeout=15s
I1123 15:45:01.955091 1094381 request.go:696] Waited for 2.929266915s due to client-side throttling, not priority and fairness, request: GET:https://172.18.255.200/apis/apps/v1/deployments?labelSelector=kube-burner-job%3Dapi-intensive&timeout=15s
I1123 15:45:12.455014 1094381 request.go:696] Waited for 4.423095188s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/apis/apps/v1/namespaces/api-intensive-38/deployments/api-intensive-1?timeout=15s
I1123 15:45:22.954872 1094381 request.go:696] Waited for 5.422608153s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/apis/apps/v1/namespaces/api-intensive-75/deployments/api-intensive-1?timeout=15s
I1123 15:45:33.455016 1094381 request.go:696] Waited for 6.422681532s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/apis/apps/v1/namespaces/api-intensive-9/deployments/api-intensive-1?timeout=15s
I1123 15:45:43.954711 1094381 request.go:696] Waited for 6.99049496s due to client-side throttling, not priority and fairness, request: GET:https://172.18.255.200/apis/apps/v1/deployments?labelSelector=kube-burner-job%3Dapi-intensive&timeout=15s
time="2023-11-23 15:45:43" level=info msg="Job api-intensive-remove took 57s" file="job.go:175"
time="2023-11-23 15:45:43" level=info msg="QPS: 2" file="job.go:106"
time="2023-11-23 15:45:43" level=info msg="Burst: 2" file="job.go:107"
time="2023-11-23 15:45:43" level=info msg="Triggering job: remove-services" file="job.go:125"
time="2023-11-23 15:45:43" level=info msg="Found 100 services with selector kube-burner-job=api-intensive, removing them" file="delete.go:79"
I1123 15:45:53.958311 1094381 request.go:696] Waited for 2.480155279s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-19/services/service-1?timeout=15s
I1123 15:46:04.458681 1094381 request.go:696] Waited for 3.980392954s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-44/services/service-1?timeout=15s
I1123 15:46:14.958810 1094381 request.go:696] Waited for 4.981016555s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-74/services/service-1?timeout=15s
I1123 15:46:25.458136 1094381 request.go:696] Waited for 5.980448201s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-70/services/service-1?timeout=15s
I1123 15:46:35.458784 1094381 request.go:696] Waited for 6.980852264s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-86/services/service-1?timeout=15s
time="2023-11-23 15:46:40" level=info msg="Job remove-services took 57s" file="job.go:175"
time="2023-11-23 15:46:40" level=info msg="QPS: 2" file="job.go:106"
time="2023-11-23 15:46:40" level=info msg="Burst: 2" file="job.go:107"
time="2023-11-23 15:46:40" level=info msg="Triggering job: remove-configmaps-secrets" file="job.go:125"
time="2023-11-23 15:46:40" level=info msg="Found 100 configmaps with selector kube-burner-job=api-intensive, removing them" file="delete.go:79"
I1123 15:46:45.462735 1094381 request.go:696] Waited for 1.480481023s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-19/configmaps/configmap-1?timeout=15s
I1123 15:46:55.962003 1094381 request.go:696] Waited for 2.979717719s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-27/configmaps/configmap-1?timeout=15s
I1123 15:47:06.462525 1094381 request.go:696] Waited for 4.480111583s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-84/configmaps/configmap-1?timeout=15s
I1123 15:47:16.462622 1094381 request.go:696] Waited for 5.480414276s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-74/configmaps/configmap-1?timeout=15s
I1123 15:47:26.462697 1094381 request.go:696] Waited for 6.480388944s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-62/configmaps/configmap-1?timeout=15s
I1123 15:47:36.962034 1094381 request.go:696] Waited for 4.491662742s due to client-side throttling, not priority and fairness, request: GET:https://172.18.255.200/api/v1/configmaps?labelSelector=kube-burner-job%3Dapi-intensive&timeout=15s
time="2023-11-23 15:47:37" level=info msg="Found 100 secrets with selector kube-burner-job=api-intensive, removing them" file="delete.go:79"
I1123 15:47:46.962944 1094381 request.go:696] Waited for 2.488448485s due to client-side throttling, not priority and fairness, request: GET:https://172.18.255.200/api/v1/secrets?labelSelector=kube-burner-job%3Dapi-intensive&timeout=15s
I1123 15:47:57.462160 1094381 request.go:696] Waited for 3.982846952s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-32/secrets/secret-1?timeout=15s
I1123 15:48:07.462888 1094381 request.go:696] Waited for 4.992189467s due to client-side throttling, not priority and fairness, request: GET:https://172.18.255.200/api/v1/secrets?labelSelector=kube-burner-job%3Dapi-intensive&timeout=15s
I1123 15:48:17.962058 1094381 request.go:696] Waited for 5.982912762s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-56/secrets/secret-1?timeout=15s
I1123 15:48:27.962747 1094381 request.go:696] Waited for 6.983498395s due to client-side throttling, not priority and fairness, request: DELETE:https://172.18.255.200/api/v1/namespaces/api-intensive-58/secrets/secret-1?timeout=15s
time="2023-11-23 15:48:34" level=info msg="Job remove-configmaps-secrets took 1m54s" file="job.go:175"
time="2023-11-23 15:48:34" level=info msg="Finished execution with UUID: 009d7902-e378-4cfd-8865-2c2639d61a5c" file="job.go:247"
time="2023-11-23 15:48:34" level=info msg="👋 Exiting kube-burner 009d7902-e378-4cfd-8865-2c2639d61a5c" file="kube-burner.go:98"
```

You can check prometheus metric endpoints in the scheduler and agents after the test execution, as well as scheduler & agents logs.


*** During the test, go to the GKE console and kill one of the nodes, if tests are completed successfully regardless of node failure (and failure of one of the replicas), it means that Nova HA mode works as expected ***
