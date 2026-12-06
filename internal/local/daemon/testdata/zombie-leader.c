#include <pthread.h>
#include <sched.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

static void *sibling(void *unused) {
    (void)unused;
    for (;;) {
        char stat[4096];
        FILE *file = fopen("/proc/self/stat", "r");
        if (file == NULL || fgets(stat, sizeof(stat), file) == NULL)
            _exit(1);
        fclose(file);
        char *command_end = strrchr(stat, ')');
        if (command_end != NULL && command_end[2] == 'Z')
            break;
        sched_yield();
    }

    puts("leader exited");
    fflush(stdout);
    char buffer[256];
    while (fgets(buffer, sizeof(buffer), stdin) != NULL) {
        fputs(buffer, stdout);
        fflush(stdout);
    }
    return NULL;
}

int main(void) {
    puts("ready");
    fflush(stdout);
    if (getchar() == EOF)
        return 1;
    pthread_t thread;
    if (pthread_create(&thread, NULL, sibling, NULL) != 0)
        return 1;
    pthread_exit(NULL);
}
