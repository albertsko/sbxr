package e2e

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type memoryPair struct {
	OffBytes            int64 `json:"off_bytes"`
	OnBytes             int64 `json:"on_bytes"`
	GrowthBytes         int64 `json:"growth_bytes"`
	DockerInfoElapsed   int64 `json:"docker_info_elapsed_ns"`
	AcceptedToReadyMS   int64 `json:"accepted_to_ready_ms"`
	ReadyToIdleSampleMS int64 `json:"docker_info_to_idle_sample_ms"`
}

func testStage5Measurements(t *testing.T) {
	t.Helper()

	const pairCount = 3

	result := struct {
		Platform         string       `json:"platform"`
		Enforced         bool         `json:"limit_enforced"`
		PairCount        int          `json:"pair_count"`
		Expected         int          `json:"expected_pairs"`
		Pairs            []memoryPair `json:"pairs"`
		MedianBytes      *int64       `json:"median_growth_bytes"`
		SpreadBytes      *int64       `json:"growth_range_bytes"`
		MedianWakeMS     *int64       `json:"median_accepted_to_ready_ms"`
		TargetBytes      int64        `json:"target_bytes"`
		LimitBytes       int64        `json:"limit_bytes"`
		WithinTarget     *bool        `json:"within_target"`
		WithinLimit      *bool        `json:"within_limit"`
		MeasurementError bool         `json:"measurement_error"`
		Stage            string       `json:"stage"`
		Passed           bool         `json:"passed"`
	}{Platform: runtime.GOOS + "/" + runtime.GOARCH, Enforced: os.Getenv("SBXR_MEASURE_ENFORCE") == "1", Expected: pairCount, TargetBytes: 384 << 20, LimitBytes: 512 << 20, Stage: "setup"}

	t.Cleanup(func() {
		result.PairCount = len(result.Pairs)
		result.MeasurementError = result.PairCount != result.Expected
		result.Passed = !t.Failed()

		data, err := json.Marshal(result)
		if err != nil {
			t.Errorf("encode measurements: %v", err)
			return
		}

		t.Logf("stage5_measurements: %s", data)

		if err := os.WriteFile(filepath.Join(e2eSuite.artifactDir, "stage5-measurements.json"), append(data, '\n'), 0o600); err != nil {
			t.Errorf("write measurements: %v", err)
		}
	})

	host := e2eSuite.primaryHost
	path := dockerSocketPath(t)
	runtimeDir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	workerCommand := e2eSuite.binary + " __vm " + filepath.Join(runtimeDir, "vms", host, "vm-config.json")
	growth := make([]int64, 0, pairCount)

	wakes := make([]int64, 0, pairCount)
	for range pairCount {
		result.Stage = "verify_off"

		e2eSuite.cli(t, "host", "stop", host, "--json")

		offStatus := idleStatus(t)
		if offStatus.Host.Idle.Phase != "off" || len(offStatus.Host.Processes) != 0 || len(stage5WorkerPIDs(t, workerCommand)) != 0 {
			t.Fatalf("cannot measure VM-off baseline: %+v", offStatus.Host)
		}

		result.Stage = "sample_off"
		off := physicalMemoryUsed(t)
		result.Stage = "wake"
		start := time.Now()

		e2eSuite.docker(t, host, "info", "--format", "{{.ServerVersion}}")

		ready := time.Now()
		elapsed := ready.Sub(start)
		result.Stage = "verify_idle_on"

		duration := waitForMeasurementIdle(t).Host.Idle.LastWakeDurationMS
		if duration == nil || *duration <= 0 {
			t.Fatal("missing admitted-demand to safe-ready wake measurement")
		}

		result.Stage = "sample_idle_on"
		on := physicalMemoryUsed(t)
		result.Pairs = append(result.Pairs, memoryPair{OffBytes: off, OnBytes: on, GrowthBytes: on - off, DockerInfoElapsed: elapsed.Nanoseconds(), AcceptedToReadyMS: *duration, ReadyToIdleSampleMS: time.Since(ready).Milliseconds()})
		growth = append(growth, on-off)
		wakes = append(wakes, *duration)
	}

	slices.Sort(growth)
	slices.Sort(wakes)

	median := growth[len(growth)/2]
	result.MedianBytes = &median
	result.MedianWakeMS = &wakes[len(wakes)/2]
	result.SpreadBytes = new(growth[len(growth)-1] - growth[0])
	result.WithinTarget = new(median <= result.TargetBytes)
	result.WithinLimit = new(median <= result.LimitBytes)
	result.Stage = "complete"
	t.Logf("%d off/idle pairs: median growth %.1f MiB, range %.1f MiB, median wake %d ms; target 384 MiB, hard limit 512 MiB, enforced=%t",
		pairCount, float64(median)/(1<<20), float64(*result.SpreadBytes)/(1<<20), *result.MedianWakeMS, result.Enforced)

	if result.Enforced && !*result.WithinLimit {
		t.Errorf("median physical memory growth %d bytes exceeds %d", median, result.LimitBytes)
	}
}

func waitForMeasurementIdle(t *testing.T) stage5Status {
	t.Helper()

	var since time.Time

	deadline := time.Now().Add(90 * time.Second)

	for {
		status := idleStatus(t)
		if status.Host.State == "running" && status.Host.Idle.Phase == "countdown" && len(status.Host.Idle.Activity) == 0 {
			if since.IsZero() {
				since = time.Now()
			}

			if time.Since(since) >= 5*time.Second {
				return status
			}
		} else {
			since = time.Time{}
		}

		if time.Now().After(deadline) {
			t.Fatalf("could not verify five seconds of passive idle countdown: %+v", status.Host)
		}

		time.Sleep(500 * time.Millisecond)
	}
}

func physicalMemoryUsed(t *testing.T) int64 {
	t.Helper()

	if runtime.GOOS == linuxOS {
		data, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			t.Fatal(err)
		}

		// MemAvailable discounts reclaimable caches instead of charging them as VM growth.
		return (memoryField(t, string(data), "MemTotal") - memoryField(t, string(data), "MemAvailable")) * 1024
	}

	stats := e2eSuite.run(t, "/usr/bin/vm_stat").stdout

	_, tail, ok := strings.Cut(stats, "page size of ")
	if !ok {
		t.Fatal("vm_stat missing page size")
	}

	pageSize, _, _ := strings.Cut(tail, " bytes")

	size, err := strconv.ParseInt(pageSize, 10, 64)
	if err != nil || size <= 0 {
		t.Fatalf("invalid vm_stat page size %q", pageSize)
	}

	return size * (memoryField(t, stats, "Pages wired down") +
		max(memoryField(t, stats, "Anonymous pages")-memoryField(t, stats, "Pages purgeable"), 0) +
		memoryField(t, stats, "Pages occupied by compressor"))
}

func memoryField(t *testing.T, input, name string) int64 {
	t.Helper()

	for line := range strings.SplitSeq(input, "\n") {
		key, tail, ok := strings.Cut(line, ":")
		if !ok || key != name {
			continue
		}

		fields := strings.Fields(tail)
		if len(fields) != 0 {
			value, err := strconv.ParseInt(strings.TrimSuffix(fields[0], "."), 10, 64)
			if err == nil && value >= 0 {
				return value
			}
		}

		t.Fatalf("invalid memory counter: %s", line)
	}

	t.Fatalf("missing memory counter: %s", name)

	return 0
}
