package announce

import (
	"context"
	"encoding/binary"
	"math"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeCuePlayer struct {
	mu          sync.Mutex
	seq         uint64
	activeToken uint64
	holdActive  bool
	plays       int
	stops       int
	lastSamples []float64
	startedCh   chan uint64
}

func newFakeCuePlayer(holdActive bool) *fakeCuePlayer {
	return &fakeCuePlayer{
		holdActive: holdActive,
		startedCh:  make(chan uint64, 8),
	}
}

func (f *fakeCuePlayer) PlayCueToken(samples []float64) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.plays++
	f.lastSamples = samples
	if f.holdActive {
		f.activeToken = f.seq
	} else {
		f.activeToken = 0
	}
	select {
	case f.startedCh <- f.seq:
	default:
	}
	return f.seq
}

func (f *fakeCuePlayer) CueActive(token uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return token != 0 && f.activeToken == token
}

func (f *fakeCuePlayer) StopCue(token uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	if f.activeToken == token {
		f.activeToken = 0
	}
}

func (f *fakeCuePlayer) finishCurrent() {
	f.mu.Lock()
	f.activeToken = 0
	f.mu.Unlock()
}

func (f *fakeCuePlayer) stats() (plays, stops int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.plays, f.stops
}

func TestEmbeddedClipsBudgetAndWAVIntegrity(t *testing.T) {
	total, err := EmbeddedClipBytes()
	if err != nil {
		t.Fatalf("EmbeddedClipBytes: %v", err)
	}
	if total <= 0 || total > MaxClipBudgetBytes {
		t.Fatalf("embedded clip bytes = %d, want (0, %d]", total, MaxClipBudgetBytes)
	}

	clips, _, err := loadLibrary()
	if err != nil {
		t.Fatalf("loadLibrary: %v", err)
	}
	if len(clips) != 12 {
		t.Fatalf("loaded %d clips, want 12", len(clips))
	}

	// Verify leading/trailing silence on every clip is <= 30 ms (720 samples @ 24 kHz).
	maxPadSamples := int(0.030 * ClipSampleRate)
	for name, samples := range clips {
		firstAudible := -1
		lastAudible := -1
		for i, s := range samples {
			if s > 200 || s < -200 {
				if firstAudible == -1 {
					firstAudible = i
				}
				lastAudible = i
			}
		}
		if firstAudible < 0 {
			t.Fatalf("clip %q is silent", name)
		}
		tail := len(samples) - 1 - lastAudible
		if firstAudible > maxPadSamples || tail > maxPadSamples {
			t.Fatalf("clip %q leading=%d trailing=%d samples exceed 30ms (%d)",
				name, firstAudible, tail, maxPadSamples)
		}
	}
}

func TestBuildPassSegmentsSingleAndMultiDigitOctets(t *testing.T) {
	// Single-digit octets: 10.0.0.5
	gotSingle, err := BuildPassSegments("10.0.0.5")
	if err != nil {
		t.Fatalf("BuildPassSegments(10.0.0.5): %v", err)
	}
	wantSingle := []Segment{
		{Kind: SegIntro},
		{Kind: SegSilence, Duration: PostIntroGap},
		{Kind: SegOne},
		{Kind: SegSilence, Duration: IntraOctetGap},
		{Kind: SegZero},
		{Kind: SegSilence, Duration: DotGap},
		{Kind: SegDot},
		{Kind: SegSilence, Duration: DotGap},
		{Kind: SegZero},
		{Kind: SegSilence, Duration: DotGap},
		{Kind: SegDot},
		{Kind: SegSilence, Duration: DotGap},
		{Kind: SegZero},
		{Kind: SegSilence, Duration: DotGap},
		{Kind: SegDot},
		{Kind: SegSilence, Duration: DotGap},
		{Kind: SegFive},
	}
	if !reflect.DeepEqual(gotSingle, wantSingle) {
		t.Fatalf("10.0.0.5 segments =\n%+v\nwant\n%+v", gotSingle, wantSingle)
	}

	// Multi-digit octets covering all remaining digits: 192.168.34.70 -> check 3,4,6,7,8,9,2
	gotMulti, err := BuildPassSegments("192.168.34.57")
	if err != nil {
		t.Fatalf("BuildPassSegments(192.168.34.57): %v", err)
	}
	dots := 0
	intra := 0
	for _, s := range gotMulti {
		if s.Kind == SegDot {
			dots++
		}
		if s.Kind == SegSilence && s.Duration == IntraOctetGap {
			intra++
		}
	}
	// Octet lengths: 3 ("192" -> 2 intra), 3 ("168" -> 2 intra), 2 ("34" -> 1 intra), 2 ("57" -> 1 intra) = 6 intra gaps, 3 dots.
	if dots != 3 || intra != 6 {
		t.Fatalf("192.168.34.57 dots=%d intra=%d, want dots=3 intra=6", dots, intra)
	}
}

