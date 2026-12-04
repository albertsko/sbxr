#include "textflag.h"

TEXT libc_getattrlist_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_getattrlist(SB)
GLOBL	·libcGetattrlistTrampolineAddr(SB), RODATA, $8
DATA	·libcGetattrlistTrampolineAddr(SB)/8, $libc_getattrlist_trampoline<>(SB)
