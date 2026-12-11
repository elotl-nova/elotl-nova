# VMware Fusion ARM64 Ubuntu VM Setup Script

## Prerequisites
```ssh
cd Downlods
wget https://cdimage.ubuntu.com/releases/22.04/release/ubuntu-22.04.5-live-server-arm64.iso
```

## Run VMs setup script
```ssh
./vmware_setup.sh
```
Once done finish up the installation by clicking through ubuntu installation on each VM.
Name first vm1, second vm2 and create the same user account (with a password of your choice) on both VMs.

## Use IP ov VM
Make sure to use below actual IPs of Your VMs.

## Generate SSH keys
```ssh
VM_USER=<user> VM_PASSWORD=<password> ./experiments/k0s/vmware/vm_manager.sh setup-ssh
```

If `ssh-copy-id` fails with `WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!` (common after recreating a VM
that reuses an IP), remove the stale host key and re-run the command:
```ssh
ssh-keygen -R <VM1_IP>
```

## Setup passwordless sudo
```ssh
# SSH into VM1
ssh <user>@<VM1_IP>

# Once logged in, run:
echo "$USER ALL=(ALL) NOPASSWD:ALL" | sudo tee /etc/sudoers.d/$USER
sudo chmod 440 /etc/sudoers.d/$USER
exit

ssh <user>@<VM1_IP> "echo 'Connected without password!'"

# if still requires password trythis
cat ~/.ssh/id_rsa.pub | ssh <user>@<VM1_IP> "cat > ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys"

# Repeat for VM2
ssh <user>@<VM2_IP>
echo "$USER ALL=(ALL) NOPASSWD:ALL" | sudo tee /etc/sudoers.d/$USER
sudo chmod 440 /etc/sudoers.d/$USER
exit

ssh <user>@<VM2_IP> "echo 'Connected without password!'"

# if still requires password trythis
cat ~/.ssh/id_rsa.pub | ssh <user>@<VM2_IP> "cat > ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys"
```

### Install hosting cluster using kubeadm
Use 1st VM as a hosting cluster, use it's IP and name in the command below.
```sh
VM_USER=<user> VM_PASSWORD=<password> ./experiments/k8s+k0s/vmware/vm_manager.sh install-kubeadm-single <VM1_IP> ubuntu-vm1 k0s-vm1
```

```sh
KUBECONFIG=~/.kube/k0s-vm1-config kubectl get nodes
```

## Install k0s cluster on 2nd VM only
```ssh
# Install two separate clusters (one on each VM)
VM_USER=<user> VM_PASSWORD=<password> ./experiments/k0s/vmware/vm_manager.sh install-k0s
```

```sh
KUBECONFIG=~/.kube/k0s-vm2-config kubectl get nodes
```

## Untain nodes
Fix on both VMs/clusters common issue with single-node k0s clusters where the controller node has taints that prevent workload pods from running:
```ssh
# Get node name
KUBECONFIG=~/.kube/k0s-vm1-config NODE_NAME=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')

# Remove the control-plane taint
KUBECONFIG=~/.kube/k0s-vm1-config kubectl taint nodes $NODE_NAME node-role.kubernetes.io/control-plane:NoSchedule-
```

## Setup MetalLB
It is required for LoadBalancer services to work properly, to expose the Nova API.
```ssh
KUBECONFIG=~/.kube/k0s-vm1-config ./experiments/k0s/vmware/install_metallb.sh
```

## Install Longhorn
In order to run Longhorn locally I had to decrease Nova CP etcd storage from 50Gi to 5Gi (for ex. nova-linux-arm64-v1.3.13/nova/install/base/control-plane/nova_cp.yaml)
Longhorn is required by Nova Control Plane, so it only needs to be installed on VM1
```ssh
KUBECONFIG=~/.kube/k0s-vm1-config ./experiments/k0s/vmware/install_longhorn.sh
```

if You don't want to change it You can use local-path-provisioner instead
```ssh
KUBECONFIG=~/.kube/k0s-vm1-config kubectl apply -f https://raw.githubusercontent.com/rancher/local-path-provisioner/master/deploy/local-path-storage.yaml
KUBECONFIG=~/.kube/k0s-vm1-config kubectl patch storageclass local-path -p '{"metadata": {"annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}'
```

## Install Nova CP
```ssh
export KUBECONFIG=~/.kube/k0s-vm1-config
```
Follow: https://docs.elotl.co/nova/installation/

## Install Nova Agent
```ssh
export KUBECONFIG=~/.kube/k0s-vm2-config
```
Follow: https://docs.elotl.co/nova/installation/

## Cleanup
```ssh
./experiments/k0s/vmware/cleanup.sh
```

#### Remarks
Remember to use Nova image compatible with arm (multi arch).

