#include <assert.h>
#include <libkrun.h>

int main(void) {
    int32_t ctx = krun_create_ctx();
    assert(ctx >= 0);
    assert(krun_set_vm_config(ctx, 1, 512) == 0);
    assert(krun_free_ctx(ctx) == 0);
    return 0;
}
