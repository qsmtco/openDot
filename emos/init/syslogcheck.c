/* Prove init.c starts busybox syslogd with a argv THIS build accepts.
 *
 * On the RS03QR (2026-12-04, G090LF11815513UH) /run/net.log and net.log.1 held
 * nothing but syslogd's usage text — 88KB and 131KB of it, rotating, for ever.
 * The argv carried "-s 256" and "-b 2"; that busybox has neither option, so the
 * daemon printed usage, exited, and was respawned by the supervisor. The cost is
 * not the spinning: it is that init's own netlog() story of the boot — the
 * WiFi layout, the supplicant chosen, the firewall status — was buried under
 * help text, so every later diagnosis started blind.
 *
 * The options are therefore pinned against the usage text this build reports,
 * which is `-n -R -L -C -O -l -S -t`. Anything outside that set is a respawn
 * loop rather than an error message, so it must not reach the filter by way of
 * a "reasonable looking" addition.
 *
 * -C is absent on purpose and must stay absent: it needs System V shared memory
 * this kernel does not provide, and `logread` reports "can't find syslogd
 * buffer". The tmpfs at /run is what replaces it.
 *
 * init.c is included whole, the same trick setupcheck.c and wpcheck.c use.
 *
 *   cc -O2 -o syslogcheck syslogcheck.c && ./syslogcheck
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define LEDDIR "/tmp/emos-syslogcheck"
#define main   init_main_unused

#include "init.c"

#undef main

static int failures;

static void ok(int cond, const char *label)
{
    printf("%s  %s\n", cond ? "ok  " : "FAIL", label);
    if (!cond)
        failures++;
}

/* The options this busybox's syslogd documents. Anything else is a flag it
 * prints usage for and exits on. */
static const char *const allowed[] = { "-n", "-R", "-L", "-C", "-O", "-l",
                                       "-S", "-t", NULL };

static int is_allowed(const char *arg)
{
    for (int i = 0; allowed[i]; i++)
        if (strcmp(arg, allowed[i]) == 0)
            return 1;
    return 0;
}

/* Does argv[i] look like a flag (as opposed to a value or a path)? */
static int is_flag(const char *arg)
{
    return arg[0] == '-' && arg[1] != 0;
}

static int has_arg(char *const *argv, const char *flag)
{
    for (int i = 0; argv[i]; i++)
        if (strcmp(argv[i], flag) == 0)
            return 1;
    return 0;
}

/* The argument that follows `flag`. */
static int has_value(char *const *argv, const char *flag, const char *want)
{
    for (int i = 0; argv[i] && argv[i + 1]; i++)
        if (strcmp(argv[i], flag) == 0)
            return strcmp(argv[i + 1], want) == 0;
    return 0;
}

int main(void)
{
    char *bb = "busybox";
    char *sd[SYSLOGD_ARGC + 1];
    char *kd[KLOGD_ARGC + 1];
    syslogd_argv(sd, bb);
    klogd_argv(kd, bb);

    /* The applet and its argv[0], or busybox runs the wrong applet. */
    ok(strcmp(sd[0], "busybox") == 0, "syslogd argv[0] is busybox itself");
    ok(strcmp(sd[1], "syslogd") == 0, "syslogd selects the applet by name");

    /* The file it writes. -O is what keeps logread and every existing reader
     * pointed at one name. */
    ok(has_arg(sd, "-O"), "syslogd writes a named file");
    ok(has_value(sd, "-O", "/run/messages"),
       "syslogd writes /run/messages");
    /* -n: no fork. The supervisor needs a foreground process to reap, and a
     * forked daemon would be respawned on every pass. */
    ok(has_arg(sd, "-n"), "syslogd stays in the foreground");

    /* The bug, asserted directly: every flag passed must be one this build
     * documents. -s and -b used to be here and put it in a usage loop. */
    int bad = 0;
    for (int i = 2; sd[i]; i++)
        if (is_flag(sd[i]) && !is_allowed(sd[i])) {
            printf("      syslogd flag %s is not in this build's usage\n", sd[i]);
            bad++;
        }
    ok(bad == 0, "every syslogd flag is one this build accepts");
    ok(!has_arg(sd, "-s"), "the rejected size flag -s is gone");
    ok(!has_arg(sd, "-b"), "the rejected buffer flag -b is gone");
    /* -C needs SysV shared memory this kernel lacks: the log would go nowhere
     * and logread would say so. The tmpfs is the substitute. */
    ok(!has_arg(sd, "-C"), "-C is not used (no SysV shm on this kernel)");
    /* Both forwarding flags OPEN a socket, which emOS never does. */
    ok(!has_arg(sd, "-R") && !has_arg(sd, "-L"),
       "syslogd opens no network socket");

    /* klogd feeds the kernel ring into the same stream, and takes only -n. */
    ok(strcmp(kd[0], "busybox") == 0 && strcmp(kd[1], "klogd") == 0,
       "klogd argv names busybox klogd");
    bad = 0;
    for (int i = 2; kd[i]; i++)
        if (is_flag(kd[i]) && !is_allowed(kd[i])) {
            printf("      klogd flag %s is not in this build's usage\n", kd[i]);
            bad++;
        }
    ok(bad == 0, "every klogd flag is one this build accepts");
    ok(has_arg(kd, "-n"), "klogd stays in the foreground");

    if (failures) {
        printf("\n%d check(s) failed\n", failures);
        return 1;
    }
    printf("\nall ok\n");
    return 0;
}
