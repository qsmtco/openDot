package turn

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/wilbowes/EchoMuse/internal/wakeword/ort"
	"github.com/wilbowes/EchoMuse/internal/wakeword/shadow"
)

// sileroName matches the file openSilero looks for beside the wake models.
const sileroName = "silero_vad.onnx"

var (
	vadMu    sync.Mutex
	vadModel *ort.VAD
)

func defaultNewVAD() (vadScorer, error) {
	vadMu.Lock()
	defer vadMu.Unlock()
	if vadModel != nil {
		return vadModel.Stream(), nil
	}
	dir := shadow.Dir()
	model := filepath.Join(dir, sileroName)
	if _, err := os.Stat(model); err != nil {
		return nil, fmt.Errorf("%s not installed", model)
	}
	rt, err := ort.Open(filepath.Join(dir, "libonnxruntime.so"))
	if err != nil {
		return nil, err
	}
	v, err := rt.NewVAD(model, ort.DefaultOptions())
	if err != nil {
		return nil, err
	}
	vadModel = v
	return v.Stream(), nil
}
