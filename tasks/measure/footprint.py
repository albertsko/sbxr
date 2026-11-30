"""Read the worker's explanatory physical footprint (Darwin sys/resource.h, RUSAGE_INFO_V0)."""

import ctypes
import sys


class Usage(ctypes.Structure):
    _fields_ = [("uuid", ctypes.c_ubyte * 16)] + [
        (name, ctypes.c_uint64) for name in (
            "user_time", "system_time", "pkg_idle_wkups", "interrupt_wkups",
            "pageins", "wired_size", "resident_size", "phys_footprint",
            "proc_start_abstime", "proc_exit_abstime",
        )
    ]


usage = Usage()
proc = ctypes.CDLL("/usr/lib/libproc.dylib", use_errno=True)
if proc.proc_pid_rusage(int(sys.argv[1]), 0, ctypes.byref(usage)):
    raise OSError(ctypes.get_errno(), "proc_pid_rusage")
print(usage.phys_footprint)
