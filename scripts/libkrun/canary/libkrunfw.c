// A same-name stand-in for libkrunfw. Its constructor appends a line to the
// file named by SBXR_CANARY_MARKER, so a test can see that it was loaded.

#include <fcntl.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

__attribute__((constructor)) static void canary_loaded(void) {
	const char *marker = getenv("SBXR_CANARY_MARKER");
	if (marker == NULL) {
		return;
	}

	int fd = open(marker, O_WRONLY | O_CREAT | O_APPEND, 0600);
	if (fd < 0) {
		return;
	}
	const char line[] = "libkrunfw canary loaded\n";
	ssize_t written = write(fd, line, strlen(line));
	(void)written; // The marker file's existence is the signal. Its content is informational.
	close(fd);
}

int krunfw_get_version(void) { return 5; }

char *krunfw_get_kernel(uint64_t *load_addr, uint64_t *entry_addr, size_t *size) {
	(void)load_addr;
	(void)entry_addr;
	(void)size;
	return NULL;
}
