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
	OffBytes          int64 `json:"off_bytes"`
	OnBytes           int64 `json:"on_bytes"`
	GrowthBytes       int64 `json:"growth_bytes"`
	DockerInfoElapsed int64 `json:"docker_info_elapsed_ns"`
	AcceptedToReadyMS int64 `json:"accepted_to_ready_ms"`
}

func testStage5Measurements(t *testing.T) {
	t.Helper()

	result := struct {
		Platform    string       `json:"platform"`
		Pairs       []memoryPair `json:"pairs"`
		MedianBytes int64        `json:"median_growth_bytes"`
		SpreadBytes int64        `json:"growth_range_bytes"`
		TargetBytes int64        `json:"target_bytes"`
		LimitBytes  int64        `json:"limit_bytes"`
		Passed      bool         `json:"passed"`
	}{Platform: runtime.GOOS + "/" + runtime.GOARCH, TargetBytes: 384 << 20, LimitBytes: 512 << 20}

	t.Cleanup(func() {
		result.Passed = !t.Failed()

		data, err := json.Marshal(result)
		if err != nil {
			t.Errorf("encode measurements: %v", err)
			return
		}

		if err := os.WriteFile(filepath.Join(e2eSuite.artifactDir, "stage5-measurements.json"), append(data, '\n'), 0o600); err != nil {
			t.Errorf("write measurements: %v", err)
		}
	})

	host := e2eSuite.primaryHost
	growth := make([]int64, 0, 3)

	for range 3 {
		e2eSuite.cli(t, "host", "stop", host, "--json")
		off := physicalMemoryUsed(t)
		start := time.Now()

		e2eSuite.docker(t, host, "info", "--format", "{{.ServerVersion}}")

		elapsed := time.Since(start)

		duration := idleStatus(t).Host.Idle.LastWakeDurationMS
		if duration == nil || *duration <= 0 {
			t.Fatal("missing admitted-demand to safe-ready wake measurement")
		}
		// The long suite timeout keeps the VM up without a workload while boot allocations settle.
		time.Sleep(5 * time.Second)

		on := physicalMemoryUsed(t)
		result.Pairs = append(result.Pairs, memoryPair{OffBytes: off, OnBytes: on, GrowthBytes: on - off, DockerInfoElapsed: elapsed.Nanoseconds(), AcceptedToReadyMS: *duration})
		growth = append(growth, on-off)
	}

	slices.Sort(growth)
	result.MedianBytes = growth[len(growth)/2]

	result.SpreadBytes = growth[len(growth)-1] - growth[0]
	if result.MedianBytes > result.LimitBytes {
		t.Errorf("median physical memory growth %d bytes exceeds %d", result.MedianBytes, result.LimitBytes)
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
