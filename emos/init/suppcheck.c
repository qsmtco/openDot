/* Prove init.c's station path picks a supplicant that can actually run.
 *
 * On the RS03QR image (2026-12-04, G090LF11815513UH) the station path started
 * Amazon's /system/bin/wpa_supplicant, because /sbin/wpa_supplicant does not
 * exist there and it was the next candidate. That binary is linked against
 * Android IPC: it aborts before main() under emOS, emits zero bytes and never
 * touches the driver — so the device sat in a saved-station retry loop for
 * minutes and fell back to its setup AP. The working hostap 2.10 build was
 * sitting in /data/local/bin the whole time, which is the path the daemon's AP
 * code already preferred (device/internal/setup/radio.go, wpaBin).
 *
 * Every way of getting this wrong is silent in the same way — the device simply
 * does not join — so the ORDER is pinned here rather than described:
 *
 *   - /sbin first, so an image that ships ours in the ramdisk wins, and does so
 *     across a /data wipe;
 *   - /data/local/bin second, which is the fix: on this image it is the only
 *     one of ours that exists;
 *   - Amazon's last, so a FireOS 5 image carrying neither of ours keeps the
 *     binary that works on the fleet today.
 *
 * wpa_cli is resolved by the same three-place rule and checked the same way,
 * because the nudge it carries out is what connects the device: a cli that
 * cannot reach our supplicant's ctrl socket (Amazon's says "Failed to connect
 * to non-global ctrl_ifname") is the same outage by another route.
 *
 * init.c is included whole, the same trick setupcheck.c and wpacheck.c use, so
 * this drives the real function rather than a copy of it. The three paths are
 * overridden above the include because a CI runner has neither /sbin, /data nor
 * /system, and a check that restated the list to be able to test it would pass
 * while init.c was wrong.
 *
 *   cc -O2 -o suppcheck suppcheck.c && ./suppcheck
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#define T               "/tmp/emos-suppcheck"
#define SUPP_SBIN       T "/sbin/wpa_supplicant"
#define SUPP_DATA_LOCAL T "/data/local/bin/wpa_supplicant"
#define SUPP_SYSTEM     T "/system/bin/wpa_supplicant"
/* wpa_cli gets the same treatment and the same three places. It has to reach
 * the ctrl socket of the supplicant that is RUNNING: on the RS03QR the only cli
 * present is Amazon's, which cannot attach to our hostap 2.10 ("Failed to
 * connect to non-global ctrl_ifname"), and the reassociate nudge that this cli
 * carries out is what connects the device at all. */
#define CLI_SBIN        T "/sbin/wpa_cli"
#define CLI_DATA_LOCAL  T "/data/local/bin/wpa_cli"
#define CLI_SYSTEM      T "/system/bin/wpa_cli"
#define LEDDIR          T "/led"
#define main   init_main_unused

#include "init.c"

#undef main

static int failures;

static void expect(const char *label, const char *got, const char *want)
{
    if (strcmp(got, want) == 0) {
        printf("ok    %-46s -> %s\n", label, got);
        return;
    }
    printf("FAIL  %-46s -> %s, want %s\n", label, got, want);
    failures++;
}

/* Create every parent directory of `path`; the check runs as an ordinary user
 * with no /sbin and no /data, so the whole tree is built here. */
static void mktree(const char *path)
{
    char buf[256];
    snprintf(buf, sizeof buf, "%s", path);
    for (char *p = buf + 1; *p; p++) {
        if (*p != '/')
            continue;
        *p = 0;
        mkdir(buf, 0755);
        *p = '/';
    }
}

/* Make the supplicant at `path` present-and-executable, or absent. */
static void put(const char *path, int present)
{
    unlink(path);
    if (!present)
        return;
    mktree(path);
    FILE *f = fopen(path, "w");
    if (!f) {
        perror(path);
        exit(2);
    }
    fputs("#!/bin/sh\n", f);
    fclose(f);
    chmod(path, 0755);
}

/* One image: which of the three candidates it carries, and which one init must
 * therefore start. */
static void check(const char *label, int sbin, int dataLocal, int system,
                  const char *want)
{
    put(SUPP_SBIN, sbin);
    put(SUPP_DATA_LOCAL, dataLocal);
    put(SUPP_SYSTEM, system);
    expect(label, station_supplicant(), want);
}

/* The same for wpa_cli, which is resolved by the same rule and must attach to
 * the supplicant that won above rather than to whichever cli Amazon shipped. */
