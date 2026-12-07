// Package workload prepares and supervises the image process inside the VM.
package workload

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

// Bundle generates the OCI runtime configuration for one image process.
func Bundle(root, name string, image vm.ImageConfig, args []string) ([]byte, error) {
	if args == nil {
		args = append(append([]string{}, image.Entrypoint...), image.Cmd...)
	}

	if len(args) == 0 {
		return nil, errors.New("workload arguments must not be empty")
	}

	view, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open image root: %w", err)
	}

	defer func() { _ = view.Close() }()

	uid, gid, groups, err := identity(view, image.User)
	if err != nil {
		return nil, err
	}

	cwd := image.WorkingDir
	if cwd == "" {
		cwd = "/"
	}

	if !path.IsAbs(cwd) {
		return nil, errors.New("working directory must be absolute")
	}

	resolved, err := imagePath(view, cwd)
	if err != nil {
		return nil, fmt.Errorf("working directory: %w", err)
	}

	info, err := view.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("working directory: %w", err)
	}

	if !info.IsDir() {
		return nil, errors.New("working directory is not a directory")
	}

	config := map[string]any{
		"ociVersion": "1.1.0",
		"root":       map[string]any{"path": root},
		"hostname":   name,
		"linux": map[string]any{
			"namespaces": []namespace{
				{Type: "pid"},
				{Type: "mount"},
				{Type: "ipc"},
				{Type: "uts"},
				{Type: cgroupType},
			},
			"cgroupsPath": "/sbxr/workload",
		},
		"mounts": workloadMounts(),
		"process": map[string]any{
			"args": args, "env": image.Env, "cwd": cwd,
			"user":         map[string]any{"uid": uid, "gid": gid, "additionalGids": groups},
			"capabilities": fullCapabilities(),
		},
	}

	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("encode OCI bundle: %w", err)
	}

	return data, nil
}

type (
	namespace struct {
		Type string `json:"type"`
	}
	mount struct {
		Destination string   `json:"destination"`
		Type        string   `json:"type"`
		Source      string   `json:"source"`
		Options     []string `json:"options"`
	}
)

const (
	noSUID        = "nosuid"
	noDevice      = "nodev"
	noExec        = "noexec"
	recursiveBind = "rbind"
	bindType      = "bind"
	cgroupType    = "cgroup"
)

func workloadMounts() []mount {
	return []mount{
		{"/proc", "proc", "proc", []string{noSUID, noDevice, noExec}},
		{"/sys", "sysfs", "sysfs", []string{"rw", noSUID, noDevice, noExec}},
		{"/dev", bindType, "/dev", []string{recursiveBind, noSUID}},
		{"/dev/pts", "devpts", "devpts", []string{noSUID, noExec, "newinstance", "ptmxmode=0666", "mode=0620"}},
		{"/sys/fs/cgroup", cgroupType, cgroupType, []string{"rw", noSUID, noDevice, noExec}},
		{"/run", bindType, "/run/workload", []string{recursiveBind, noSUID, noDevice}},
		{trustDirectory, bindType, trustDirectory, []string{recursiveBind, "ro", noSUID, noDevice, noExec}},
		{"/tmp", "tmpfs", "tmpfs", []string{noSUID, noDevice, "mode=1777"}},
	}
}

func fullCapabilities() map[string][]string {
	caps := strings.Fields(`CAP_CHOWN CAP_DAC_OVERRIDE CAP_DAC_READ_SEARCH CAP_FOWNER CAP_FSETID
 CAP_KILL CAP_SETGID CAP_SETUID CAP_SETPCAP CAP_LINUX_IMMUTABLE CAP_NET_BIND_SERVICE CAP_NET_BROADCAST
 CAP_NET_ADMIN CAP_NET_RAW CAP_IPC_LOCK CAP_IPC_OWNER CAP_SYS_MODULE CAP_SYS_RAWIO CAP_SYS_CHROOT
 CAP_SYS_PTRACE CAP_SYS_PACCT CAP_SYS_ADMIN CAP_SYS_BOOT CAP_SYS_NICE CAP_SYS_RESOURCE CAP_SYS_TIME
 CAP_SYS_TTY_CONFIG CAP_MKNOD CAP_LEASE CAP_AUDIT_WRITE CAP_AUDIT_CONTROL CAP_SETFCAP CAP_MAC_OVERRIDE
 CAP_MAC_ADMIN CAP_SYSLOG CAP_WAKE_ALARM CAP_BLOCK_SUSPEND CAP_AUDIT_READ CAP_PERFMON CAP_BPF CAP_CHECKPOINT_RESTORE`)

	return map[string][]string{
		"bounding":    caps,
		"effective":   caps,
		"inheritable": caps,
		"permitted":   caps,
		"ambient":     caps,
	}
}

// imagePath interprets absolute image symlinks inside the image root.
func imagePath(root *os.Root, name string) (string, error) {
	return imagePathAccess(root, name, nil)
}

