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


# VMware Fusion ARM64 Ubuntu VM Setup Script
# This script creates two Ubuntu ARM64 VMs with networking configured

set -e

# Configuration
VM_DIR="$HOME/Virtual Machines"
ISO_PATH="$HOME/Downloads/ubuntu-22.04.5-live-server-arm64.iso"
VM1_NAME="ubuntu-vm1"
VM2_NAME="ubuntu-vm2"
VMRUN="/Applications/VMware Fusion.app/Contents/Library/vmrun"
VMWARE_VDISKMANAGER="/Applications/VMware Fusion.app/Contents/Library/vmware-vdiskmanager"

# VM Specifications
MEMORY_MB=2048
NUM_CPUS=2
DISK_SIZE_GB=40

# Colors for output
GREEN='\033[0;32m'
BLUE='\033[0;34m'
RED='\033[0;31m'
YELLOW='\033[1;33m'
NC='\033[0m'

# Parse command line arguments
CLEAN=false
if [ "$1" = "clean" ] || [ "$1" = "--clean" ]; then
    CLEAN=true
fi

echo -e "${BLUE}=== VMware Fusion ARM64 Ubuntu VM Setup ===${NC}"

# Check if VMware Fusion is installed
if [ ! -f "$VMRUN" ]; then
    echo -e "${RED}Error: VMware Fusion not found at expected location${NC}"
    exit 1
fi

# Check if ISO exists
if [ ! -f "$ISO_PATH" ]; then
    echo -e "${RED}Error: Ubuntu ISO not found at $ISO_PATH${NC}"
    echo "Please download Ubuntu ARM64 ISO and update ISO_PATH in the script"
    exit 1
fi

# Function to stop and delete a VM
cleanup_vm() {
    local VM_NAME=$1
    local VM_PATH="$VM_DIR/$VM_NAME.vmwarevm"
    local VMX_FILE="$VM_PATH/$VM_NAME.vmx"
    
    if [ -d "$VM_PATH" ]; then
        echo -e "${YELLOW}Cleaning up existing VM: $VM_NAME${NC}"
        
        # Try to stop the VM if it's running
        if [ -f "$VMX_FILE" ]; then
            "$VMRUN" stop "$VMX_FILE" hard 2>/dev/null || true
            sleep 2
        fi
        
        # Remove the VM directory
        rm -rf "$VM_PATH"
        echo -e "${GREEN}Removed: $VM_PATH${NC}"
    fi
}

# Function to create a VM
create_vm() {
    local VM_NAME=$1
    local VM_PATH="$VM_DIR/$VM_NAME.vmwarevm"
    local VMX_FILE="$VM_PATH/$VM_NAME.vmx"
    local VMDK_FILE="$VM_PATH/${VM_NAME}.vmdk"
    
    echo -e "${GREEN}Creating VM: $VM_NAME${NC}"
    
    # Check if VM already exists
    if [ -d "$VM_PATH" ]; then
        echo -e "${YELLOW}VM already exists at $VM_PATH${NC}"
        if [ "$CLEAN" = true ]; then
            cleanup_vm "$VM_NAME"
        else
            echo -e "${RED}Error: VM already exists. Run with 'clean' argument to remove existing VMs${NC}"
            echo "  Example: $0 clean"
            exit 1
        fi
    fi
    
    # Create VM directory
    mkdir -p "$VM_PATH"
    
    # Create virtual disk (using NVME for ARM64)
    echo "Creating virtual disk..."
    "$VMWARE_VDISKMANAGER" -c -s ${DISK_SIZE_GB}GB -a nvme -t 0 "$VMDK_FILE"
    
    # Create VMX configuration file
    echo "Creating VMX configuration..."
    cat > "$VMX_FILE" << EOF
.encoding = "UTF-8"
config.version = "8"
virtualHW.version = "20"
vmci0.present = "TRUE"
hpet0.present = "TRUE"
displayName = "$VM_NAME"
guestOS = "arm-ubuntu-64"
memsize = "$MEMORY_MB"
numvcpus = "$NUM_CPUS"
cpuid.coresPerSocket = "1"

# Hard disk (using NVMe for ARM64)
nvme0.present = "TRUE"
nvme0:0.present = "TRUE"
nvme0:0.fileName = "${VM_NAME}.vmdk"
nvme0:0.redo = ""

# CD/DVD drive with ISO
sata0.present = "TRUE"
sata0:0.present = "TRUE"
sata0:0.deviceType = "cdrom-image"
sata0:0.fileName = "$ISO_PATH"
sata0:0.startConnected = "TRUE"

# Network adapter - Bridged (forced)
ethernet0.present = "TRUE"
ethernet0.connectionType = "bridged"
ethernet0.addressType = "generated"
ethernet0.virtualDev = "e1000e"
ethernet0.wakeOnPcktRcv = "FALSE"
ethernet0.linkStatePropagation.enable = "TRUE"

# USB controller
usb.present = "TRUE"
ehci.present = "TRUE"
usb_xhci.present = "TRUE"

# No sound card
sound.present = "FALSE"

# Firmware
firmware = "efi"
efi.legacyBoot.enabled = "FALSE"

# Graphics
svga.autodetect = "TRUE"
svga.present = "TRUE"

# Isolation settings
isolation.tools.hgfs.disable = "FALSE"
isolation.tools.dnd.disable = "FALSE"
isolation.tools.copy.enable = "TRUE"
isolation.tools.paste.enable = "TRUE"

# Power settings
powerType.powerOff = "soft"
powerType.suspend = "soft"
powerType.reset = "soft"

# VMware Tools
tools.syncTime = "TRUE"
tools.upgrade.policy = "upgradeAtPowerCycle"

# Misc settings
pciBridge0.present = "TRUE"
pciBridge4.present = "TRUE"
pciBridge4.virtualDev = "pcieRootPort"
pciBridge4.functions = "8"
pciBridge5.present = "TRUE"
pciBridge5.virtualDev = "pcieRootPort"
pciBridge5.functions = "8"
pciBridge6.present = "TRUE"
pciBridge6.virtualDev = "pcieRootPort"
pciBridge6.functions = "8"
pciBridge7.present = "TRUE"
pciBridge7.virtualDev = "pcieRootPort"
pciBridge7.functions = "8"

# Clean shutdown
cleanShutdown = "TRUE"
softPowerOff = "TRUE"
EOF
    
    echo -e "${GREEN}VM $VM_NAME created at: $VM_PATH${NC}"
    echo "VMX file: $VMX_FILE"
}

