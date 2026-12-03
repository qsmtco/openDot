package opendot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wilbowes/EchoMuse/pkg/board"
)

func TestRS03QRIsBiscuit(t *testing.T) {
	root := t.TempDir()
	id := filepath.Join(root, "proc/idme/device_type_id")
	if err := os.MkdirAll(filepath.Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(id, []byte("A3S5BH2HU6VAYF\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := board.Detect(root)
	if b == nil || b.ID != "biscuit" || b.DeviceTypeID != BiscuitID {
		t.Fatalf("RS03QR id: %#v", b)
	}
	if err := os.WriteFile(id, []byte("A32DOYMUN6DTXA\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := board.Detect(root)
	if d == nil || d.ID == "biscuit" {
		t.Fatalf("donut must not be biscuit: %#v", d)
	}
	if board.IDOf(nil) != "unknown" {
		t.Fatal("nil board")
	}
}

func TestWakePayloadRefusesAMissingFile(t *testing.T) {
	dir := t.TempDir()
	missing, err := MissingWakeFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != len(WakeFiles) {
		t.Fatalf("missing %d, want %d", len(missing), len(WakeFiles))
	}
	for _, name := range WakeFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	missing, err = MissingWakeFiles(dir)
	if err != nil || len(missing) != 0 {
		t.Fatalf("complete dir: %v %v", missing, err)
	}
	if err := os.Remove(filepath.Join(dir, "silero_vad.onnx")); err != nil {
		t.Fatal(err)
	}
	missing, err = MissingWakeFiles(dir)
	if err != nil || len(missing) != 1 || missing[0] != "silero_vad.onnx" {
		t.Fatalf("one gone: %v %v", missing, err)
	}
	if _, err := MissingWakeFiles("  "); err == nil {
		t.Fatal("blank directory was accepted")
	}
}

func TestBootPaths(t *testing.T) {
	if SetupMode != "/run/setup-mode" || DaemonGo != "/run/daemon-go" {
		t.Fatal(SetupMode, DaemonGo)
	}
	if JoinRequest != "/run/join-requested" || SetupRequest != "/data/opendot/setup.requested" {
		t.Fatal(JoinRequest, SetupRequest)
	}
}