func imagePathAccess(root *os.Root, name string, access func(os.FileInfo) bool) (string, error) {
	if err := imageRootAccess(root, access); err != nil {
		return "", err
	}

	pending := strings.Split(name, "/")
	resolved := ""
	links := 0

	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]

		if part == "" || part == "." {
			continue
		}

		if part == ".." {
			resolved = path.Dir(resolved)
			if resolved == "." {
				resolved = ""
			}

			continue
		}

		next := path.Join(resolved, part)

		info, err := root.Lstat(next)
		if err != nil {
			return "", fmt.Errorf("resolve image path: %w", err)
		}

		if info.Mode()&os.ModeSymlink == 0 {
			if access != nil && !access(info) {
				return "", os.ErrPermission
			}

			if len(pending) > 0 && !info.IsDir() {
				return "", fmt.Errorf("image path component %q is not a directory", next)
			}

			resolved = next

			continue
		}

		links++
		if links > 40 {
			return "", errors.New("too many image symlinks")
		}

		target, err := root.Readlink(next)
		if err != nil {
			return "", fmt.Errorf("read image symlink: %w", err)
		}

		if path.IsAbs(target) {
			resolved = ""
		}

		pending = append(strings.Split(target, "/"), pending...)
	}

	if resolved == "" {
		return ".", nil
	}

	return resolved, nil
}

func imageRootAccess(root *os.Root, access func(os.FileInfo) bool) error {
	if access == nil {
		return nil
	}

	info, err := root.Stat(".")
	if err != nil {
		return fmt.Errorf("stat image root: %w", err)
	}

	if !access(info) {
		return os.ErrPermission
	}

	return nil
}

func accountFile(root *os.Root, name string) ([][]string, error) {
	resolved, err := imagePath(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	info, err := root.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("stat account file: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("invalid image account file")
	}

	data, err := root.ReadFile(resolved)
	if err != nil {
		return nil, fmt.Errorf("read account file: %w", err)
	}

	var entries [][]string
	for line := range strings.SplitSeq(string(data), "\n") {
		entries = append(entries, strings.Split(line, ":"))
	}

	return entries, nil
}

func identity(root *os.Root, value string) (uint64, uint64, []uint64, error) {
	groups := []uint64{}
	if value == "" {
		return 0, 0, groups, nil
	}

	user, group, explicit := strings.Cut(value, ":")

	passwd, err := accountFile(root, "etc/passwd")
	if err != nil {
		return 0, 0, nil, err
	}

	uid, uidErr := strconv.ParseUint(user, 10, 32)

	var (
		gid      uint64
		username string
	)

	for _, entry := range passwd {
		if len(entry) != 7 {
			continue
		}

		id, e := strconv.ParseUint(entry[2], 10, 32)
		if (uidErr != nil && entry[0] != user) || (uidErr == nil && (e != nil || id != uid)) {
			continue
		}

		if e != nil {
			return 0, 0, nil, fmt.Errorf("passwd uid: %w", e)
		}

		uid = id
		uidErr = nil

		gid, err = strconv.ParseUint(entry[3], 10, 32)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("passwd gid: %w", err)
		}

		username = entry[0]

		break
	}

	if uidErr != nil {
		return 0, 0, nil, fmt.Errorf("unknown or invalid user %q", user)
	}

	entries, err := accountFile(root, "etc/group")
	if err != nil {
		return 0, 0, nil, err
	}

	if explicit {
		gid, err = strconv.ParseUint(group, 10, 32)
		for _, entry := range entries {
			if err != nil && len(entry) == 4 && entry[0] == group {
				gid, err = strconv.ParseUint(entry[2], 10, 32)
				break
			}
		}

		if err != nil {
			return 0, 0, nil, fmt.Errorf("unknown or invalid group %q", group)
		}

		return uid, gid, groups, nil
	}

	groups, err = supplementaryGroups(entries, username, gid)
	if err != nil {
		return 0, 0, nil, err
	}

	return uid, gid, groups, nil
}

// Prepare writes guest identity and resolver files without following image file symlinks.
func Prepare(root, name string) error {
	if name == "" || len(name) > 63 || strings.ContainsAny(name, "/\\\n\r\x00") {
		return errors.New("invalid VM hostname")
	}

	view, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open image root: %w", err)
	}

	defer func() { _ = view.Close() }()

	if err := view.Mkdir("etc", 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create etc: %w", err)
	}

	etc, err := imagePath(view, "etc")
	if err != nil {
		return err
	}

	for leaf, contents := range map[string]string{
		"hostname":    name + "\n",
		"resolv.conf": "nameserver " + guestapi.GatewayIPv4 + "\n",
	} {
		target := path.Join(etc, leaf)
		// Replacing the directory entry also avoids writing through image hard links.
		if err := view.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("replace guest file: %w", err)
		}

		file, err := view.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return fmt.Errorf("create guest file: %w", err)
		}

		_, writeErr := file.WriteString(contents)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return fmt.Errorf("write guest file: %w", err)
		}
	}

	return nil
}

func supplementaryGroups(entries [][]string, username string, gid uint64) ([]uint64, error) {
	groups := []uint64{}

	for _, entry := range entries {
		if len(entry) != 4 || username == "" || !slices.Contains(strings.Split(entry[3], ","), username) {
			continue
		}

		id, err := strconv.ParseUint(entry[2], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("supplementary group: %w", err)
		}

		if id != gid && !slices.Contains(groups, id) {
			groups = append(groups, id)
		}
	}

	return groups, nil
}
