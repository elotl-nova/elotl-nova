#!/bin/bash
# Copyright The Nova Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0

VM_DIR="$HOME/Virtual Machines"
VMRUN="/Applications/VMware Fusion.app/Contents/Library/vmrun"

cleanup_vm() {
    local VM_NAME=$1
    local VM_PATH="$VM_DIR/$VM_NAME.vmwarevm"
    local VMX_FILE="$VM_PATH/$VM_NAME.vmx"
    
    if [ -d "$VM_PATH" ]; then
        echo "Removing VM: $VM_NAME"
        [ -f "$VMX_FILE" ] && "$VMRUN" stop "$VMX_FILE" hard 2>/dev/null || true
        sleep 2
        rm -rf "$VM_PATH"
        echo "Removed: $VM_PATH"
    else
        echo "VM not found: $VM_NAME"
    fi
}

cleanup_vm "ubuntu-vm1"
cleanup_vm "ubuntu-vm2"
echo "Teardown complete!"