"""Patch ncnn's simpleomp for MinGW/zig: on _WIN32 it calls pthread_once,
which only POSIX builds declare. Use std::call_once there instead.
Idempotent.

    python -I tools/ocrbench/scripts/patch_ncnn.py <ncnn source dir>
"""

import sys
from pathlib import Path

p = Path(sys.argv[1]) / "src" / "simpleomp.cpp"
s = p.read_bytes().decode("utf-8")
if "OCRBENCH_PATCH" in s:
    sys.exit(0)
reps = [
    ('#include <stdarg.h>\n',
     '#include <stdarg.h>\n#if defined(_WIN32) // OCRBENCH_PATCH: no pthread_once on MinGW\n#include <mutex>\n#endif\n'),
    ('        pthread_once(&is_initialized, init_g_kmp_global);',
     '#if defined(_WIN32)\n        std::call_once(is_initialized, init_g_kmp_global);\n#else\n        pthread_once(&is_initialized, init_g_kmp_global);\n#endif'),
    ('    static pthread_once_t is_initialized;',
     '#if defined(_WIN32)\n    static std::once_flag is_initialized;\n#else\n    static pthread_once_t is_initialized;\n#endif'),
    ('pthread_once_t ncnn::KMPGlobal::is_initialized = PTHREAD_ONCE_INIT;',
     '#if defined(_WIN32)\nstd::once_flag ncnn::KMPGlobal::is_initialized;\n#else\npthread_once_t ncnn::KMPGlobal::is_initialized = PTHREAD_ONCE_INIT;\n#endif'),
]
for a, b in reps:
    assert a in s, a
    s = s.replace(a, b, 1)
p.write_bytes(s.encode("utf-8"))
print(f"patched {p}")
