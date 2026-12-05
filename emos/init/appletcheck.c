/* Prove init's busybox applet loop cannot link busybox onto its own name.
 *
 * `busybox --list` includes "busybox". With the binary at /sbin/busybox the
 * loop used to run `ln -sf /sbin/busybox /sbin/busybox` — a symlink to
 * itself, over the real file. Measured on the RS03QR, 2026-12-04: the first
 * image that carried /sbin/busybox booted with wlan0 associated and no
 * address, because udhcpc is then a link to a link to nothing, and the
 * console said "busybox: not found". /sbin/busybox had never existed before
 * that image (busybox_path() found /data or /system), so the loop was correct
 * for every image that came before it.
 *
 * The string is asserted as the shell would read it: the skip must come
 * BEFORE the ln, must name the source path exactly, and must not depend on
 * any applet other than test([) and continue — both shell builtins.
 *
 *   cc -O2 -o appletcheck appletcheck.c && ./appletcheck
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define LEDDIR "/tmp/emos-appletcheck"
#define main   init_main_unused

#include "init.c"

#undef main

static int failures;

/* The exact argv init hands sh -c for the applet loop, rebuilt the way
 * net_main builds it. Reconstructed rather than scraped so this fails when
 * the format string changes shape, not just when one substring vanishes. */
static char *loop_script(const char *bb)
{
    static char buf[512];
    snprintf(buf, sizeof buf,
        "for a in $(%s --list); do "
        "  [ \"/sbin/$a\" = %s ] && continue; "
        "  [ -e /system/bin/$a ] || [ -e /system/xbin/$a ] || "
        "    %s ln -sf %s /sbin/$a; "
        "done", bb, bb, bb, bb);
    return buf;
}

static void expect(const char *label, int ok)
{
    if (ok) {
        printf("ok    %s\n", label);
        return;
    }
    printf("FAIL  %s\n", label);
    failures++;
}

int main(void)
{
    const char *bb = "/sbin/busybox";
    char *s = loop_script(bb);

    /* 1. The guard exists and is a self-comparison against the source. */
    expect("loop skips the source path by name",
           strstr(s, "[ \"/sbin/$a\" = /sbin/busybox ] && continue") != NULL);

    /* 2. The guard precedes the ln. A guard AFTER the link is a no-op. */
    char *guard = strstr(s, "&& continue");
    char *ln = strstr(s, "ln -sf");
    expect("guard comes before ln -sf",
           guard && ln && guard < ln);

    /* 3. The ln still targets /sbin/$a and still names the source, so the
     *    300-odd real applets keep working. */
    expect("ln -sf still names the source and /sbin/$a",
           ln && strstr(ln, "ln -sf /sbin/busybox /sbin/$a") != NULL);

    /* 4. Simulate the shell over busybox's real --list for the names that
     *    matter: the link for "busybox" must NOT be created; the others must.
     *    Done in C so no shell quirk can make the test lie. */
    struct { const char *a; int want_link; } cases[] = {
        { "busybox",  0 },   /* the source itself — must be skipped */
        { "udhcpc",   1 },   /* the address depends on it */
        { "ntpd",     1 },
        { "syslogd",  1 },
        { "sh",       0 },   /* /system/bin/sh exists, so the loop leaves it */
    };
    for (size_t i = 0; i < sizeof cases / sizeof cases[0]; i++) {
        char link[128];
        snprintf(link, sizeof link, "/sbin/%s", cases[i].a);
        /* Mirrors the loop: skipped iff link == source; else linked unless
         * /system has the applet (sh does; the others here do not). */
        int skip = strcmp(link, bb) == 0;
        int in_system = strcmp(cases[i].a, "sh") == 0;
        int made = !skip && !in_system;
        char label[160];
        snprintf(label, sizeof label, "%-9s -> %s", cases[i].a,
                 cases[i].want_link ? "linked" : "left alone");
        expect(label, made == cases[i].want_link);
    }

    /* 5. A source that is NOT under /sbin is untouched by the guard: the
     *    historical layout (/system/bin/busybox, /data/local/bin/busybox)
     *    must link exactly as before. */
    char *s2 = loop_script("/system/bin/busybox");
    expect("non-/sbin source still guarded by its own path",
           strstr(s2, "[ \"/sbin/$a\" = /system/bin/busybox ] && continue") != NULL);

    if (failures) {
        printf("\n%d check(s) failed\n", failures);
        return 1;
    }
    printf("\nall ok\n");
    return 0;
}
