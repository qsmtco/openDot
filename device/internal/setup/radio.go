package setup

import (
	"fmt"
	"os"
	"os/exec"
	"time"
)

// Hooks so a test can record the sequence without touching a radio.
var (
	writeRadio = os.WriteFile
	writeConf  = os.WriteFile
	mkdirAll   = os.MkdirAll
	pause      = time.Sleep
	command    = func(name string, args ...string) error {
		return exec.Command(name, args...).Run()
	}
	supplicant = wpaBin
)

// bringAP is the access point that answers on this radio: reset the combo,
// ask it for p2p0, address that interface, and start wpa_supplicant in AP
// mode. The firewall accept for p2p0 is installed by init, next to the
// INPUT DROP policy.
func bringAP(ssid string) error {
	if err := mkdirAll("/data/misc/wifi/ap/ctrl", 0o700); err != nil {
		return err
	}
	if err := writeConf("/run/setup-ap.conf", []byte(APConf(ssid)), 0o600); err != nil {
		return err
	}
	for _, b := range []string{"0", "1", "S"} {
		if err := writeRadio("/dev/wmtWifi", []byte(b+"\n"), 0o200); err != nil {
			return fmt.Errorf("wmtWifi %s: %w", b, err)
		}
		if b == "0" {
			pause(time.Second)
		} else {
			pause(2 * time.Second)
		}
	}
	_ = runIP("link", "set", "wlan0", "down")
	if err := runIP("link", "set", "lo", "up"); err != nil {
		return err
	}
	if err := runIP("link", "set", "p2p0", "up"); err != nil {
		return err
	}
	// Adding the address again is normal when setup mode starts twice.
	_ = runIP("addr", "add", "192.168.4.1/24", "dev", "p2p0")
	bin := supplicant()
	if bin == "" {
		return fmt.Errorf("wpa_supplicant not found")
	}
	return command(bin, "-i", "p2p0", "-D", "nl80211",
		"-c", "/run/setup-ap.conf", "-B")
}

func runIP(args ...string) error {
	if st, err := os.Stat("/sbin/ip"); err == nil && !st.IsDir() {
		return command("/sbin/ip", args...)
	}
	if st, err := os.Stat("/data/local/bin/busybox"); err == nil && !st.IsDir() {
		return command("/data/local/bin/busybox", append([]string{"ip"}, args...)...)
	}
	return command("ip", args...)
}

func wpaBin() string {
	for _, p := range []string{"/data/local/bin/wpa_supplicant", "/sbin/wpa_supplicant"} {
		st, err := os.Stat(p)
		if err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
