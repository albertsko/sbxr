# Owned-process ledger: unmodified runtime, Darwin arm64

The exclusive diagnostic at `bfddfcd` ran from 10:56:30 to 10:58:28 UTC on 2026-11-30 with production libkrun `sbxr.1`. See the [host counters, process identities, timestamps and VM region tables](owned-ledger.json). This single wake is not an acceptance median.

| MiB                                              | VM off |  Ready | Strict idle | Later idle |
| ------------------------------------------------ | -----: | -----: | ----------: | ---------: |
| Host gate growth from off                        |      0 |  642.4 |       996.5 |     1182.1 |
| Same-duration all-off control growth             |      0 |    9.9 |        71.3 |      243.9 |
| Daemon footprint, including userspace networking |   13.6 |   14.0 |        18.3 |       17.6 |
| Keeper footprint                                 | absent |    6.4 |         6.4 |        6.4 |
| VM worker footprint ledger                       | absent | 1288.0 |      1290.4 |     1304.8 |
| VM worker categorized dirty regions              | absent |  539.3 |       539.5 |      543.9 |

The strict-idle worker had 457.5 MiB of resident dirty shared guest RAM and 71.7 MiB of empty, resident dirty large malloc regions. Other worker regions accounted for about 10 MiB. The daemon grew only 4.7 MiB, including its network stack. The keeper added 6.4 MiB. No other owned helper was present at these checkpoints. This snapshot does not count processes that started and exited between samples.

At strict idle, host anonymous pages grew 863.6 MiB, wired grew 17.7 MiB, compressor grew 118.2 MiB and purgeable grew 3.0 MiB. File-backed memory fell 719.5 MiB and is not in the gate. The kernel's worker footprint ledger exceeds categorized dirty regions by about 751 MiB. The ledger is not an additional physical allocation and cannot be summed with resident guest RAM or host-wide counters. The all-off control drifted even without the worker. The data do not establish a unique owner for every byte of host growth.

Do not tune gVisor or keeper buffers based on this result. The measured leads support the separate bounded kernel loader and the one-shot clean-cache policy, not another investigation.