# Function to start a VM
start_vm() {
    local VM_NAME=$1
    local VMX_FILE="$VM_DIR/$VM_NAME.vmwarevm/$VM_NAME.vmx"
    
    echo -e "${BLUE}Starting VM: $VM_NAME${NC}"
    
    # Check if VM is already running
    if "$VMRUN" list | grep -q "$VMX_FILE"; then
        echo -e "${YELLOW}VM $VM_NAME is already running${NC}"
        return 0
    fi
    
    # Try to start with gui first (more reliable for first boot)
    if "$VMRUN" start "$VMX_FILE" gui 2>&1; then
        echo -e "${GREEN}VM $VM_NAME started${NC}"
        return 0
    else
        echo -e "${RED}Failed to start VM $VM_NAME${NC}"
        echo -e "${YELLOW}You can start it manually from VMware Fusion GUI${NC}"
        return 1
    fi
}

# Function to get VM IP address
get_vm_ip() {
    local VM_NAME=$1
    local VMX_FILE="$VM_DIR/$VM_NAME.vmwarevm/$VM_NAME.vmx"
    
    echo "Waiting for IP address..."
    local IP=""
    local ATTEMPTS=0
    while [ -z "$IP" ] && [ $ATTEMPTS -lt 30 ]; do
        IP=$("$VMRUN" getGuestIPAddress "$VMX_FILE" -wait 2>/dev/null || echo "")
        if [ -z "$IP" ]; then
            sleep 2
            ATTEMPTS=$((ATTEMPTS + 1))
        fi
    done
    echo "$IP"
}

# Create both VMs
echo -e "${BLUE}Creating VMs...${NC}"

# If clean flag is set, cleanup first
if [ "$CLEAN" = true ]; then
    echo -e "${YELLOW}Cleaning up existing VMs...${NC}"
    cleanup_vm "$VM1_NAME"
    cleanup_vm "$VM2_NAME"
    echo ""
fi

create_vm "$VM1_NAME"
create_vm "$VM2_NAME"

echo ""
echo -e "${GREEN}=== VM Creation Complete ===${NC}"
echo ""
echo "VM Locations:"
echo "  VM1: $VM_DIR/$VM1_NAME.vmwarevm"
echo "  VM2: $VM_DIR/$VM2_NAME.vmwarevm"
echo ""
echo "Manual start commands:"
echo "  $VMRUN start \"$VM_DIR/$VM1_NAME.vmwarevm/$VM1_NAME.vmx\" gui"
echo "  $VMRUN start \"$VM_DIR/$VM2_NAME.vmwarevm/$VM2_NAME.vmx\" gui"
echo ""
echo "Or open VMware Fusion and start VMs from there."
echo ""
echo "Start VMs now? (y/n)"
read -r START_NOW

if [ "$START_NOW" = "y" ] || [ "$START_NOW" = "Y" ]; then
    echo ""
    echo -e "${BLUE}Attempting to start VMs...${NC}"
    echo -e "${YELLOW}Note: First boot may need to be done via VMware Fusion GUI${NC}"
    echo ""
    
    start_vm "$VM1_NAME" || echo -e "${YELLOW}Tip: Try opening VMware Fusion and starting ubuntu-vm1 manually${NC}"
    
    echo ""
    echo -e "${BLUE}Waiting 5 seconds before starting second VM...${NC}"
    sleep 5
    
    start_vm "$VM2_NAME" || echo -e "${YELLOW}Tip: Try opening VMware Fusion and starting ubuntu-vm2 manually${NC}"
    
    echo "Remember to complete Ubuntu installation in each VM"
else
    echo "Start VM Yourself"
fi

echo ""
echo "Additional useful commands:"
echo "  Stop VM:     $VMRUN stop \"<vmx-file>\" [soft|hard]"
echo "  List VMs:    $VMRUN list"
echo "  Get IP:      $VMRUN getGuestIPAddress \"<vmx-file>\" -wait"
echo "  Clean setup: $0 clean"
echo ""
echo -e "${BLUE}Setup complete!${NC}"