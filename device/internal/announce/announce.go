// Package announce renders and plays openDot's offline spoken IPv4 address
// announcements from embedded 24 kHz 16-bit mono WAV clips.
//
// No cloud TTS or network connection is ever used: the twelve pre-recorded
// clips (digits 0-9, "dot", and "I'm online. My address is") are compiled into
// the daemon binary via embed.FS, stitched with human-writeable pauses, and
// mixed post-volume through PcmSpeaker's cue path at a fixed setup loudness.
package announce

import (
	"context"
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
	"github.com/wilbowes/EchoMuse/internal/mdns"
)

//go:embed clips/*.wav
var clipFS embed.FS

const (
	ClipSampleRate     = 24000
	OutputSampleRate   = 48000
	MaxClipBudgetBytes = 512 * 1024

	PostIntroGap  = 500 * time.Millisecond
	IntraOctetGap = 150 * time.Millisecond
	DotGap        = 350 * time.Millisecond
	InterPassGap  = 1000 * time.Millisecond
	RepeatPasses  = 2

	// SetupPeakDBFS is the fixed post-volume peak level in dBFS used for spoken
	// IP playback so the address is clearly audible across a room regardless of
	// the user's media volume setting (0..127), without blasting at 0 dBFS.
	SetupPeakDBFS = -12.0
)

// SegmentKind identifies a spoken clip or timed silence in a stitched pass.
type SegmentKind string

const (
	SegIntro   SegmentKind = "intro"
	SegDot     SegmentKind = "dot"
	SegZero    SegmentKind = "zero"
	SegOne     SegmentKind = "one"
	SegTwo     SegmentKind = "two"
	SegThree   SegmentKind = "three"
	SegFour    SegmentKind = "four"
	SegFive    SegmentKind = "five"
	SegSix     SegmentKind = "six"
	SegSeven   SegmentKind = "seven"
	SegEight   SegmentKind = "eight"
	SegNine    SegmentKind = "nine"
	SegSilence SegmentKind = "silence"
)

// Segment is one atomic element of a spoken IPv4 pass.
type Segment struct {
	Kind     SegmentKind
	Duration time.Duration // populated when Kind == SegSilence
}

var digitSegments = [10]SegmentKind{
	SegZero, SegOne, SegTwo, SegThree, SegFour,
	SegFive, SegSix, SegSeven, SegEight, SegNine,
}

var requiredClipNames = []SegmentKind{
	SegZero, SegOne, SegTwo, SegThree, SegFour,
	SegFive, SegSix, SegSeven, SegEight, SegNine,
	SegDot, SegIntro,
}

type clipLibrary struct {
	once       sync.Once
	clips      map[SegmentKind][]int16
	totalBytes int
	loadErr    error
}

var defaultClips clipLibrary

func loadLibrary() (map[SegmentKind][]int16, int, error) {
	defaultClips.once.Do(func() {
		clips := make(map[SegmentKind][]int16, len(requiredClipNames))
		total := 0
		entries, err := fs.ReadDir(clipFS, "clips")
		if err != nil {
			defaultClips.loadErr = fmt.Errorf("read embedded clips dir: %w", err)
			return
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".wav") {
				continue
			}
			raw, err := clipFS.ReadFile("clips/" + ent.Name())
			if err != nil {
				defaultClips.loadErr = fmt.Errorf("read clip %s: %w", ent.Name(), err)
				return
			}
			total += len(raw)
			samples, rate, err := decodeMonoPCM16WAV(raw)
			if err != nil {
				defaultClips.loadErr = fmt.Errorf("decode clip %s: %w", ent.Name(), err)
				return
			}
			if rate != ClipSampleRate {
				defaultClips.loadErr = fmt.Errorf("clip %s sample rate %d != %d", ent.Name(), rate, ClipSampleRate)
				return
			}
			name := SegmentKind(strings.TrimSuffix(ent.Name(), ".wav"))
			clips[name] = samples
		}
		for _, req := range requiredClipNames {
			if len(clips[req]) == 0 {
				defaultClips.loadErr = fmt.Errorf("missing or empty embedded clip %q", req)
				return
			}
		}
		if total > MaxClipBudgetBytes {
			defaultClips.loadErr = fmt.Errorf("embedded clips total %d bytes exceeds %d-byte limit", total, MaxClipBudgetBytes)
			return
		}
		defaultClips.clips = clips
		defaultClips.totalBytes = total
	})
	return defaultClips.clips, defaultClips.totalBytes, defaultClips.loadErr
}

