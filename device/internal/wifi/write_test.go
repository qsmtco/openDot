package wifi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/platform"
)

func TestWriteStationConfRejectsShortPassphrase(t *testing.T) {
	onBase(t, platform.EmOS, "", "")
	ownSupplicantForTest(t)
	err := WriteStationConf([]byte("home"), "short")
	if err == nil {
		t.Fatal("7-character passphrase was accepted")
	}
	if !strings.Contains(err.Error(), "8–63") && !strings.Contains(err.Error(), "8-63") {
		t.Fatalf("error %q", err)
	}
}

func TestWriteStationConfWritesScanSSID(t *testing.T) {
	onBase(t, platform.EmOS, "", "")
	ownSupplicantForTest(t)
	if err := WriteStationConf([]byte("home"), "password"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(emosConfP)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, "scan_ssid=1") {
		t.Fatalf("missing scan_ssid: %s", got)
	}
	if !strings.Contains(got, "key_mgmt=WPA-PSK") {
		t.Fatalf("missing key_mgmt: %s", got)
	}
	if !strings.Contains(got, `ssid="home"`) {
		t.Fatalf("ssid: %s", got)
	}
	if strings.Contains(got, "Change(") {
		t.Fatal("conf mentions Change")
	}
}

func TestWriteStationConfOpenNetwork(t *testing.T) {
	onBase(t, platform.EmOS, "", "")
	ownSupplicantForTest(t)
	if err := WriteStationConf([]byte("open"), ""); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(emosConfP)
	if !strings.Contains(string(b), "key_mgmt=NONE") {
		t.Fatalf("%s", b)
	}
}

func TestWriteStationConfRejectsLongSSID(t *testing.T) {
	onBase(t, platform.EmOS, "", "")
	ownSupplicantForTest(t)
	ssid := make([]byte, 33)
	for i := range ssid {
		ssid[i] = 'a'
	}
	err := WriteStationConf(ssid, "password")
	if err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatalf("err %v", err)
	}
}

func ownSupplicantForTest(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "wpa_supplicant")
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := emosSuppP
	emosSuppP = path
	t.Cleanup(func() { emosSuppP = old })
}