static void check_cli(const char *label, int sbin, int dataLocal, int system,
                      const char *want)
{
    put(CLI_SBIN, sbin);
    put(CLI_DATA_LOCAL, dataLocal);
    put(CLI_SYSTEM, system);
    expect(label, station_cli(), want);
}

int main(void)
{
    /* The case that broke the RS03QR: ours in /data/local/bin, nothing in
     * /sbin, Amazon's present. The Amazon binary is what used to be chosen. */
    check("only data-local", 0, 1, 1, SUPP_DATA_LOCAL);
    check("only data-local, no system", 0, 1, 0, SUPP_DATA_LOCAL);

    /* An image that ships ours in the ramdisk still prefers it. */
    check("sbin wins over data-local", 1, 1, 1, SUPP_SBIN);
    check("sbin wins over system", 1, 0, 1, SUPP_SBIN);

    /* FireOS 5 as it is in the field: neither of ours, Amazon's works. */
    check("only system (FireOS 5)", 0, 0, 1, SUPP_SYSTEM);

    /* Nothing at all: the fallback is still Amazon's path rather than NULL or
     * an empty argv entry, so the failure is wpa_supplicant's to report. */
    check("none present", 0, 0, 0, SUPP_SYSTEM);

    /* A non-executable file is not a candidate — an image mid-copy, or a
     * payload whose chmod did not run, must not win the search. */
    put(SUPP_SBIN, 0);
    put(SUPP_DATA_LOCAL, 0);
    put(SUPP_SYSTEM, 1);
    mktree(SUPP_SBIN);
    FILE *f = fopen(SUPP_SBIN, "w");
    if (!f) {
        perror(SUPP_SBIN);
        return 2;
    }
    fputs("", f);
    fclose(f);
    chmod(SUPP_SBIN, 0644);
    expect("sbin present but not executable", station_supplicant(),
           SUPP_SYSTEM);

    /* And the same 0644 case at the path that actually carries it on the
     * RS03QR: `adb push` sets no exec bit, so a payload copied without its
     * chmod lands here. init must skip it, and the Go half must agree — the
     * two answering differently is what writes a 0600 conf for Amazon's
     * supplicant to read as uid 1010 (device/internal/wifi isExec). */
    put(SUPP_SBIN, 0);
    put(SUPP_SYSTEM, 1);
    mktree(SUPP_DATA_LOCAL);
    f = fopen(SUPP_DATA_LOCAL, "w");
    if (!f) {
        perror(SUPP_DATA_LOCAL);
        return 2;
    }
    fputs("", f);
    fclose(f);
    chmod(SUPP_DATA_LOCAL, 0644);
    expect("data-local present but not executable", station_supplicant(),
           SUPP_SYSTEM);
    put(SUPP_DATA_LOCAL, 0);

    printf("\nwpa_cli -- the same three places, in the same order\n");

    /* The RS03QR's cli case: ours in /data/local/bin, nothing in /sbin,
     * Amazon's present. Amazon's cannot attach to our supplicant's ctrl
     * socket, so the nudge that connects the device never lands. */
    check_cli("only data-local", 0, 1, 1, CLI_DATA_LOCAL);
    check_cli("only data-local, no system", 0, 1, 0, CLI_DATA_LOCAL);
    check_cli("sbin wins over data-local", 1, 1, 1, CLI_SBIN);
    check_cli("sbin wins over system", 1, 0, 1, CLI_SBIN);
    check_cli("only system (FireOS 5)", 0, 0, 1, CLI_SYSTEM);
    check_cli("none present", 0, 0, 0, CLI_SYSTEM);

    /* Same rule again: no exec bit means not a candidate, exactly as for the
     * supplicant above. */
    put(CLI_DATA_LOCAL, 0);
    put(CLI_SYSTEM, 1);
    mktree(CLI_DATA_LOCAL);
    f = fopen(CLI_DATA_LOCAL, "w");
    if (!f) {
        perror(CLI_DATA_LOCAL);
        return 2;
    }
    fputs("", f);
    fclose(f);
    chmod(CLI_DATA_LOCAL, 0644);
    expect("data-local cli present but not executable", station_cli(),
           CLI_SYSTEM);

    if (failures) {
        printf("\n%d check(s) failed\n", failures);
        return 1;
    }
    printf("\nall ok\n");
    return 0;
}