func TestStitchFullAnnouncementSampleCountsAndFixedPeak(t *testing.T) {
	pass, err := StitchPass24k("192.168.100.200")
	if err != nil {
		t.Fatalf("StitchPass24k: %v", err)
	}
	full, err := StitchFullAnnouncement24k("192.168.100.200")
	if err != nil {
		t.Fatalf("StitchFullAnnouncement24k: %v", err)
	}
	wantFullLen := 2*len(pass) + durationSamples(InterPassGap, ClipSampleRate)
	if len(full) != wantFullLen {
		t.Fatalf("full 2-pass len = %d, want %d", len(full), wantFullLen)
	}

	cue48, err := RenderPassCue48k("192.168.100.200")
	if err != nil {
		t.Fatalf("RenderPassCue48k: %v", err)
	}
	if len(cue48) != 2*len(pass) {
		t.Fatalf("cue48 len = %d, want %d", len(cue48), 2*len(pass))
	}

	peak := 0.0
	for _, s := range cue48 {
		if math.Abs(s) > peak {
			peak = math.Abs(s)
		}
	}
	gotDBFS := 20 * math.Log10(peak/32768.0)
	if math.Abs(gotDBFS-SetupPeakDBFS) > 0.25 {
		t.Fatalf("cue48 peak = %.2f dBFS, want %.2f dBFS", gotDBFS, SetupPeakDBFS)
	}
}

func TestInvalidIPv4AndCorruptWAVRejected(t *testing.T) {
	badIPs := []string{
		"",
		"   ",
		"opendot.local",
		"192.168.1",
		"192.168.1.999",
		"fe80::1",
		"2001:db8::42",
		"::ffff:192.168.1.42", // colon notation rejected explicitly
		"127.0.0.1",
		"0.0.0.0",
		"169.254.10.20",
		"224.0.0.251",
		"192.168.4.1", // hotspot self-IP must never be announced
	}
	for _, bad := range badIPs {
		if _, err := BuildPassSegments(bad); err == nil {
			t.Fatalf("BuildPassSegments(%q) succeeded, expected error", bad)
		}
	}

	// Corrupt WAV inputs must fail cleanly without panicking.
	if _, _, err := decodeMonoPCM16WAV([]byte("not-a-wav")); err == nil {
		t.Fatal("expected error on non-WAV bytes")
	}

	// Valid RIFF header but 2 channels (stereo) must be rejected.
	stereo := make([]byte, 48)
	copy(stereo[0:4], "RIFF")
	binary.LittleEndian.PutUint32(stereo[4:8], 40)
	copy(stereo[8:12], "WAVE")
	copy(stereo[12:16], "fmt ")
	binary.LittleEndian.PutUint32(stereo[16:20], 16)
	binary.LittleEndian.PutUint16(stereo[20:22], 1)     // PCM
	binary.LittleEndian.PutUint16(stereo[22:24], 2)     // 2 channels (invalid)
	binary.LittleEndian.PutUint32(stereo[24:28], 24000) // rate
	binary.LittleEndian.PutUint16(stereo[34:36], 16)    // bits
	copy(stereo[36:40], "data")
	binary.LittleEndian.PutUint32(stereo[40:44], 4)
	if _, _, err := decodeMonoPCM16WAV(stereo); err == nil {
		t.Fatal("expected stereo WAV to be rejected")
	}
}

