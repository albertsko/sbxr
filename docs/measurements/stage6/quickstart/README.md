# Stage 6 quickstart gate

Status: the local Darwin/arm64 release-layout archive passed. The Linux-produced candidate and hosted Linux amd64 remain unqualified. Parser tests, image preparation and compilation are not real-archive evidence.

The local archive `S6-B1-local-darwin-arm64.tar.gz` had SHA-256 `284d1d4f17f16ac8631e0d3c2371ffe44681f4bd41a00b28a31a8e6ecab70d59`. The first run passed the exact denial and allow checks, then timed out while curl read a private CA from Docker stdin. The rerun used the same archive, with the public CA installed in the pinned curl image as a regular file. All required steps and cleanup passed in 46.82 seconds. Neither the TLS checks nor the egress policy changed.

**Separate product failure: Docker stdin EOF.** On the same archive, `printf x` piped into `docker --context sbxr-dev run -i` delivered `x` to `head -c 1` and exited successfully in 0.70 seconds. Replacing `head -c 1` with `cat` returned the byte but did not exit within 12 seconds. `docker inspect` still reported `running`. The probe used the already-cached curl image with `sh` as its entrypoint. No network request, TLS handshake, or egress rule was involved. The passing file-based walkthrough does not close this failure.

Use the procedure in [the quickstart](../../../quickstart.md#reproduce-the-offline-walkthrough). Use the exclusive VM lock for the physical Mac run. Do not change signatures, helper bytes, policy or TLS verification. Run hosted Linux amd64 only after the Mac gate passes. Linux arm64 runtime remains deferred.

For each qualifying run, record the OS, architecture, source revision, candidate identifier, archive filename, trusted SHA-256, start/end time, step outcomes, cleanup result and sanitized failure log path if any. Keep a failed attempt as failed. A checkout build or a public-registry smoke run does not qualify.
