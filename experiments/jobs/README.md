# Resource-Availability Scheduling of Job via Nova

```ssh
./systest/nova/setup_e2e_test_novactl.sh
```

# The following deploys a job w/parallelism=2 using a resoure-availability policy.
# Replace job.yaml with jobnopara.yaml to deploy a job w/o any parallelism setting.
```
kubectx nova

kubectl apply -f jobpolicy.yaml
kubectl apply -f job.yaml
```