func TestAnnouncerQueuesBehindVoiceTurnAndReReadsLiveIP(t *testing.T) {
	var busy atomic.Bool
	busy.Store(true)

	var ipMu sync.Mutex
	liveIP := "192.168.1.10"

	player := newFakeCuePlayer(false)
	doneCh := make(chan struct {
		ip     string
		passes int
	}, 1)

	ann := New(Config{
		Player: player,
		CurrentIP: func() (string, bool) {
			ipMu.Lock()
			defer ipMu.Unlock()
			return liveIP, true
		},
		TurnBusy:      busy.Load,
		PollInterval:  10 * time.Millisecond,
		InterPassWait: 20 * time.Millisecond,
	})
	ann.speakHook = func(ip, _ string, passes int) {
		doneCh <- struct {
			ip     string
			passes int
		}{ip: ip, passes: passes}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ann.Start(ctx)
	defer ann.Shutdown()

	// Trigger while voice turn is busy; nothing may play yet.
	ann.Trigger("settings-button")
	time.Sleep(40 * time.Millisecond)
	if plays, _ := player.stats(); plays != 0 {
		t.Fatalf("played %d cues while TurnBusy=true, want 0", plays)
	}

	// Simulate DHCP renewal changing wlan0 IP BEFORE the voice turn finishes.
	ipMu.Lock()
	liveIP = "192.168.1.88"
	ipMu.Unlock()
	busy.Store(false)

	select {
	case res := <-doneCh:
		if res.ip != "192.168.1.88" || res.passes != 2 {
			t.Fatalf("got spoken (%q, %d passes), want (192.168.1.88, 2)", res.ip, res.passes)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for queued announcement after turn ended")
	}
	if plays, _ := player.stats(); plays != 2 {
		t.Fatalf("plays = %d, want 2 passes", plays)
	}
}

func TestAnnouncerCutsCleanlyWhenVoiceTurnStartsMidPass(t *testing.T) {
	var busy atomic.Bool
	player := newFakeCuePlayer(true) // hold cue active until explicitly stopped/finished
	doneCh := make(chan int, 1)

	ann := New(Config{
		Player: player,
		CurrentIP: func() (string, bool) {
			return "10.0.0.42", true
		},
		TurnBusy:      busy.Load,
		PollInterval:  10 * time.Millisecond,
		InterPassWait: 50 * time.Millisecond,
	})
	ann.speakHook = func(_, _ string, passes int) {
		doneCh <- passes
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ann.Start(ctx)
	defer ann.Shutdown()

	ann.Trigger("action-button-hold")

	// Wait for Pass 1 to arm on the player, then flip TurnBusy=true mid-pass.
	select {
	case <-player.startedCh:
	case <-time.After(time.Second):
		t.Fatal("Pass 1 did not start")
	}
	busy.Store(true)

	select {
	case passes := <-doneCh:
		if passes != 0 {
			t.Fatalf("completed passes = %d, want 0 after mid-pass preemption", passes)
		}
	case <-time.After(time.Second):
		t.Fatal("announcement did not cut promptly when voice turn started")
	}

	plays, stops := player.stats()
	if plays != 1 || stops != 1 {
		t.Fatalf("plays=%d stops=%d, want plays=1 stops=1 (Pass 2 must not start)", plays, stops)
	}
}

func TestAnnouncerSkipsHotspotAndFirstJoinPendingMarker(t *testing.T) {
	player := newFakeCuePlayer(false)
	ann := New(Config{
		Player: player,
		CurrentIP: func() (string, bool) {
			return "192.168.4.1", true // setup AP fallback must never speak
		},
		PollInterval: 10 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ann.Start(ctx)
	ann.Trigger("hotspot-fallback")
	time.Sleep(40 * time.Millisecond)
	ann.Shutdown()

	if plays, _ := player.stats(); plays != 0 {
		t.Fatalf("hotspot IP 192.168.4.1 triggered %d plays, want 0", plays)
	}

	marker := filepath.Join(t.TempDir(), "opendot", "announce-ip.pending")
	if ConsumeFirstJoinPending(marker) {
		t.Fatal("ConsumeFirstJoinPending returned true before MarkFirstJoinPending")
	}
	if err := MarkFirstJoinPending(marker); err != nil {
		t.Fatalf("MarkFirstJoinPending: %v", err)
	}
	if !ConsumeFirstJoinPending(marker) {
		t.Fatal("ConsumeFirstJoinPending returned false after MarkFirstJoinPending")
	}
	if ConsumeFirstJoinPending(marker) {
		t.Fatal("ConsumeFirstJoinPending returned true a second time (must be one-shot)")
	}
}

func TestClassifyDotButtonShortTapVsLongHoldAndSetupMode(t *testing.T) {
	if got := ClassifyDotButton(true, 3000, false); got != DotActionIgnore {
		t.Fatalf("key-down must be ignored, got %v", got)
	}
	if got := ClassifyDotButton(false, 2500, true); got != DotActionRearmSetup {
		t.Fatalf("setup-mode hold must rearm setup (never speak IP), got %v", got)
	}
	if got := ClassifyDotButton(false, 250, false); got != DotActionStartTurn {
		t.Fatalf("short tap (250ms) must start voice turn, got %v", got)
	}
	if got := ClassifyDotButton(false, SpeakIPHoldMs-1, false); got != DotActionStartTurn {
		t.Fatalf("1999ms press must still start voice turn, got %v", got)
	}
	if got := ClassifyDotButton(false, SpeakIPHoldMs, false); got != DotActionSpeakIP {
		t.Fatalf("2000ms hold must speak IP, got %v", got)
	}
	if got := ClassifyDotButton(false, 4200, false); got != DotActionSpeakIP {
		t.Fatalf("4200ms hold must speak IP, got %v", got)
	}
}