// EmbeddedClipBytes returns the total byte size of all embedded WAV files and
// validates every clip header against the 512 KB budget.
func EmbeddedClipBytes() (int, error) {
	_, total, err := loadLibrary()
	return total, err
}

func decodeMonoPCM16WAV(data []byte) ([]int16, int, error) {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, 0, errors.New("invalid RIFF/WAVE header")
	}
	offset := 12
	var (
		audioFormat   uint16
		numChannels   uint16
		sampleRate    uint32
		bitsPerSample uint16
		sawFmt        bool
		pcmBytes      []byte
	)
	for offset+8 <= len(data) {
		chunkID := string(data[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if chunkSize < 0 || offset+chunkSize > len(data) {
			return nil, 0, fmt.Errorf("truncated %q chunk", chunkID)
		}
		chunk := data[offset : offset+chunkSize]
		switch chunkID {
		case "fmt ":
			if len(chunk) < 16 {
				return nil, 0, errors.New("short fmt chunk")
			}
			audioFormat = binary.LittleEndian.Uint16(chunk[0:2])
			numChannels = binary.LittleEndian.Uint16(chunk[2:4])
			sampleRate = binary.LittleEndian.Uint32(chunk[4:8])
			bitsPerSample = binary.LittleEndian.Uint16(chunk[14:16])
			sawFmt = true
		case "data":
			pcmBytes = chunk
		}
		offset += chunkSize
		if chunkSize%2 == 1 && offset < len(data) {
			offset++
		}
	}
	if !sawFmt {
		return nil, 0, errors.New("missing fmt chunk")
	}
	if audioFormat != 1 || numChannels != 1 || bitsPerSample != 16 {
		return nil, 0, fmt.Errorf("unsupported WAV format=%d channels=%d bits=%d (want PCM16 mono)",
			audioFormat, numChannels, bitsPerSample)
	}
	if len(pcmBytes) < 2 || len(pcmBytes)%2 != 0 {
		return nil, 0, errors.New("invalid PCM16 data length")
	}
	samples := make([]int16, len(pcmBytes)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(pcmBytes[i*2 : i*2+2]))
	}
	return samples, int(sampleRate), nil
}

// ParseStationIPv4 validates that raw is a canonical usable station IPv4
// address (rejecting empty strings, hostnames, IPv6, loopback, APIPA, and the
// 192.168.4.1 setup hotspot address) and returns its canonical dotted string.
func ParseStationIPv4(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("empty IP address")
	}
	if strings.Contains(trimmed, ":") {
		return "", fmt.Errorf("IPv6 address %q is not supported for spoken IPv4", trimmed)
	}
	ip := net.ParseIP(trimmed)
	if ip == nil {
		return "", fmt.Errorf("invalid IPv4 address %q", trimmed)
	}
	if !mdns.IsUsableStationIPv4(ip) {
		return "", fmt.Errorf("non-station IPv4 address %q cannot be announced", trimmed)
	}
	return ip.To4().String(), nil
}

// BuildPassSegments returns the exact clip + silence sequence for a single
// spoken pass of ip ("I'm online. My address is" -> 500ms -> octets with 150ms
// intra-digit gaps and 350ms gaps before and after each "dot").
func BuildPassSegments(ip string) ([]Segment, error) {
	canon, err := ParseStationIPv4(ip)
	if err != nil {
		return nil, err
	}
	octets := strings.Split(canon, ".")
	if len(octets) != 4 {
		return nil, fmt.Errorf("unexpected octet count in %q", canon)
	}

	segs := []Segment{
		{Kind: SegIntro},
		{Kind: SegSilence, Duration: PostIntroGap},
	}
	for oi, oct := range octets {
		for di := 0; di < len(oct); di++ {
			ch := oct[di]
			if ch < '0' || ch > '9' {
				return nil, fmt.Errorf("non-digit %q in IPv4 %q", ch, canon)
			}
			if di > 0 {
				segs = append(segs, Segment{Kind: SegSilence, Duration: IntraOctetGap})
			}
			segs = append(segs, Segment{Kind: digitSegments[ch-'0']})
		}
		if oi < len(octets)-1 {
			segs = append(segs,
				Segment{Kind: SegSilence, Duration: DotGap},
				Segment{Kind: SegDot},
				Segment{Kind: SegSilence, Duration: DotGap},
			)
		}
	}
	return segs, nil
}

