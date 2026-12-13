import fcntl
import os
import platform

# Linux x86_64 UAPI: <linux/kvm.h>
KVM_GET_API_VERSION = 0xAE00
KVM_CREATE_VM = 0xAE01

print(platform.platform(), platform.freedesktop_os_release()["PRETTY_NAME"], flush=True)
with open("/dev/kvm", "r+b", buffering=0) as kvm:
    version = fcntl.ioctl(kvm, KVM_GET_API_VERSION)
    if version != 12:
        raise SystemExit(f"Expected KVM API 12, got {version}")
    vm = fcntl.ioctl(kvm, KVM_CREATE_VM, 0)
    os.close(vm)
    print(f"KVM API {version}: created and closed a VM as uid {os.geteuid()}")
