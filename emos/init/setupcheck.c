/* Host check for the openDot setup-branch decision in init.c.
 *
 *   cc -O2 -o setupcheck setupcheck.c && ./setupcheck
 */
#include <stdio.h>

#define LEDDIR "/tmp/emos-setupcheck"
#define main   init_main_unused

#include "init.c"

#undef main

static int failures;

static void expect(const char *label, int got, int want)
{
    if (got == want) {
        printf("ok    %s\n", label);
        return;
    }
    printf("FAIL  %s -> %d, want %d\n", label, got, want);
    failures++;
}

int main(void)
{
    expect("no conf", opendot_setup_wanted(0, 0, 0, 0), 1);
    expect("good conf, quiet counters", opendot_setup_wanted(1, 0, 0, 0), 0);
    expect("setup.requested with a conf", opendot_setup_wanted(1, 1, 0, 0), 1);
    expect("auth fail at 8 still tries", opendot_setup_wanted(1, 0, 8, 0), 0);
    expect("auth fail at 9", opendot_setup_wanted(1, 0, 9, 0), 1);
    expect("no address at 35", opendot_setup_wanted(1, 0, 0, 35), 0);
    expect("no address at 36", opendot_setup_wanted(1, 0, 0, 36), 1);
    expect("4way is an auth failure", wpa_state_is_auth_fail("4WAY_HANDSHAKE"), 1);
    expect("group is an auth failure", wpa_state_is_auth_fail("GROUP_HANDSHAKE"), 1);
    expect("disconnected is an auth failure", wpa_state_is_auth_fail("DISCONNECTED"), 1);
    expect("scanning is not", wpa_state_is_auth_fail("SCANNING"), 0);
    expect("completed is not", wpa_state_is_auth_fail("COMPLETED"), 0);
    expect("empty is not", wpa_state_is_auth_fail(""), 0);
    if (failures) {
        printf("\n%d check(s) failed\n", failures);
        return 1;
    }
    printf("\nall ok\n");
    return 0;
}
