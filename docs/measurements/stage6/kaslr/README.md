# KASLR measurements

Test: `TestKernelLayoutRandomization` (`internal/host/guestproxytest/kaslr_vm_test.go` at `03d55c0`). Each run boots three fresh guests and compares salted in-guest digests of the virtual kernel text base and the physical kernel code base. No address leaves the guest, and `kptr_restrict` is unchanged.

| Host                     | Kernel                                  | libkrun  | Commit under test            | Result                                                                                                      |
| ------------------------ | --------------------------------------- | -------- | ---------------------------- | ----------------------------------------------------------------------------------------------------------- |
| macOS arm64 (physical)   | Ubuntu `7.0.0-44.44-generic` (baseline) | `sbxr.4` | `d9dcbc3` plus the test file | `KASLR boots=3 virtual_base_varies=false virtual_distinct=1 physical_base_varies=false physical_distinct=1` |
| macOS arm64 (physical)   | `6.18.65-sbxr.1`                        | `sbxr.5` | `03d55c0`                    | `KASLR boots=3 virtual_base_varies=false virtual_distinct=1 physical_base_varies=false physical_distinct=1` |
| Linux amd64 (hosted KVM) | `6.18.65-sbxr.2`                        | `sbxr.5` | `07b6e65`                    | `KASLR boots=3 virtual_base_varies=false virtual_distinct=1 physical_base_varies=false physical_distinct=1` |

The Linux amd64 row comes from the hosted [VM run 46536456171](https://github.com/albertsko/sbxr/actions/runs/46536456171).
