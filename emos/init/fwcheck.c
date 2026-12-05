/* Prove init.c's packet filter still admits the settings page on the LAN.
 *
 * firewall() sets INPUT to DROP and then carves out exceptions, and a rule that
 * is missing from it does not fail — it presents as a service that is running,
 * listening, and unreachable. That is exactly how the RS03QR behaved on
 * 2026-12-04 (G090LF11815513UH): netstat showed :::80 LISTEN, ping answered in
 * 3-6ms both ways over wlan0, and a laptop's curl sat at HTTP 000 because the
 * SYN was a new connection to a port no exception covered.
 *
 * The rule list is a single shell string, so the argv is built by
 * firewall_script() and asserted here by reading the text back. What is pinned:
 *
 *   - wlan0 admits TCP 80. Without it the settings page is unreachable on the
 *     LAN, which is the whole point of joining a network;
 *   - p2p0 still accepts the WHOLE interface. That is what the PM verified for
 *     the hotspot, DHCP offers included, and tightening it is a separate change
 *     with its own hardware run;
 *   - the wlan0 rule is inserted at position 1 AFTER the p2p0 one, which is
 *     what leaves wlan0 at slot 1 and p2p0 at slot 2. Both are ahead of the
 *     policy drop either way, but the order is what a later edit would break;
 *   - neither rule names a host: no address, no MAC. A rule pinned to the
 *     phone or network it was tested on is a rule that stops working on the
 *     next network, silently.
 *
 * init.c is included whole, the same trick setupcheck.c and sshcheck.c use.
 *
 *   cc -O2 -o fwcheck fwcheck.c && ./fwcheck
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define LEDDIR "/tmp/emos-fwcheck"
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

/* Is `needle` in the script, exactly as the shell will see it? */
static int script_has(const char *script, const char *needle)
{
    return strstr(script, needle) != NULL;
}

/* Any dotted quad — 10.0.0.1, 192.168.1.25, a MAC's a.b.c.d. A filter rule
 * written against the address it was tested on works until the network
 * changes, and then works nowhere. */
static int has_dotted_quad(const char *s)
{
    for (const char *p = s; *p; p++) {
        int dots = 0;
        const char *q = p;
        while (*q == '.' || (*q >= '0' && *q <= '9')) {
            if (*q == '.')
                dots++;
            q++;
        }
        if (dots >= 3 && q - p >= 7)
            return 1;
    }
    return 0;
}

/* Position of `needle` in the script, or -1. */
static int script_at(const char *script, const char *needle)
{
    const char *p = strstr(script, needle);
    return p ? (int)(p - script) : -1;
}

int main(void)
{
    const char *fw = firewall_script();

    /* The exceptions that were already there, so a rewrite cannot quietly
     * drop one while adding the new rule. */
    ok(script_has(fw, "-A INPUT -i lo -j ACCEPT"), "lo accepted");
    ok(script_has(fw, "--state ESTABLISHED,RELATED -j ACCEPT"),
       "replies to our own outbound connections accepted");
    ok(script_has(fw, "-p udp --sport 5353 -j ACCEPT"), "mDNS responses accepted");
    ok(script_has(fw, "-p udp --sport 67 --dport 68 -j ACCEPT"), "DHCP offers accepted");
    ok(script_has(fw, "-p icmp -j ACCEPT"), "ICMP accepted");
    ok(script_has(fw, "-P INPUT DROP"), "INPUT policy is still DROP");
    ok(script_has(fw, "-P FORWARD DROP"), "FORWARD policy is still DROP");
    ok(script_has(fw, "ip6tables -I INPUT 4 -p icmpv6 -j ACCEPT"), "ICMPv6 accepted");
    ok(script_has(fw, "disable_ipv6"), "IPv6 is still switched off where unfilterable");

    /* Bug 2: the station's settings page. */
    ok(script_has(fw, "iptables -I INPUT 1 -i wlan0 -p tcp --dport 80 -j ACCEPT"),
       "wlan0 admits TCP 80");

    /* The hotspot, whole interface, as verified on hardware. */
    ok(script_has(fw, "iptables -I INPUT 1 -i p2p0 -j ACCEPT"),
       "p2p0 accepted whole, as the hotspot test passed it");

    /* wlan0's insert must come second so it takes slot 1 and p2p0 slot 2.
     * Both are before the drop either way; the order is what keeps the string
     * readable and stops a later edit from moving one behind a policy. */
    int wlan = script_at(fw, "-i wlan0 -p tcp --dport 80");
    int p2p = script_at(fw, "-i p2p0 -j ACCEPT");
    ok(wlan > 0 && p2p > 0 && wlan > p2p,
       "the wlan0 rule is inserted after the p2p0 rule");

    /* No host-specific address anywhere in the rule set. */
    ok(!has_dotted_quad(fw), "no address or MAC is named in the rules");

    if (failures) {
        printf("\n%d check(s) failed\n", failures);
        return 1;
    }
    printf("\nall ok\n");
    return 0;
}