// StitchPass24k renders one complete pass at 24 kHz mono S16.
func StitchPass24k(ip string) ([]int16, error) {
	segs, err := BuildPassSegments(ip)
	if err != nil {
		return nil, err
	}
	clips, _, err := loadLibrary()
	if err != nil {
		return nil, err
	}

	totalSamples := 0
	for _, seg := range segs {
		if seg.Kind == SegSilence {
			totalSamples += durationSamples(seg.Duration, ClipSampleRate)
		} else {
			totalSamples += len(clips[seg.Kind])
		}
	}

	out := make([]int16, 0, totalSamples)
	for _, seg := range segs {
		if seg.Kind == SegSilence {
			n := durationSamples(seg.Duration, ClipSampleRate)
			out = append(out, make([]int16, n)...)
		} else {
			out = append(out, clips[seg.Kind]...)
		}
	}
	return out, nil
}

// StitchFullAnnouncement24k renders the complete two-pass announcement (with
// 1000 ms silence between Pass 1 and Pass 2) at 24 kHz mono S16.
func StitchFullAnnouncement24k(ip string) ([]int16, error) {
	pass, err := StitchPass24k(ip)
	if err != nil {
		return nil, err
	}
	gap := durationSamples(InterPassGap, ClipSampleRate)
	out := make([]int16, 0, RepeatPasses*len(pass)+(RepeatPasses-1)*gap)
	for p := 0; p < RepeatPasses; p++ {
		if p > 0 {
			out = append(out, make([]int16, gap)...)
		}
		out = append(out, pass...)
	}
	return out, nil
}

// RenderPassCue48k converts one 24 kHz pass into 48 kHz mono float64 samples
// scaled in S16 units (±32768) to SetupPeakDBFS for PcmSpeaker.PlayCueToken.
func RenderPassCue48k(ip string) ([]float64, error) {
	pcm24, err := StitchPass24k(ip)
	if err != nil {
		return nil, err
	}
	return upsample2xToCue48k(pcm24, SetupPeakDBFS), nil
}

func upsample2xToCue48k(pcm24 []int16, targetPeakDBFS float64) []float64 {
	if len(pcm24) == 0 {
		return nil
	}
	rawPeak := 0.0
	for _, s := range pcm24 {
		v := math.Abs(float64(s))
		if v > rawPeak {
			rawPeak = v
		}
	}
	scale := 1.0
	if rawPeak > 0 {
		desiredPeak := math.Pow(10, targetPeakDBFS/20.0) * 32768.0
		scale = desiredPeak / rawPeak
	}

	out := make([]float64, len(pcm24)*2)
	for i := 0; i < len(pcm24); i++ {
		cur := float64(pcm24[i]) * scale
		next := cur
		if i+1 < len(pcm24) {
			next = float64(pcm24[i+1]) * scale
		}
		out[i*2] = cur
		out[i*2+1] = 0.5 * (cur + next)
	}
	return out
}

func durationSamples(d time.Duration, rate int) int {
	return int((d*time.Duration(rate) + time.Second/2) / time.Second)
}

// CuePlayer matches PcmSpeaker's post-volume sequence-token cue API.
type CuePlayer interface {
	PlayCueToken(samples []float64) uint64
	CueActive(token uint64) bool
	StopCue(token uint64)
}

// Config configures the background spoken-IP Announcer.
type Config struct {
	Player        CuePlayer
	CurrentIP     func() (string, bool)
	TurnBusy      func() bool
	VoiceActive   func() bool
	PollInterval  time.Duration
	InterPassWait time.Duration
}

// Announcer serializes spoken-IP triggers, defers while a voice turn is active,
// re-reads the live station IPv4 right before speaking, and yields cleanly if
// a voice turn starts mid-announcement.
type Announcer struct {
	cfg Config

	mu        sync.Mutex
	pending   bool
	lastWhy   string
	wakeCh    chan struct{}
	cancelFn  context.CancelFunc
	doneCh    chan struct{}
	speakHook func(ip, reason string, passesCompleted int) // test observer
}

// New constructs an Announcer with safe defaults for any omitted callbacks.
func New(cfg Config) *Announcer {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 30 * time.Millisecond
	}
	if cfg.InterPassWait <= 0 {
		cfg.InterPassWait = InterPassGap
	}
	if cfg.TurnBusy == nil {
		cfg.TurnBusy = func() bool { return false }
	}
	if cfg.VoiceActive == nil {
		cfg.VoiceActive = func() bool { return false }
	}
	if cfg.CurrentIP == nil {
		cfg.CurrentIP = func() (string, bool) { return "", false }
	}
	return &Announcer{
		cfg:    cfg,
		wakeCh: make(chan struct{}, 1),
	}
}

