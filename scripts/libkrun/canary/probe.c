// Drives a built libkrun through the calls that used to open libkrunfw.
//
//   probe krun <absolute libkrun path> <kernel> <initramfs>
//   probe control <bare libkrunfw name>
//
// "krun" creates a context, configures an external kernel, frees it, then
// asks a second context to boot without a kernel. "control" opens the bare
// name itself to prove the canary is reachable in this environment.

#include <dlfcn.h>
#include <errno.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

#define KRUN_KERNEL_FORMAT_ELF 1

typedef int32_t (*create_ctx_fn)(void);
typedef int32_t (*free_ctx_fn)(uint32_t);
typedef int32_t (*set_vm_config_fn)(uint32_t, uint8_t, uint32_t);
typedef int32_t (*set_kernel_fn)(uint32_t, const char *, uint32_t, const char *, const char *);
typedef int32_t (*start_enter_fn)(uint32_t);

static void *lookup(void *lib, const char *name) {
	void *sym = dlsym(lib, name);
	if (sym == NULL) {
		fprintf(stderr, "probe: missing symbol %s\n", name);
	}
	return sym;
}

static int expect(const char *call, int32_t got, int32_t want) {
	if (got == want) {
		return 0;
	}
	fprintf(stderr, "probe: %s returned %d, want %d\n", call, got, want);
	return 1;
}

static int run_krun(const char *path, const char *kernel, const char *initramfs) {
	if (path[0] != '/') {
		fprintf(stderr, "probe: libkrun path must be absolute: %s\n", path);
		return 1;
	}

	void *lib = dlopen(path, RTLD_NOW | RTLD_LOCAL);
	if (lib == NULL) {
		fprintf(stderr, "probe: dlopen %s: %s\n", path, dlerror());
		return 1;
	}

	create_ctx_fn create_ctx = (create_ctx_fn)lookup(lib, "krun_create_ctx");
	free_ctx_fn free_ctx = (free_ctx_fn)lookup(lib, "krun_free_ctx");
	set_vm_config_fn set_vm_config = (set_vm_config_fn)lookup(lib, "krun_set_vm_config");
	set_kernel_fn set_kernel = (set_kernel_fn)lookup(lib, "krun_set_kernel");
	start_enter_fn start_enter = (start_enter_fn)lookup(lib, "krun_start_enter");
	if (!create_ctx || !free_ctx || !set_vm_config || !set_kernel || !start_enter) {
		return 1;
	}

	int32_t ctx = create_ctx();
	if (ctx < 0) {
		fprintf(stderr, "probe: krun_create_ctx returned %d\n", ctx);
		return 1;
	}
	int failed = 0;
	failed |= expect("krun_set_vm_config", set_vm_config((uint32_t)ctx, 1, 256), 0);
	failed |= expect("krun_set_kernel",
	                 set_kernel((uint32_t)ctx, kernel, KRUN_KERNEL_FORMAT_ELF, initramfs, "console=hvc0"), 0);
	failed |= expect("krun_free_ctx", free_ctx((uint32_t)ctx), 0);

	// Without a kernel, libkrun falls back to libkrunfw and must fail before it creates a VM.
	int32_t bare = create_ctx();
	if (bare < 0) {
		fprintf(stderr, "probe: second krun_create_ctx returned %d\n", bare);
		return 1;
	}
	failed |= expect("krun_start_enter", start_enter((uint32_t)bare), -ENOENT);

	return failed;
}

static int run_control(const char *name) {
	if (strchr(name, '/') != NULL) {
		fprintf(stderr, "probe: control name must be bare: %s\n", name);
		return 1;
	}

	void *lib = dlopen(name, RTLD_NOW | RTLD_LOCAL);
	if (lib == NULL) {
		fprintf(stderr, "probe: control dlopen %s: %s\n", name, dlerror());
		return 1;
	}
	return 0;
}

int main(int argc, char **argv) {
	if (argc == 5 && strcmp(argv[1], "krun") == 0) {
		return run_krun(argv[2], argv[3], argv[4]);
	}
	if (argc == 3 && strcmp(argv[1], "control") == 0) {
		return run_control(argv[2]);
	}

	fprintf(stderr, "usage: probe krun <libkrun> <kernel> <initramfs>\n       probe control <name>\n");
	return 2;
}
