package e2e

import (
	"context"
	"encoding/json/v2"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	offSample    = "off"
	kernelStream = "kernel-stream"
	reclaimProbe = "reclaim"
	traceProbe   = "trace"
	order8Probe  = "order-8"
)

type memoryPair struct {
	DataState           string    `json:"data_state"`
	Spawned             time.Time `json:"spawn_marker_at"`
	SpawnToInfoNS       int64     `json:"spawn_to_docker_info_ns"`
	OffCounters         string    `json:"off_counters"`
	OnCounters          string    `json:"on_counters"`
	OffBytes            int64     `json:"off_bytes"`
	OnBytes             int64     `json:"on_bytes"`
	GrowthBytes         int64     `json:"growth_bytes"`
	DockerInfoElapsed   int64     `json:"docker_info_elapsed_ns"`
	AcceptedToReadyMS   int64     `json:"accepted_to_ready_ms"`
	ReadyToIdleSampleMS int64     `json:"docker_info_to_idle_sample_ms"`
}

func testStage5Measurements(t *testing.T) {
	t.Helper()

	recipe := os.Getenv("SBXR_MEASURE_RECIPE")
	if recipe == "idle-latency" {
		runIdleLatency(t)
		return
	}

	if recipe == "full-ledger" {
		runOwnedLedger(t)
		return
	}

	if recipe == reclaimProbe || recipe == kernelStream || needsReclaimCounters(recipe) {
		runReclaimProbe(t, recipe)
		return
	}

	const pairCount = 3

	result := struct {
		Guest struct {
			CPUs      uint8  `json:"cpus"`
			MemoryMiB uint32 `json:"memory_mib"`
		} `json:"guest"`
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

	switch recipe {
	case "":
	case "store":
		e2eSuite.docker(t, host, "pull", e2eSuite.images[busyboxRepository])
		testScratchBuild(t)
	case "1536", "1024":
		path := filepath.Join(environmentValue(e2eSuite.env, "XDG_CONFIG_HOME"), "sbxr", "hosts", host+".yaml")

		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		e2eSuite.cli(t, "host", "remove", host, "--yes", "--json")

		if err := writeAtomicTestFile(path, append(original, []byte("memory: "+recipe+"MiB\n")...)); err != nil {
			t.Fatal(err)
		}

		e2eSuite.cli(t, "host", "create", host, "--yes", "--json")
	default:
		t.Fatalf("unknown measurement recipe %q", recipe)
	}

	ledger := armSpawnRecord(t, host)
	path := dockerSocketPath(t)
	runtimeDir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	workerCommand := e2eSuite.binary + " __vm " + filepath.Join(runtimeDir, "vms", host, "vm-config.json")
	growth := make([]int64, 0, pairCount)

	wakes := make([]int64, 0, pairCount)
	for index := range pairCount {
		result.Stage = "verify_off"

		e2eSuite.cli(t, "host", "stop", host, "--json")

		offStatus := idleStatus(t)
		if offStatus.Host.Idle.Phase != offSample || len(offStatus.Host.Processes) != 0 || len(stage5WorkerPIDs(t, workerCommand)) != 0 {
			t.Fatalf("cannot measure VM-off baseline: %+v", offStatus.Host)
		}

		result.Stage = "sample_off"
		off, offCounters := physicalMemoryUsed(t)
		result.Stage = "wake"
		start := time.Now()

		e2eSuite.docker(t, host, "info", "--format", "{{.ServerVersion}}")

		ready := time.Now()
		elapsed := ready.Sub(start)

		marker, err := ledger.Stat()
		if err != nil {
			t.Fatal(err)
		}

		if marker.ModTime().Before(start) || marker.ModTime().After(ready) {
			t.Fatalf("spawn ledger timestamp outside wake interval: %v", marker.ModTime())
		}

		result.Stage = "verify_idle_on"

		duration := waitForMeasurementIdle(t).Host.Idle.LastWakeDurationMS
		if duration == nil || *duration <= 0 {
			t.Fatal("missing admitted-demand to safe-ready wake measurement")
		}

		result.Stage = "sample_idle_on"
		on, onCounters := physicalMemoryUsed(t)

		dataState := "persistent"
		if index == 0 && result.Enforced && recipe != "store" {
			dataState = "newly-created-host"
		}

		result.Pairs = append(result.Pairs, memoryPair{DataState: dataState, Spawned: marker.ModTime(), SpawnToInfoNS: ready.Sub(marker.ModTime()).Nanoseconds(), OffCounters: offCounters, OnCounters: onCounters, OffBytes: off, OnBytes: on, GrowthBytes: on - off, DockerInfoElapsed: elapsed.Nanoseconds(), AcceptedToReadyMS: *duration, ReadyToIdleSampleMS: time.Since(ready).Milliseconds()})

		if len(stage5WorkerPIDs(t, workerCommand)) != 1 {
			t.Fatal("VM worker no longer running at idle sample")
		}

		config, err := os.ReadFile(filepath.Join(runtimeDir, "vms", host, "vm-config.json"))
		if err != nil {
			t.Fatal(err)
		}

		if err := json.Unmarshal(config, &result.Guest); err != nil {
			t.Fatal(err)
		}

		if (recipe == "1536" || recipe == "1024") && strconv.FormatUint(uint64(result.Guest.MemoryMiB), 10) != recipe {
			t.Fatalf("expected %s MiB override, booted %d MiB", recipe, result.Guest.MemoryMiB)
		}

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
	result.WithinLimit = new(belowHardLimit(median, result.LimitBytes))
	result.Stage = "complete"
	t.Logf("%d off/idle pairs: median growth %.1f MiB, range %.1f MiB, median wake %d ms; target 384 MiB, hard limit 512 MiB, enforced=%t",
		pairCount, float64(median)/(1<<20), float64(*result.SpreadBytes)/(1<<20), *result.MedianWakeMS, result.Enforced)

	if result.Enforced && !*result.WithinLimit {
		t.Errorf("median physical memory growth %d bytes must be below %d", median, result.LimitBytes)
	}
}

func runIdleLatency(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	for _, wake := range []string{"cold", "warm"} {
		e2eSuite.cli(t, "host", "stop", host, "--json")

		start := time.Now()

		e2eSuite.docker(t, host, "info", "--format", "{{.ServerVersion}}")

		info := time.Since(start)
		status := waitForMeasurementIdle(t)
		buildStart := time.Now()

		testScratchBuild(t)

		build := time.Since(buildStart)
		t.Logf("idle-latency %s docker_info=%s build_after_idle=%s", wake, info, build)

		if status.Host.Idle.LastWakeDurationMS == nil {
			t.Fatal("missing admitted-to-ready wake duration")
		}

		t.Logf("idle-latency %s accepted_to_ready_ms=%d", wake, *status.Host.Idle.LastWakeDurationMS)
	}
}

func needsReclaimCounters(recipe string) bool {
	return recipe == traceProbe || recipe == "drop-cache" || recipe == order8Probe
}

func TestMeasurementCounterRecipes(t *testing.T) {
	t.Parallel()

	for recipe, want := range map[string]bool{traceProbe: true, "drop-cache": true, order8Probe: true, kernelStream: false, reclaimProbe: false, "": false} {
		if got := needsReclaimCounters(recipe); got != want {
			t.Errorf("needsReclaimCounters(%q) = %t, want %t", recipe, got, want)
		}
	}
}

func runReclaimProbe(t *testing.T, recipe string) {
	t.Helper()

	host := e2eSuite.primaryHost
	tracePath := ""

	var ledger *os.File

	if recipe != reclaimProbe {
		e2eSuite.cli(t, "host", "stop", host, "--json")
		ledger = armSpawnRecord(t, host)
	}

	if needsReclaimCounters(recipe) {
		tracePath = filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", host, ".stage6-reclaim")
		if err := os.WriteFile(tracePath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sample := func(label string) {
		used, counters := physicalMemoryUsed(t)
		t.Logf("diagnostic %s %s physical_used_bytes=%d\n%s", label, time.Now().UTC(), used, counters)

		if ledger != nil && label != offSample {
			if tracePath != "" {
				saveReclaimTrace(t, label, tracePath)
			}

			pid, err := os.ReadFile(ledger.Name())
			if err != nil {
				t.Fatal(err)
			}

			out, err := exec.CommandContext(t.Context(), "uv", "run", "--offline", "--no-project", "../tasks/measure/footprint.py", strings.TrimSpace(string(pid))).CombinedOutput()
			if err != nil {
				t.Fatalf("worker footprint: %v: %s", err, out)
			}

			t.Logf("diagnostic %s worker_footprint_bytes=%s", label, out)

			if label == "second-idle" || label == "freed+60s" || label == "idle" {
				saveWorkerMemorySummary(t, label, strings.TrimSpace(string(pid)))
			}
		}
	}
	guest := func(script string) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		cmd := stage5ShellCommand(ctx, host)

		var output strings.Builder

		cmd.Stdout, cmd.Stderr = &output, &output

		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer input.Close()

		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		_, writeErr := io.WriteString(input, "bash <<'SBXR_PROBE'\nset -e\n"+script+"\nprintf '\\036DONE\\037\\n'\nSBXR_PROBE\nexit\n")

		err = cmd.Wait()
		if writeErr != nil || err != nil || !strings.Contains(output.String(), "\x1eDONE\x1f") {
			t.Fatalf("guest probe: write=%v exit=%v: %s", writeErr, err, &output)
		}

		t.Logf("guest probe: %s", &output)
	}

	if ledger != nil {
		sample(offSample)
	}

	e2eSuite.docker(t, host, "info", "--format", "{{.ServerVersion}}")

	if recipe == kernelStream {
		waitForMeasurementIdle(t)
		sample("idle")

		return
	}

	if tracePath != "" {
		sample("ready")

		intervention := "true"
		if recipe != traceProbe {
			intervention = "echo 1 >/proc/sys/vm/drop_caches"
		}

		if recipe == order8Probe {
			guest("echo 8 >/sys/module/page_reporting/parameters/page_reporting_order\ntest \"$(cat /sys/module/page_reporting/parameters/page_reporting_order)\" = 8")
		}
		// Match the guest shell and observations in both arms of the comparison.
		probeCache := "cat /sys/module/page_reporting/parameters/page_reporting_order /proc/buddyinfo\ngrep -E '^(Cached|Dirty|Writeback|AnonPages):' /proc/meminfo"
		guest(probeCache + "\n" + intervention + "\n" + probeCache)
		waitForMeasurementIdle(t)
		sample("first-idle")
		guest(probeCache + "\n" + intervention + "\n" + probeCache)
		waitForMeasurementIdle(t)
		sample("second-idle")
	}

	waitForMeasurementIdle(t)

	probe, err := os.ReadFile(filepath.Join(e2eSuite.repoRoot, "tasks", "measure", "guest-probe.sh"))
	if err != nil {
		t.Fatal(err)
	}

	sample("before-touch")
	guest("set -e\ndd if=/dev/zero of=/dev/shm/sbxr-measure bs=1M count=64\nstat -c %s /dev/shm/sbxr-measure\necho probe-complete")
	sample("after-touch")
	guest("rm /dev/shm/sbxr-measure && echo probe-complete")
	sample("freed")
	time.Sleep(10 * time.Second)
	sample("freed+10s")
	time.Sleep(50 * time.Second)
	sample("freed+60s")
	guest(string(probe))
}

func saveWorkerMemorySummary(t *testing.T, label, pid string) {
	t.Helper()

	for _, command := range [][]string{
		{"/usr/bin/footprint", "--format", "bytes", "--swapped", "--wired", "--pid", pid},
		{"/usr/bin/vmmap", "-summary", pid},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()

		cancel()

		file := filepath.Join(e2eSuite.artifactDir, filepath.Base(command[0])+"-"+label+".txt")
		if writeErr := os.WriteFile(file, out, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}

		if err != nil {
			t.Logf("worker memory summary unavailable: %s: %v", command[0], err)
		}
	}
}

func saveReclaimTrace(t *testing.T, label, path string) {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Retain only the instrumented library's fixed fields, never the raw worker stderr.
	fields := regexp.MustCompile(`(?m)^S6_RECLAIM (?:startup_mode=(?:Replace|Default)|reported_bytes=\d+ aligned_blocks=\d+|fallback_bytes=\d+ madvise_ok=(?:true|false)|completed_range_bytes=\d+ replacement_ok=(?:true|false)|replaced_blocks=\d+)$`)

	lines := fields.FindAllString(string(data), -1)
	if len(lines) == 0 {
		t.Fatal("missing diagnostic libkrun counters")
	}

	if err := os.WriteFile(filepath.Join(e2eSuite.artifactDir, "reclaim-"+label+".log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitForMeasurementIdle(t *testing.T) stage5Status {
	t.Helper()

	var (
		since            time.Time
		previousDeadline time.Time
	)

	deadline := time.Now().Add(90 * time.Second)

	for {
		data := []byte(e2eSuite.cli(t, "host", "status", e2eSuite.primaryHost, "--json").stdout)

		var (
			status stage5Status
			timing struct {
				Host struct {
					Idle struct {
						Deadline time.Time `json:"deadline"`
					} `json:"idle"`
				} `json:"host"`
			}
		)

		if err := json.Unmarshal(data, &status); err != nil {
			t.Fatal(err)
		}

		if err := json.Unmarshal(data, &timing); err != nil {
			t.Fatal(err)
		}

		current := timing.Host.Idle.Deadline
		if status.Host.State == "running" && status.Host.Idle.Phase == "countdown" && !current.IsZero() && len(status.Host.Idle.Activity) == 0 {
			if since.IsZero() || !current.Equal(previousDeadline) {
				since = time.Now()
				previousDeadline = current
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

func belowHardLimit(growth, limit int64) bool { return growth < limit }

func TestMeasurementHardLimit(t *testing.T) {
	t.Parallel()
	executedTest.Add(1)

	const limit = 512 << 20
	if !belowHardLimit(limit-1, limit) || belowHardLimit(limit, limit) || belowHardLimit(limit+1, limit) {
		t.Fatal("only growth strictly below the limit may pass")
	}
}

func physicalMemoryUsed(t *testing.T) (int64, string) {
	t.Helper()

	if runtime.GOOS == linuxOS {
		data, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			t.Fatal(err)
		}

		// MemAvailable discounts reclaimable caches instead of charging them as VM growth.
		return (memoryField(t, string(data), "MemTotal") - memoryField(t, string(data), "MemAvailable")) * 1024, string(data)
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
		memoryField(t, stats, "Pages occupied by compressor")), stats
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
