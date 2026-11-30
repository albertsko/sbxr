# Stage 6 quickstart gate

Status: **not qualified**. No verified Stage 6 release archive was available for the initial implementation checks. Parser tests, image preparation and compilation are not real-archive evidence.

Use the procedure in [the quickstart](../../../quickstart.md#reproduce-the-offline-walkthrough). Use the exclusive VM lock for the physical Mac run. Do not change signatures, helper bytes, policy or TLS verification. Run hosted Linux amd64 only after the Mac gate passes. Linux arm64 runtime remains deferred.

For each qualifying run, record the OS, architecture, source revision, candidate identifier, archive filename, trusted SHA-256, start/end time, step outcomes, cleanup result and sanitized failure log path if any. Keep a failed attempt as failed. A checkout build or a public-registry smoke run does not qualify.
