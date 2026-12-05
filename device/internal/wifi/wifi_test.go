// Both bases exercised from a host that is neither — hence the vars.
//
// The parsing half has a twin in C: wpa_ctrl_dir in emos/init/init.c, checked by
// emos/init/wpacheck.c. They read the same file and must agree, and each is
// silent about the other being wrong. Keep the two case lists in step.
package wifi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/platform"
)

// onBase points the package at a temp directory and a chosen base OS, writing
// whichever confs the case needs. An empty string means that conf is absent.
func onBase(t *testing.T, base, androidBody, emosBody string) {
	t.Helper()
	dir := t.TempDir()

	oldBase, oldA, oldE := baseOS, androidConfP, emosConfP
	t.Cleanup(func() { baseOS, androidConfP, emosConfP = oldBase, oldA, oldE })

	baseOS = func() string { return base }
	androidConfP = filepath.Join(dir, "wpa_supplicant.conf")
	emosConfP = filepath.Join(dir, "wpa.conf")

	for path, body := range map[string]string{androidConfP: androidBody, emosConfP: emosBody} {
		if body == "" {
			continue
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}
}

const (
	androidDir = "/data/misc/wifi/sockets"
	emosDir    = "/data/emos/sockets"
)

func TestSockDirReadsTheConfInUse(t *testing.T) {
	cases := []struct {
		name    string
		base    string
		android string
		emos    string
		want    string
	}{
		// The two confs that exist on devices today.
		{"fireos, the wizard's skeleton", platform.FireOS,
			"ctrl_interface=" + androidDir + "\nupdate_config=1\n", "", androidDir},
		{"fireos, Amazon's DIR= form", platform.FireOS,
			"ctrl_interface=DIR=" + androidDir + " GROUP=wifi\n", "", androidDir},
		{"emos, em-wifi's own conf", platform.EmOS,
			"", "ctrl_interface=" + emosDir + "\nupdate_config=1\n", emosDir},

		// Migrated from FireOS: must read the file the supplicant was
		// actually started with, which is Android's.
		{"emos, crossed over from fireos", platform.EmOS,
			"ctrl_interface=" + androidDir + "\n", "", androidDir},

		// Once told, ours wins (matching wpa_conf) — the state a migrated
		// device that later ran em-wifi is in.
		{"emos, both present, ours wins", platform.EmOS,
			"ctrl_interface=" + androidDir + "\n", "ctrl_interface=" + emosDir + "\n", emosDir},

		// Position must not matter: composeConf puts globals above it.
		{"not the first line", platform.EmOS, "",
			"update_config=1\nap_scan=1\nctrl_interface=" + emosDir + "\n", emosDir},
		{"leading whitespace", platform.EmOS, "",
			"  \tctrl_interface=" + emosDir + "\n", emosDir},
		{"trailing whitespace", platform.EmOS, "",
			"ctrl_interface=" + emosDir + "   \n", emosDir},
		{"no trailing newline", platform.EmOS, "",
			"ctrl_interface=" + emosDir, emosDir},

		// Last wins, as in hostap. wpacheck.c pins the same rule in C.
		{"two declarations, last wins", platform.EmOS, "",
			"ctrl_interface=" + androidDir + "\nctrl_interface=" + emosDir + "\n", emosDir},

		// Everything else falls back to Android's — the old behaviour.
		{"no conf at all", platform.EmOS, "", "", androidDir},
		{"empty conf", platform.EmOS, "", " ", androidDir},
		{"no ctrl_interface", platform.EmOS, "",
			"update_config=1\nnetwork={\n\tssid=\"x\"\n}\n", androidDir},
		{"empty value", platform.EmOS, "", "ctrl_interface=\n", androidDir},

		// Relative is hostap's abstract namespace, which `wpa_cli -p` cannot
		// address.
		{"relative value", platform.EmOS, "", "ctrl_interface=wpa_ctrl\n", androidDir},

		// A prefix match on a different key would read somebody else's value.
		{"a longer key starting the same", platform.EmOS, "",
			"ctrl_interface_group=wifi\n", androidDir},
		{"the key commented out", platform.EmOS, "",
			"#ctrl_interface=" + emosDir + "\n", androidDir},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			onBase(t, c.base, c.android, c.emos)
			if got := sockDir(); got != c.want {
				t.Errorf("sockDir() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestConfPathsPrefersOurNamespaceForWrites(t *testing.T) {
	// FireOS reads and writes Android's file, and nothing about that changes.
	onBase(t, platform.FireOS, "ctrl_interface=x\n", "")
	if read, write := confPaths(); read != androidConfP || write != androidConfP {
		t.Errorf("fireos: read %q write %q, want both %q", read, write, androidConfP)
	}

	// An emOS device that has been told its network here uses our file for
	// both.
	onBase(t, platform.EmOS, "", "ctrl_interface=x\n")
	if read, write := confPaths(); read != emosConfP || write != emosConfP {
		t.Errorf("emos: read %q write %q, want both %q", read, write, emosConfP)
	}

	// The only case where the two differ: read what the supplicant runs from,
	// write where FireOS 6 cannot clobber.
	onBase(t, platform.EmOS, "ctrl_interface=x\n", "")
	read, write := confPaths()
	if read != androidConfP {
		t.Errorf("migrated device: read %q, want %q — a change must back up "+
			"the conf actually in use", read, androidConfP)
	}
	if write != emosConfP {
		t.Errorf("migrated device: write %q, want %q", write, emosConfP)
	}

	// Neither present: an emOS device nobody has configured. Write ours.
	onBase(t, platform.EmOS, "", "")
	if _, write := confPaths(); write != emosConfP {
		t.Errorf("unconfigured emos: write %q, want %q", write, emosConfP)
	}
}

func TestBackupSitsBesideTheConfItBacksUp(t *testing.T) {
	// Same file on FireOS, so an upgrade has nothing to find twice.
	onBase(t, platform.FireOS, "ctrl_interface=x\n", "")
	if backupPath() != legacyBackupPath() {
		t.Errorf("fireos: backup %q and legacy %q should be the same path",
			backupPath(), legacyBackupPath())
	}

	// On emOS it moves into our namespace; RecoverIfPending reads both.
	onBase(t, platform.EmOS, "", "ctrl_interface=x\n")
	if got, want := backupPath(), emosConfP+".echomuse-bak"; got != want {
		t.Errorf("emos: backup %q, want %q", got, want)
	}
	if got, want := legacyBackupPath(), androidConfP+".echomuse-bak"; got != want {
		t.Errorf("emos: legacy backup %q, want %q", got, want)
	}
}

func TestComposeConfKeepsTheSocketWhereItWas(t *testing.T) {
	// A constant here would move the socket out from under init's nudge and
	// em-wifi, and nothing in that failure names composeConf.
	onBase(t, platform.EmOS, "ctrl_interface="+androidDir+"\n", "")
	conf := composeConf([]byte("net"), "12345678")
	if !strings.Contains(conf, "ctrl_interface="+androidDir+"\n") {
		t.Errorf("composeConf dropped the socket directory in use:\n%s", conf)
	}

	onBase(t, platform.EmOS, "", "ctrl_interface="+emosDir+"\n")
	if conf := composeConf([]byte("net"), "12345678"); !strings.Contains(conf, "ctrl_interface="+emosDir+"\n") {
		t.Errorf("composeConf dropped emOS's socket directory:\n%s", conf)
	}
}

func TestComposeConfOmitsWpsAndP2pOnEmos(t *testing.T) {
	// Our hostap is built without CONFIG_WPS or CONFIG_P2P, so these are fields
	// it cannot use. The patch that tolerates them is for confs FireOS 6 left
	// behind, not a licence to write dead lines.
	unsupported := []string{
		"driver_param=", "device_name=", "manufacturer=", "model_name=",
		"model_number=", "serial_number=", "device_type=", "os_version=",
		"config_methods=", "p2p_no_group_iface=", "external_sim=",
		"wowlan_triggers=",
	}

	onBase(t, platform.EmOS, "", "ctrl_interface="+emosDir+"\n")
	conf := composeConf([]byte("net"), "12345678")
	for _, f := range unsupported {
		if strings.Contains(conf, f) {
			t.Errorf("emos conf carries %q, which our supplicant cannot use:\n%s", f, conf)
		}
	}
	// The parts that must survive the trim.
	for _, want := range []string{"update_config=1", "ssid=\"net\"", "psk=\"12345678\"", "key_mgmt=WPA-PSK"} {
		if !strings.Contains(conf, want) {
			t.Errorf("emos conf is missing %q:\n%s", want, conf)
		}
	}

	// FireOS keeps the wizard's template; the framework populates those.
	onBase(t, platform.FireOS, "ctrl_interface="+androidDir+"\n", "")
	conf = composeConf([]byte("net"), "12345678")
	for _, f := range unsupported {
		if !strings.Contains(conf, f) {
			t.Errorf("fireos conf lost %q from the wizard's template:\n%s", f, conf)
		}
	}
}

func TestComposeConfOpenNetwork(t *testing.T) {
	onBase(t, platform.EmOS, "", "ctrl_interface="+emosDir+"\n")
	conf := composeConf([]byte("open"), "")
	if !strings.Contains(conf, "key_mgmt=NONE") {
		t.Errorf("an empty psk must produce an open network:\n%s", conf)
	}
	if strings.Contains(conf, "psk=") {
		t.Errorf("an open network must carry no psk:\n%s", conf)
	}
}

// A network that beaconed at setup may be hidden later; without scan_ssid=1
// the supplicant never probes for it and the Echo stays off the air.
func TestComposeConfProbesForHiddenNetworks(t *testing.T) {
	onBase(t, platform.EmOS, "", "ctrl_interface="+emosDir+"\n")
	for _, psk := range []string{"12345678", ""} {
		if conf := composeConf([]byte("net"), psk); !strings.Contains(conf, "\tscan_ssid=1\n") {
			t.Errorf("psk %q: no scan_ssid=1:\n%s", psk, conf)
		}
	}
}

// The MT8163 driver reports WoWLAN as enabled, so hostap 2.10 ends without a
// deauth unless wowlan_disconnect_on_deinit is set, and the stale link it
// leaves refuses the next supplicant's PTK for minutes. Our supplicant gets
// the field; Amazon's, which may predate it, never does.
func TestEmosConfLeavesOnDeinitOnlyForOurSupplicant(t *testing.T) {
	const line = "\nwowlan_disconnect_on_deinit=1\n"
	for _, tc := range []struct {
		name    string
		base    string
		ownSupp bool
		want    bool
	}{
		{"emOS with its own supplicant", platform.EmOS, true, true},
		{"emOS on a FireOS 5 image, Amazon's supplicant", platform.EmOS, false, false},
		{"FireOS", platform.FireOS, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onBase(t, tc.base, "ctrl_interface="+androidDir+"\n", "ctrl_interface="+emosDir+"\n")
			supp := filepath.Join(t.TempDir(), "wpa_supplicant")
			if tc.ownSupp {
				if err := os.WriteFile(supp, []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				// ownSupplicant reads the exec bit; WriteFile's is umasked.
				if err := os.Chmod(supp, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			old, oldLocal := emosSuppP, dataLocalSuppP
			t.Cleanup(func() { emosSuppP, dataLocalSuppP = old, oldLocal })
			emosSuppP = supp
			dataLocalSuppP = supp + ".other"

			conf := composeConf([]byte("net"), "12345678")
			if got := strings.Contains(conf, line); got != tc.want {
				t.Errorf("wowlan_disconnect_on_deinit present=%v, want %v:\n%s", got, tc.want, conf)
			}
			if tc.want && strings.Index(conf, line) > strings.Index(conf, "network={") {
				t.Errorf("the field is global and must come before the network block:\n%s", conf)
			}
		})
	}
}

// Which supplicant init will start decides the conf's mode, and init now tries
// TWO of our paths before Amazon's: /sbin/wpa_supplicant from the ramdisk and
// /data/local/bin/wpa_supplicant from a hand-provisioned image. The RS03QR
// carries only the second (2026-12-04), so a check of /sbin alone answered
// "Amazon's" while init was starting ours — the two halves have to agree or the
// conf is written for a binary that does not run.
//
// The mode column is the exec bit, not decoration: init selects with
// access(X_OK), so a 0644 supplicant is one it will never start and this must
// answer "Amazon's" for it. See TestOwnSupplicantRequiresExecBit for the same
// fact asserted on the predicate alone, and the "present but not executable"
// cases in emos/init/suppcheck.c (:144-179, which were :120-135 before the
// wpa_cli cases landed) for the C half of the pair.
func TestConfModeFollowsEitherSupplicantPath(t *testing.T) {
	const (
		absent     = os.FileMode(0)
		executable = os.FileMode(0o755)
		noExec     = os.FileMode(0o644)
	)
	for _, tc := range []struct {
		name      string
		sbin      os.FileMode // /sbin/wpa_supplicant, the ramdisk
		dataLocal os.FileMode // /data/local/bin/wpa_supplicant, the payload
		wantMode  os.FileMode
		wantOwned bool
	}{
		{"emOS, only data-local: ours runs", absent, executable, 0o600, false},
		{"emOS, sbin: ours runs, unchanged", executable, absent, 0o600, false},
		{"emOS, both: ours runs", executable, executable, 0o600, false},
		// An image where the payload arrived without its chmod. init starts
		// Amazon's, so the conf has to be readable by AID_WIFI.
		{"emOS, data-local present but not executable: Amazon's runs", absent, noExec, 0o660, true},
		{"emOS, sbin present but not executable: Amazon's runs", noExec, absent, 0o660, true},
		{"emOS, neither: Amazon's, unchanged", absent, absent, 0o660, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			sbin := filepath.Join(dir, "sbin", "wpa_supplicant")
			dataLocal := filepath.Join(dir, "data", "local", "bin", "wpa_supplicant")
			for path, perm := range map[string]os.FileMode{sbin: tc.sbin, dataLocal: tc.dataLocal} {
				if perm == absent {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"), perm); err != nil {
					t.Fatal(err)
				}
				// WriteFile's perm is filtered by the umask, and this case is
				// ABOUT the mode: set it outright so a host with an unusual
				// umask cannot turn 0755 into 0755-and-no-exec.
				if err := os.Chmod(path, perm); err != nil {
					t.Fatal(err)
				}
			}
			oldSbin, oldLocal := emosSuppP, dataLocalSuppP
			t.Cleanup(func() { emosSuppP, dataLocalSuppP = oldSbin, oldLocal })
			emosSuppP, dataLocalSuppP = sbin, dataLocal

			mode, owned := confMode()
			if mode != tc.wantMode || owned != tc.wantOwned {
				t.Errorf("confMode() = (%#o, %v), want (%#o, %v)",
					mode, owned, tc.wantMode, tc.wantOwned)
			}
			// "wifiOwned" means Amazon's supplicant is the one that runs,
			// so ownSupplicant must answer the opposite of it.
			if got := ownSupplicant(); got != !tc.wantOwned {
				t.Errorf("ownSupplicant() = %v, want %v", got, !tc.wantOwned)
			}
		})
	}
}

// The predicate itself, without confMode in the way: present AND executable at
// either of init's two paths, exactly as first_exec() decides with
// access(X_OK) (emos/init/init.c:1677-1683).
//
// The 0644 rows are the defect this test exists for. `adb push` sets no exec
// bit (README.md's payload copy), and a /data/local/bin/wpa_supplicant left at
// 0644 made this answer "ours" — so the conf went down 0600 root-owned while
// init started Amazon's, which drops to uid 1010 and cannot read it. The device
// then boots with no network and no way in but a cable (EFF, 2026-09-20).
// init's side of the same rule is pinned by the two "not executable" cases at
// emos/init/suppcheck.c:144-179 (sbin and data-local, both 0644 → Amazon's), so
// the two halves cannot drift apart in silence again — that asymmetry is why
// the Go half survived a green run.
func TestOwnSupplicantRequiresExecBit(t *testing.T) {
	type file struct {
		mode os.FileMode // 0 = absent
		dir  bool        // a directory where the binary belongs
	}
	for _, tc := range []struct {
		name      string
		sbin      file
		dataLocal file
		want      bool
	}{
		{"sbin executable", file{mode: 0o755}, file{}, true},
		{"sbin 0644", file{mode: 0o644}, file{}, false},
		{"data-local executable", file{}, file{mode: 0o755}, true},
		{"data-local 0644", file{}, file{mode: 0o644}, false},
		{"both 0644", file{mode: 0o644}, file{mode: 0o644}, false},
		{"neither present", file{}, file{}, false},
		// os.Stat succeeds on a directory; exec on one does not.
		{"data-local is a directory", file{}, file{mode: 0o755, dir: true}, false},
		{"sbin is a directory", file{mode: 0o755, dir: true}, file{}, false},
		// One byte of the triple is enough: init asks for any exec bit, and
		// a group-only 0750 is a real layout on a shared /data.
		{"sbin 0711", file{mode: 0o711}, file{}, true},
		{"data-local 0750", file{}, file{mode: 0o750}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			sbin := filepath.Join(dir, "sbin", "wpa_supplicant")
			dataLocal := filepath.Join(dir, "data", "local", "bin", "wpa_supplicant")
			for path, f := range map[string]file{sbin: tc.sbin, dataLocal: tc.dataLocal} {
				if f.mode == 0 {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if f.dir {
					if err := os.Mkdir(path, f.mode); err != nil {
						t.Fatal(err)
					}
					// Mkdir's perm is filtered by the umask too; the case is
					// about a 0755 DIRECTORY being skipped.
					if err := os.Chmod(path, f.mode); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"), f.mode); err != nil {
					t.Fatal(err)
				}
				// WriteFile's perm is filtered by the umask and this case is
				// ABOUT the mode, so set it outright.
				if err := os.Chmod(path, f.mode); err != nil {
					t.Fatal(err)
				}
			}
			oldSbin, oldLocal := emosSuppP, dataLocalSuppP
			t.Cleanup(func() { emosSuppP, dataLocalSuppP = oldSbin, oldLocal })
			emosSuppP, dataLocalSuppP = sbin, dataLocal

			if got := ownSupplicant(); got != tc.want {
				t.Errorf("ownSupplicant() = %v, want %v", got, tc.want)
			}
		})
	}
}

// The conf we write on emOS has to be readable by whichever supplicant init
// will start, and the two run as different users. Writing it root-only on a
// FireOS 5 image left Amazon's supplicant unable to open it: it exited at
// startup and the device booted with no network at all (EFF, 2026-09-20).
func TestEmosConfIsReadableByTheSupplicantThatReadsIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		// where our supplicant is: "sbin", "data-local" or "" for neither.
		// data-local is the layout on the RS03QR, and the one a /sbin-only
		// check used to read as "Amazon's".
		where     string
		wantMode  os.FileMode
		wantOwned bool // handed to AID_WIFI
	}{
		{"FireOS 5 image: Amazon's supplicant, running as wifi", "", 0o660, true},
		{"FireOS 6 image: emOS's own supplicant in /sbin, running as root", "sbin", 0o600, false},
		{"RS03QR image: emOS's own supplicant in /data/local/bin, running as root", "data-local", 0o600, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onBase(t, platform.EmOS, "", "ctrl_interface="+emosDir+"\n")

			dir := t.TempDir()
			supp := filepath.Join(dir, "sbin", "wpa_supplicant")
			dataLocal := filepath.Join(dir, "data", "local", "bin", "wpa_supplicant")
			present := supp
			if tc.where == "data-local" {
				present = dataLocal
			}
			if tc.where != "" {
				if err := os.MkdirAll(filepath.Dir(present), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(present, []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatalf("writing the stub supplicant: %v", err)
				}
				// WriteFile's perm is masked by the umask, and ownSupplicant
				// now reads the exec bit — so set it rather than assume it.
				if err := os.Chmod(present, 0o755); err != nil {
					t.Fatalf("chmod the stub supplicant: %v", err)
				}
			}
			oldSupp, oldLocal, oldChown := emosSuppP, dataLocalSuppP, chownFile
			t.Cleanup(func() { emosSuppP, dataLocalSuppP, chownFile = oldSupp, oldLocal, oldChown })
			emosSuppP, dataLocalSuppP = supp, dataLocal

			chowned := map[string][2]int{}
			chownFile = func(path string, uid, gid int) error {
				chowned[path] = [2]int{uid, gid}
				return nil
			}

			if err := writeConf("network={\n}\n"); err != nil {
				t.Fatalf("writeConf: %v", err)
			}

			_, path := confPaths()
			st, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat %s: %v", path, err)
			}
			if got := st.Mode().Perm(); got != tc.wantMode {
				t.Errorf("conf mode is %#o, want %#o", got, tc.wantMode)
			}

			owner, ok := chowned[path]
			if tc.wantOwned {
				if !ok || owner != [2]int{aidWifi, aidWifi} {
					t.Errorf("conf was not handed to AID_WIFI: %v (present=%v)", owner, ok)
				}
				// The directory has to allow both traversal and, for
				// save_config from the wizard's WiFi step, writing.
				confDir, err := os.Stat(filepath.Dir(path))
				if err != nil {
					t.Fatalf("stat dir: %v", err)
				}
				if confDir.Mode().Perm()&0o070 != 0o070 {
					t.Errorf("directory mode %#o does not give the wifi group rwx, "+
						"so save_config cannot rewrite the conf", confDir.Mode().Perm())
				}
			} else if ok {
				t.Errorf("root's own supplicant needs no chown, got %v", owner)
			}
		})
	}
}

// #632: a missing directory refused every WiFi change, so the marker's
// directory is made when it is absent.
func TestMarkerIsWrittenWhenItsDirectoryIsMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "local", "etc", "echomuse", "wifi_pending")
	if err := writeMarker(path, []byte(`{"new_ssid":"x"}`)); err != nil {
		t.Fatalf("writeMarker into a missing directory: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != `{"new_ssid":"x"}` {
		t.Fatalf("marker not written: %q, %v", got, err)
	}
	if err := writeMarker(path, []byte("again")); err != nil {
		t.Fatalf("writeMarker into an existing directory: %v", err)
	}
}

// A change in flight across the OTA that moved the marker left it in
// /data/local/tmp. It is still found, and clearing removes both.
func TestTheLegacyMarkerIsFoundAndCleared(t *testing.T) {
	dir := t.TempDir()
	oldM, oldL := markerP, legacyMarkP
	t.Cleanup(func() { markerP, legacyMarkP = oldM, oldL })
	markerP = filepath.Join(dir, "etc", "wifi_pending")
	legacyMarkP = filepath.Join(dir, "tmp", "echomuse_wifi_pending")

	if _, err := readMarker(); err == nil {
		t.Fatal("no marker anywhere, but readMarker found one")
	}
	if err := writeMarker(legacyMarkP, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if mk, err := readMarker(); err != nil || string(mk) != "old" {
		t.Fatalf("legacy marker not found: %q, %v", mk, err)
	}
	if err := writeMarker(markerP, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if mk, _ := readMarker(); string(mk) != "new" {
		t.Fatalf("ours should win over the legacy one, got %q", mk)
	}
	clearMarker()
	for _, p := range []string{markerP, legacyMarkP} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived clearMarker", p)
		}
	}
}
