/* Stand-in linker for the cdylib Cargo builds for rten as a dependency: the
 * benchmark only links rten's rlib into a staticlib, so the DLL is never
 * used. Creates empty -o and --out-implib files and succeeds. */
#include <stdio.h>
#include <string.h>

static void touch(const char *p) {
    FILE *f = fopen(p, "wb");
    if (f) fclose(f);
}

int main(int argc, char **argv) {
    for (int i = 1; i < argc; i++) {
        if (strcmp(argv[i], "-o") == 0 && i + 1 < argc) touch(argv[++i]);
        else if (strncmp(argv[i], "-Wl,--out-implib=", 17) == 0) touch(argv[i] + 17);
    }
    return 0;
}
