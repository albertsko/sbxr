package main

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/sys/mountinfo"

	"github.com/albertsko/sbxr/internal/protocol/workload"
)

// projectMount finds the Linux mount that actually owns the bind source.
func projectMount(mounts []*mountinfo.Info, tag, path string, ro bool) (workload.ProjectMount, bool) {
	var parent *mountinfo.Info

	for _, m := range mounts {
		if strings.HasPrefix(m.Mountpoint, path+"/") {
			return workload.ProjectMount{}, false
		}

		if path != m.Mountpoint && !strings.HasPrefix(path, strings.TrimSuffix(m.Mountpoint, "/")+"/") {
			continue
		}

		if parent == nil || len(m.Mountpoint) >= len(parent.Mountpoint) {
			parent = m
		}
	}

	if parent == nil || parent.FSType != "virtiofs" || !strings.HasPrefix(parent.Source, "sbxr") || !strings.HasPrefix(tag, "bind-") {
		return workload.ProjectMount{}, false
	}

	index, err := strconv.Atoi(strings.TrimPrefix(parent.Source, "sbxr"))
	if err != nil {
		return workload.ProjectMount{}, false
	}

	rel, err := filepath.Rel(parent.Mountpoint, path)
	if err != nil {
		return workload.ProjectMount{}, false
	}

	rel = filepath.Join(strings.TrimPrefix(parent.Root, "/"), rel)

	return workload.ProjectMount{Tag: tag, Index: index, Relative: rel, ReadOnly: ro || slices.Contains(strings.Split(parent.Options, ","), "ro")}, true
}
