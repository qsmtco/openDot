package turn

import (
	"time"

	"github.com/wilbowes/EchoMuse/internal/wakeword/shadow"
)

func defaultOpenWake(model string, thr float32, onCross func(float32, float32, time.Time)) (Scorer, error) {
	return shadow.Open(model, thr, onCross)
}
