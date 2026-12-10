// Package opendot names the files init and the daemon share.
// None of these functions start a supplicant.
package opendot

// Paths are the contract between init and the daemon. init creates the
// /run files. The daemon creates the /data request files.
const (
	SetupMode    = "/run/setup-mode"
	DaemonGo     = "/run/daemon-go"
	JoinRequest  = "/run/join-requested"
	SetupRequest = "/data/opendot/setup.requested"
)

// BiscuitID is Amazon's device_type_id for the Echo Dot 2nd Gen, RS03QR.
const BiscuitID = "A3S5BH2HU6VAYF"

// WakeFiles are the openWakeWord assets the image must carry. The build
// does not download them.
var WakeFiles = []string{
	"melspectrogram.onnx",
	"embedding_model.onnx",
	"libonnxruntime.so",
	"silero_vad.onnx",
	"hey_jarvis_v0.1.onnx",
	"alexa_v0.1.onnx",
	"hey_mycroft_v0.1.onnx",
	"hey_rhasspy_v0.1.onnx",
	"hey_coco.onnx",
}