// Start runs the background announcer worker until ctx is cancelled.
func (a *Announcer) Start(parent context.Context) {
	a.mu.Lock()
	if a.cancelFn != nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	a.cancelFn = cancel
	a.doneCh = done
	a.mu.Unlock()

	go func() {
		defer close(done)
		a.loop(ctx)
	}()
}

// Shutdown stops the announcer and cancels any in-flight spoken cue.
func (a *Announcer) Shutdown() {
	a.mu.Lock()
	cancel := a.cancelFn
	done := a.doneCh
	a.cancelFn = nil
	a.mu.Unlock()

	if cancel == nil {
		return
	}
	cancel()
	if done != nil {
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
}

// Trigger queues a spoken-IP announcement and returns immediately without
// blocking the caller (HTTP handler, button callback, or mDNS hook).
func (a *Announcer) Trigger(reason string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	a.pending = true
	if reason != "" {
		a.lastWhy = reason
	}
	a.mu.Unlock()

	select {
	case a.wakeCh <- struct{}{}:
	default:
	}
	return true
}

func (a *Announcer) voiceBusy() bool {
	return a.cfg.TurnBusy() || a.cfg.VoiceActive()
}

func (a *Announcer) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.wakeCh:
		}

		for {
			a.mu.Lock()
			hasPending := a.pending
			reason := a.lastWhy
			a.pending = false
			a.mu.Unlock()

			if !hasPending {
				break
			}
			a.runOneAnnouncement(ctx, reason)
			if ctx.Err() != nil {
				return
			}
		}
	}
}

func (a *Announcer) runOneAnnouncement(ctx context.Context, reason string) {
	// R4.9: If a voice turn or TTS playback is active, wait until idle.
	for a.voiceBusy() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.cfg.PollInterval):
		}
	}

	// R4.11: Always re-read wlan0's current IPv4 at speak time, never a cached IP.
	rawIP, ok := a.cfg.CurrentIP()
	if !ok {
		log.Printf("[announce] skipping (%s): no usable station IPv4", reason)
		return
	}
	canonIP, err := ParseStationIPv4(rawIP)
	if err != nil {
		log.Printf("[announce] skipping (%s): %v", reason, err)
		return
	}
	if a.cfg.Player == nil {
		log.Printf("[announce] audio player unavailable (%s); address is %s", reason, canonIP)
		if a.speakHook != nil {
			a.speakHook(canonIP, reason, 0)
		}
		return
	}

	passSamples, err := RenderPassCue48k(canonIP)
	if err != nil {
		log.Printf("[announce] render error for %s: %v", canonIP, err)
		return
	}

	log.Printf("[announce] speaking IP %s (%s)", canonIP, reason)
	completed := 0
	for pass := 0; pass < RepeatPasses; pass++ {
		if pass > 0 {
			if !a.waitIdleOrPreempt(ctx, a.cfg.InterPassWait) {
				log.Printf("[announce] preempted between passes (%s)", canonIP)
				break
			}
		}
		if a.voiceBusy() {
			log.Printf("[announce] preempted before pass %d (%s)", pass+1, canonIP)
			break
		}
		tok := a.cfg.Player.PlayCueToken(passSamples)
		preempted := false
		for a.cfg.Player.CueActive(tok) {
			if ctx.Err() != nil || a.voiceBusy() {
				a.cfg.Player.StopCue(tok)
				preempted = true
				break
			}
			select {
			case <-ctx.Done():
				a.cfg.Player.StopCue(tok)
				return
			case <-time.After(a.cfg.PollInterval):
			}
		}
		if preempted {
			log.Printf("[announce] cut cleanly during pass %d for voice turn", pass+1)
			break
		}
		completed++
	}

	if a.speakHook != nil {
		a.speakHook(canonIP, reason, completed)
	}
}

func (a *Announcer) waitIdleOrPreempt(ctx context.Context, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if a.voiceBusy() {
			return false
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return true
		}
		step := a.cfg.PollInterval
		if rem < step {
			step = rem
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(step):
		}
	}
}

// MarkFirstJoinPending persists a small marker file when the user submits Wi-Fi
// credentials in setup mode so the Dot speaks its IP once after joining the
// home network (surviving a supervisor restart, while staying silent on routine
// reboots or failed joins that fall back to setup mode).
func MarkFirstJoinPending(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(path, []byte("1\n"), 0o600)
}

// ConsumeFirstJoinPending atomically checks and removes the first-join pending
// marker, returning true if an automatic first-join IP announcement is due.
func ConsumeFirstJoinPending(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	if _, err := os.Stat(path); err != nil {
		return false
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("[announce] remove pending marker %s: %v", path, err)
	}
	return true
}
