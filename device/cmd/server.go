package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wilbowes/EchoMuse/internal/aec"
	"github.com/wilbowes/EchoMuse/internal/announce"
	"github.com/wilbowes/EchoMuse/internal/atomicfile"
	"github.com/wilbowes/EchoMuse/internal/bindings/als"
	internalbuttons "github.com/wilbowes/EchoMuse/internal/bindings/buttons"
	"github.com/wilbowes/EchoMuse/internal/bindings/jack"
	"github.com/wilbowes/EchoMuse/internal/bindings/mic"
	"github.com/wilbowes/EchoMuse/internal/bindings/mixer"
	"github.com/wilbowes/EchoMuse/internal/bindings/speaker"
	"github.com/wilbowes/EchoMuse/internal/bluetooth"
	"github.com/wilbowes/EchoMuse/internal/client"
	"github.com/wilbowes/EchoMuse/internal/clock"
	"github.com/wilbowes/EchoMuse/internal/config"
	"github.com/wilbowes/EchoMuse/internal/cue"
	"github.com/wilbowes/EchoMuse/internal/listen"
	"github.com/wilbowes/EchoMuse/internal/mdns"
	"github.com/wilbowes/EchoMuse/internal/memory"
	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/platform"
	"github.com/wilbowes/EchoMuse/internal/server"
	"github.com/wilbowes/EchoMuse/internal/setup"
	"github.com/wilbowes/EchoMuse/internal/turn"
	"github.com/wilbowes/EchoMuse/internal/v2/mem"
	"github.com/wilbowes/EchoMuse/internal/v2/remind"
	v2runtime "github.com/wilbowes/EchoMuse/internal/v2/runtime"
	"github.com/wilbowes/EchoMuse/internal/v2/update"
	"github.com/wilbowes/EchoMuse/internal/wakeword"
	"github.com/wilbowes/EchoMuse/internal/wakeword/shadow"
	"github.com/wilbowes/EchoMuse/internal/wifi"
	"github.com/wilbowes/EchoMuse/pkg/board"
	pkgbuttons "github.com/wilbowes/EchoMuse/pkg/buttons"
	"github.com/wilbowes/EchoMuse/pkg/led"
	pkgmic "github.com/wilbowes/EchoMuse/pkg/mic"
)

const usage = `usage: server [command]

With no command, runs the EchoMuse device daemon (normally started by
start_server.sh, which restarts it; do not run a second copy by hand).

  version         print the firmware version and build time
  platform-init   apply the board's platform settings, for emOS's boot
  board           print the board and where each part was found; changes nothing
  help            this text
`

func main() {
	// Only a bare invocation runs the daemon. `server --version` used to
	// start a second instance in the foreground, fighting the supervised one
	// for the mic and the controller link, so anything unrecognised is
	// refused rather than ignored.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "platform-init":
			os.Exit(platformInit())
		case "board":
			// Read-only, so it is safe beside a running server: what a
			// tester on a new board pastes back (#541).
			layout := board.CurrentLayout()
			fmt.Printf("board: %s\n", board.IDOf(layout.Board))
			for _, n := range layout.Notes {
				fmt.Println(n)
			}
			fmt.Printf("mute led gpio: %q\n", layout.MuteLEDGPIO)
			for _, ls := range layout.LightSensors {
				fmt.Printf("light sensor: %q (%s, %s)\n", ls.Driver, ls.Attr, ls.Bus)
			}
			fmt.Printf("bluetooth hci: %q\n", layout.HCI)
			os.Exit(0)
		case "version", "--version", "-v":
			built := "unknown"
			if sec, err := strconv.ParseInt(client.BuildUnix, 10, 64); err == nil {
				built = time.Unix(sec, 0).UTC().Format(time.RFC3339)
			}
			fmt.Printf("EchoMuse %s (built %s)\n", client.Version, built)
			os.Exit(0)
		case "help", "--help", "-h":
			fmt.Print(usage)
			os.Exit(0)
		default:
			fmt.Fprintf(os.Stderr, "unknown argument %q\n\n%s", os.Args[1], usage)
			os.Exit(2)
		}
	}
	log.SetOutput(os.Stdout)
	log.Printf("EchoMuse %s starting", client.Version)
	// Before anything dials: emOS has no netd for bionic's resolver.
	platform.UseResolverFor(net.DefaultResolver, platform.Base())

	deviceID := client.GetSerialNo()
	log.Printf("Device ID: %s", deviceID)

	// A WiFi change that never got committed (crash/power cycle mid-switch)
	// is rolled back before anything tries to use the network — same
	// self-healing philosophy as the A/B binary slots.
	wifi.RecoverIfPending()

	// Amazon's WiFi Simple Setup daemon (BLE+WiFi provisioning of
	// neighbouring Amazon devices) is useless on a repurposed device and
	// was caught busy-looping at ~50% CPU / 40% sys on one unit (Office,
	// 2026-07-13 — likely retrying the Bluetooth transport the BLE proxy
	// takes over). Same stock-service takeover as `stop mixer` /
	// `stop acebutton` / `stop ledcontroller` in the hardware bindings.
	// Idempotent: a no-op on boots where init never starts it (Lounge).
	exec.Command("stop", "smarthomewifid").Run()

	// Keep a second CPU core online. procfs, so this has to be re-applied on
	// every start — see applyCoreFloor for why the mic pipeline's 160ms
	// deadline makes it worth doing.
	applyCoreFloor()

	// Which board this is, and where each part the bindings open was found
	// (#541). A part found by its old number instead of by name says so here.
	layout := board.CurrentLayout()
	b := board.Current()
	if b == nil || !b.OpenDot {
		log.Printf("[board] %s: openDot runs only on an Echo Dot 2nd Gen (RS03QR)", board.IDOf(b))
		os.Exit(1)
	}
	log.Printf("[board] %s", b.ID)
	for _, n := range layout.Notes {
		log.Printf("[board] %s", n)
	}

	buttonController, err := internalbuttons.NewButtonController()
	if err != nil {
		log.Fatalf("Failed to initialize Button controller: %v", err)
	}

	// A board whose mics this firmware cannot read runs without them as a
	// speaker, rather than exiting into start_server.sh's rollback: no "mic"
	// capability, listen_state degraded with the reason, and the controller
	// starts no turn from the button (em_button.NO_MIC).
	var microphone *mic.PcmMicrophone
	var micIn pkgmic.Microphone
	if m, err := mic.NewMicrophone(); err != nil {
		log.Printf("[mic] %v — running without microphones", err)
		client.SetMicUnavailable("no microphone this firmware can read — speaker only")
	} else {
		microphone = m
		micIn = m
	}

	// The turn path does not run acoustic echo cancellation: capture is
	// stopped while a reply is playing, so the buffer does not contain it.
	// The level tap drives the energy-reactive LED ring ("meter" pattern).
	// The Server doesn't exist yet when the speaker starts its pump loop,
	// so the tap goes through an atomic pointer armed just below.
	var srvPtr atomic.Pointer[server.Server]
	pcmSpeaker, err := speaker.NewPcmSpeaker(nil, func(rms float64) {
		if srv := srvPtr.Load(); srv != nil {
			srv.SetAudioLevel(rms)
		}
	})
	if err != nil {
		log.Fatalf("Failed to initialize PCM Speaker: %v", err)
	}

	s := server.NewServer(buttonController, micIn, pcmSpeaker)
	srvPtr.Store(s)

	// Local duck at the device's own wake crossing, confirmed or released by
	// the controller's duck message (OnDuck below).
	localDuck = speaker.NewLocalDuck(pcmSpeaker.SetDuck, speaker.LocalDuckHold)
	if benchSpeaker != nil {
		benchSpeaker(pcmSpeaker)
	}

	buttonController.SetVolumeCallback(func(direction string) {
		changed := false
		if direction == "up" {
			changed = s.VolumeStepUp()
		} else {
			changed = s.VolumeStepDown()
		}
		// The cue is for the person pressing the physical button. Remote
		// volume changes stay silent, and active voice/music already provides
		// the audible reference this setting exists to supply while idle.
		const playbackTail = 100 * time.Millisecond
		if cue.VolumeButtonPreviewDue(direction, changed, s.VolumeAtMax()) &&
			config.Get().VolumeButtonSoundEnabled() &&
			!pcmSpeaker.VoiceAudible(playbackTail) &&
			!pcmSpeaker.MusicAudible(playbackTail) {
			playVolumeCue(pcmSpeaker, s.VolumeLevel())
		}
	})
	buttonController.SetMuteCallback(func() {
		s.MuteToggle()
	})

	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	// Volume is applied in software by the speaker. SeedVolume honours the
	// first call, so this is the level from the config file, or 100 when
	// the file has no level.
	s.SetVolumeApply(pcmSpeaker.SetVolume)
	s.SeedVolume(opendotcfg.Volume())
	memPath := "/data/opendot/memory.json"
	st, err := memory.Open(memPath)
	if err != nil {
		log.Printf("[memory] %v", err)
		if renErr := atomicfile.Move(memPath, memPath+".bad"); renErr != nil {
			log.Printf("[memory] rename: %v", renErr)
			st = nil
		} else if st, err = memory.Open(memPath); err != nil {
			log.Printf("[memory] reopen: %v", err)
			st = nil
		}
	}
	var asm turn.Assembler
	var sink turn.Sink
	var memSink *memory.Sink
	if st != nil {
		asm = memory.Assembler{Store: st, Cfg: func() (string, bool, int) {
			f := opendotcfg.Read(opendotcfg.Path)
			return f.System, f.MemoryOn, f.RecentTurns
		}}
		memSink = memory.NewSink(st, func() memory.Settings {
			f := opendotcfg.Read(opendotcfg.Path)
			return memory.Settings{
				Token: f.Token, MemoryOn: f.MemoryOn, CleanupOn: f.CleanupOn,
				TranscribeURL: f.TranscribeURL, TranscribeModel: f.TranscribeModel,
				CleanupURL: f.CleanupURL, CleanupModel: f.CleanupModel,
				Streamlined: false,
			}
		})
		sink = memSink
		setup.Bind(s.SetVolume, st)
	} else {
		setup.Bind(s.SetVolume, nil)
	}

	setupPaths := setup.DefaultPaths()
	announcer := announce.New(announce.Config{
		Player: pcmSpeaker,
		CurrentIP: func() (string, bool) {
			return mdns.LiveStationIPv4("wlan0", setupPaths.Mode)
		},
		TurnBusy: turn.Busy,
		VoiceActive: func() bool {
			return pcmSpeaker.VoiceAudible(250 * time.Millisecond)
		},
	})
	announcer.Start(ctx)

	mdnsSvc := mdns.New(mdns.Config{
		InterfaceName: "wlan0",
		MACPath:       setupPaths.MAC,
		SetupModePath: setupPaths.Mode,
		HTTPPort:      80,
		OnOnline: func(_ mdns.Status) {
			if announce.ConsumeFirstJoinPending(setupPaths.AnnouncePending) {
				announcer.Trigger("first-setup-join")
			}
		},
	})
	mdnsSvc.Start(ctx)

	setup.BindDiscovery(
		func() setup.MDNSInfo {
			st := mdnsSvc.Status()
			return setup.MDNSInfo{
				Active:         st.Active,
				UniqueHostname: st.UniqueHostname,
				ShortHostname:  st.ShortHostname,
				ShortClaimed:   st.ShortClaimed,
				IP:             st.IP,
			}
		},
		func() bool {
			return announcer.Trigger("settings-page")
		},
	)

	go func() {
		if err := setup.Run(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[setup] %v", err)
		}
	}()
	go clock.RunBootSync(ctx, func() string {
		return opendotcfg.Current().ToolEndpoint
	})

	// No controller and no data client. The voice loop captures on the
	// device and posts to the configured endpoint. Memory and the settings
	// page are not linked here: an empty config takes the voice defaults,
	// and a present /data/opendot/config.json is read by opendotcfg.Current.
	v2mem := &mem.Store{Dir: "/data/opendot/memory", CorePath: "/data/opendot/CORE.md"}
	_ = mem.Migrate("/data/opendot/CORE.md", "/data/opendot/memory", "/data/opendot/memory.json", "/data/opendot/notes.md", "/data/opendot/memory.md", time.Now())
	if memSink != nil {
		memSink.OnLeave = func(user, assistant string) error {
			line := memory.TurnNote(user, assistant)
			if line == "" {
				return nil
			}
			_, err := v2mem.Append(line, time.Time{})
			return err
		}
		memSink.OnFacts = func(facts []memory.Fact) {
			var entries []mem.Entry
			for _, f := range facts {
				key := strings.TrimSpace(strings.ReplaceAll(f.Key, "\n", " "))
				val := strings.TrimSpace(strings.ReplaceAll(f.Value, "\n", " "))
				val = strings.ReplaceAll(val, " | ", " / ")
				key = strings.ReplaceAll(key, " | ", " / ")
				if key == "" || val == "" {
					continue
				}
				when := f.Updated
				if when.IsZero() {
					when = time.Now()
				}
				entries = append(entries, mem.Entry{Date: when, Text: key + ": " + val, Core: true})
			}
			if err := v2mem.Promote(entries); err != nil {
				log.Printf("[memory] promote: %v", err)
			}
		}
	}
	asm = v2asm{inner: asm, core: v2mem.CoreText}
	up := &update.Client{
		Paths:   update.DevicePaths(),
		Current: func() string { return client.Version },
		Restart: func(string) { _ = syscall.Kill(os.Getpid(), syscall.SIGTERM) },
		Reboot:  func() error { return syscall.Kill(1, syscall.SIGTERM) },
		Runner:  update.DefaultRunner,
		Log:     func(line string) { log.Printf("%s", line) },
	}
	rt := &v2runtime.Runtime{
		ConfigPath: opendotcfg.Path,
		Mem:        v2mem,
		Updates:    up,
		Remind:     &remind.Book{Path: "/data/opendot/reminders.json"},
		AlertsPath: "/data/opendot/dot-alerts.json",
		LogPath:    "/data/opendot/tool.log",
		History: func() []turn.Turn {
			if st == nil {
				return nil
			}
			var hist []turn.Turn
			for _, ex := range st.Turns() {
				hist = append(hist, turn.Turn{Role: "user", Text: ex.User}, turn.Turn{Role: "assistant", Text: ex.Assistant})
			}
			if n := memory.RecallTurns * 2; len(hist) > n {
				hist = hist[len(hist)-n:]
			}
			return hist
		},
		Volume: func(n int) { s.SetVolume(n) },
	}
	wireTools(rt)
	if microphone != nil {
		f := opendotcfg.Read(opendotcfg.Path)
		turn.InstallDefaultAck(opendotcfg.Current())
		setup.RebuildAck = func(f opendotcfg.File) {
			go turn.RebuildAck(f.AsTurn())
		}
		go turn.RunHooks(ctx, microphone, pcmSpeaker, s, opendotcfg.Current, asm, sink, turn.Hooks{
			Decide: rt,
			Follow: turn.FollowCfg{
				Enabled:  true,
				Timeout:  f.FollowTimeout(),
				MaxAge:   f.SessionMaxAge(),
				MaxTurns: f.SessionTurnCap(),
				Live: func() (time.Duration, time.Duration, int) {
					cur := opendotcfg.Read(opendotcfg.Path)
					return cur.FollowTimeout(), cur.SessionMaxAge(), cur.SessionTurnCap()
				},
			},
			Announce: func() string { return up.TakeAnnounce() },
			OnClose:  func(string) { rt.CancelPending() },
			OnBarge:  rt.MarkInterrupted,
		})
		rt.Start(ctx, func() bool { return true }, stationIPv4)
	} else {
		go func() {
			t := time.NewTicker(200 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if err := s.PaintSolid(180, 0, 0); err == nil {
						return
					}
				}
			}
		}()
	}

	_, err = buttonController.SubscribeToButton(func(event pkgbuttons.ButtonClickEvent) {
		log.Printf("Button event: clickType=%d down=%v heldMs=%d", event.ClickType, event.Down, event.HeldMs)
		if event.ClickType != pkgbuttons.DotClick {
			return
		}
		switch announce.ClassifyDotButton(event.Down, event.HeldMs, setup.Active()) {
		case announce.DotActionRearmSetup:
			s.CancelVolumeDisplay()
			setup.Rearm()
		case announce.DotActionSpeakIP:
			s.CancelVolumeDisplay()
			announcer.Trigger("action-button-hold")
		case announce.DotActionStartTurn:
			s.CancelVolumeDisplay()
			turn.Action(ctx)
		}
	})
	if err != nil {
		log.Fatalf("Button subscription failed: %v", err)
	}

	go jack.Watch(ctx, func(inserted bool) {
		pcmSpeaker.SetJackRouting(inserted)
	})
	go pcmSpeaker.WatchJackRouting(ctx)

	usrCh := make(chan os.Signal, 1)
	signal.Notify(usrCh, syscall.SIGUSR1)
	go func() {
		slot := 0
		for range usrCh {
			runtime.GC()
			path := fmt.Sprintf("/tmp/heap-%d.pprof", slot)
			f, err := os.Create(path)
			if err != nil {
				log.Printf("[pprof] create %s: %v", path, err)
				continue
			}
			if err := pprof.WriteHeapProfile(f); err != nil {
				log.Printf("[pprof] write %s: %v", path, err)
			} else {
				log.Printf("[pprof] heap profile written to %s", path)
			}
			f.Close()
			slot = 1 - slot
		}
	}()

	log.Println("Ready")

	// Graceful shutdown on SIGTERM/SIGINT — both the OTA restart
	// (`kill $PPID` from the deploy shell) and start_server.sh's trap send
	// SIGTERM, so this runs on every normal stop. The speaker Close mutes
	// and disables the amp before the PCM stream tears down: without it,
	// every stop/restart/OTA clicked (amp cut mid-stream) and the amp was
	// left driving an idle DAC while the server was down (audible hiss
	// between OTA slots). Nothing else needs orderly teardown — mic/LED/
	// WS state all reset cleanly on the next start.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	sig := <-sigCh
	log.Printf("Received %v — shutting down (sending mDNS goodbye, muting output, amp off)", sig)
	mdnsSvc.Shutdown()
	announcer.Shutdown()
	stop()
	// "restart", not "shutdown": this is an OTA or a supervisor restart far
	// more often than a power-off, and restart asks the server to redial.
	if c := sendspinPlayer(); c != nil {
		c.Stop("restart")
	}
	pcmSpeaker.Close()
	os.Exit(0)
}

// ─── Hardware stats collection ────────────────────────────────────────────────

// shadowStats drains the on-device wake word counters for this reporting
// window, or nil when shadow mode is off — nil marshals the field away, so the
// controller can tell "off" from "on and saw nothing", which are very different
// answers to "why were there no detections".
func shadowStats(dc *client.DataClient) interface{} {
	sc := dc.ShadowScorer()
	if sc == nil {
		return nil
	}
	st := sc.Drain()
	return map[string]interface{}{
		"frames":    st.Frames,
		"drops":     st.Drops,
		"notReady":  st.NotReady,
		"crossings": st.Crossings,
		"maxScore":  st.MaxScore,
		"threshold": st.Threshold,
		"errors":    st.Errors,
		"lastErr":   st.LastErr,
		"ready":     sc.Ready(),
		// Maxima that explain a drop: the slowest single inference (consumer
		// stalling) against the longest gap between frames arriving (producer
		// bursting). Cheap enough to send every window — two integers on a
		// message that already exists.
		"maxInferMs": st.MaxInferMs,
		"maxGapMs":   st.MaxGapMs,
	}
}

// emmcForStats is the eMMC wear for the stats tick, read at most every six
// hours. An untyped nil when unreadable, so the field is null rather than a
// typed nil the controller would have to tell apart.
func emmcForStats() interface{} {
	if e := platform.EmmcCached(6 * time.Hour); e != nil {
		return e
	}
	return nil
}

func collectStats() client.DeviceStats {
	cpuPct := cpuPercent()
	memUsed, memTotal := memStats()
	stoUsed, stoTotal := storageStats()
	rssi := wifiRSSI()
	tx, rx, txErr, txDrop, rxCrc := netDeltas()
	speed, freq, bssid := linkInfo()
	cpuC, maxC, coreLimit := thermals()
	return client.DeviceStats{
		AmbientLux:       als.Lux(),
		SSH:              client.ReadSSHStatus(),
		CPUTempC:         cpuC,
		MaxTempC:         maxC,
		CoresOnline:      coresOnline(),
		CoresTotal:       coresTotal(),
		ThermalCoreLimit: coreLimit,
		CPUPct:           cpuPct,
		MemUsedMb:        memUsed,
		MemTotalMb:       memTotal,
		StorageUsedMb:    stoUsed,
		StorageTotalMb:   stoTotal,
		WifiRssi:         rssi,
		WifiSsid:         wifi.CurrentSSID(),
		LinkSpeedMbps:    speed,
		WifiFreqMhz:      freq,
		WifiBssid:        bssid,
		TxBytes:          tx,
		RxBytes:          rx,
		TxErrors:         txErr,
		TxDropped:        txDrop,
		RxCrcErrors:      rxCrc,
		Emmc:             emmcForStats(),
	}
}

// ─── Network telemetry ────────────────────────────────────────────────────────

// netCounters holds the previous sysfs read so stats can be reported as
// per-interval deltas. Only collectStats touches it (single stats goroutine).
var netCounters struct {
	tx, rx, txErr, txDrop, rxCrc uint64
	primed                       bool
}

// netDeltas returns tx/rx bytes and error counts accumulated since the
// previous call, read from /sys/class/net/wlan0/statistics/. Plain file
// reads — no process spawn — so this is cheap enough for every stats tick.
// The first call primes the baseline and reports zeros.
func netDeltas() (tx, rx, txErr, txDrop, rxCrc uint64) {
	read := func(name string) uint64 {
		b, err := os.ReadFile("/sys/class/net/wlan0/statistics/" + name)
		if err != nil {
			return 0
		}
		v, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		return v
	}
	ctx, crx := read("tx_bytes"), read("rx_bytes")
	cErr, cDrop, cCrc := read("tx_errors"), read("tx_dropped"), read("rx_crc_errors")

	// delta guards against counter resets (interface bounce) by clamping
	// a negative difference to 0 rather than reporting a huge number.
	delta := func(cur, prev uint64) uint64 {
		if cur < prev {
			return 0
		}
		return cur - prev
	}
	if netCounters.primed {
		tx = delta(ctx, netCounters.tx)
		rx = delta(crx, netCounters.rx)
		txErr = delta(cErr, netCounters.txErr)
		txDrop = delta(cDrop, netCounters.txDrop)
		rxCrc = delta(cCrc, netCounters.rxCrc)
	}
	netCounters.tx, netCounters.rx = ctx, crx
	netCounters.txErr, netCounters.txDrop, netCounters.rxCrc = cErr, cDrop, cCrc
	netCounters.primed = true
	return
}

// linkInfoCache holds the last wpa_cli result and when it was taken.
var linkInfoCache struct {
	speed, freq int
	bssid       string
	at          time.Time
}

// linkInfoInterval — how often the wpa_cli subprocess is actually run.
// Unlike everything else in collectStats this costs a process spawn, and
// PHY rate / band / AP change on the scale of minutes, not seconds. Cached
// values are reused between refreshes so every stats message still carries
// the fields.
const linkInfoInterval = 2 * time.Minute

// linkInfo returns negotiated PHY rate (Mbps), frequency (MHz) and BSSID.
//
// Requires the -p control-socket path: plain `wpa_cli -i wlan0` answers
// UNKNOWN COMMAND on FireOS because the default socket dir doesn't exist.
// Returns zero values if wpa_supplicant isn't reachable — the fields are
// omitempty, so the controller sees them absent rather than wrong.
func linkInfo() (speed, freq int, bssid string) {
	if time.Since(linkInfoCache.at) < linkInfoInterval {
		return linkInfoCache.speed, linkInfoCache.freq, linkInfoCache.bssid
	}
	linkInfoCache.at = time.Now()

	out, err := exec.Command("wpa_cli", "-p", "/data/misc/wifi/sockets",
		"-i", "wlan0", "signal_poll").Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok {
				continue
			}
			n, convErr := strconv.Atoi(v)
			if convErr != nil {
				continue
			}
			switch k {
			case "LINKSPEED":
				linkInfoCache.speed = n
			case "FREQUENCY":
				linkInfoCache.freq = n
			}
		}
	}
	if out, err := exec.Command("wpa_cli", "-p", "/data/misc/wifi/sockets",
		"-i", "wlan0", "status").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "bssid="); ok {
				linkInfoCache.bssid = v
				break
			}
		}
	}
	return linkInfoCache.speed, linkInfoCache.freq, linkInfoCache.bssid
}

// cpuPercent samples /proc/stat twice over 500ms and returns utilisation %.
func cpuPercent() float64 {
	type snap struct{ total, idle uint64 }

	read := func() (snap, bool) {
		f, err := os.Open("/proc/stat")
		if err != nil {
			return snap{}, false
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "cpu ") {
				continue
			}
			fields := strings.Fields(line)[1:] // skip "cpu"
			var vals [8]uint64
			for i := 0; i < len(fields) && i < 8; i++ {
				vals[i], _ = strconv.ParseUint(fields[i], 10, 64)
			}
			// user nice system idle iowait irq softirq steal
			idle := vals[3] + vals[4] // idle + iowait
			total := vals[0] + vals[1] + vals[2] + vals[3] +
				vals[4] + vals[5] + vals[6] + vals[7]
			return snap{total, idle}, true
		}
		return snap{}, false
	}

	s1, ok1 := read()
	time.Sleep(500 * time.Millisecond)
	s2, ok2 := read()
	if !ok1 || !ok2 {
		return 0
	}
	dTotal := float64(s2.total - s1.total)
	if dTotal <= 0 {
		return 0
	}
	dIdle := float64(s2.idle - s1.idle)
	pct := (1 - dIdle/dTotal) * 100
	// Round to one decimal place
	return math.Round(pct*10) / 10
}

// memStats reads /proc/meminfo and returns (used MB, total MB).
func memStats() (usedMb, totalMb int) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	var totalKb, availKb uint64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		val, _ := strconv.ParseUint(fields[1], 10, 64)
		switch fields[0] {
		case "MemTotal:":
			totalKb = val
		case "MemAvailable:":
			availKb = val
		}
	}
	if totalKb == 0 {
		return 0, 0
	}
	usedKb := totalKb - availKb
	return int(usedKb / 1024), int(totalKb / 1024)
}

// storageStats returns (used MB, total MB) for /data via statfs.
func storageStats() (usedMb, totalMb int) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/data", &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bfree * bsize
	used := total - free
	const mb = 1024 * 1024
	return int(used / mb), int(total / mb)
}

// selfRSSKb reads the process's resident set size from /proc/self/status —
// the OS's ground truth, against which the Go runtime numbers in the [mem]
// log line are compared. 0 if unreadable.
func selfRSSKb() int {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "VmRSS:" {
			kb, _ := strconv.Atoi(fields[1])
			return kb
		}
	}
	return 0
}

// wifiRSSI reads /proc/net/wireless and returns the signal level in dBm,
// or nil if the interface is not available.
//
// Some kernels encode the level field as a positive offset (0–255) rather
// than signed dBm; values > 0 are adjusted by subtracting 256 to recover
// the actual dBm reading (e.g. 206 → -50 dBm).
func wifiRSSI() *int {
	f, err := os.Open("/proc/net/wireless")
	if err != nil {
		return nil
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	lineNum := 0
	for sc.Scan() {
		lineNum++
		if lineNum <= 2 {
			continue // skip two header lines
		}
		fields := strings.Fields(sc.Text())
		// fields: [iface status link level noise ...]
		if len(fields) < 4 {
			continue
		}
		// level is fields[3], may have a trailing "."
		rssiStr := strings.TrimRight(fields[3], ".")
		rssi, err := strconv.Atoi(rssiStr)
		if err != nil {
			continue
		}
		// Correct offset encoding used by some kernels
		if rssi > 0 {
			rssi -= 256
		}
		// Sanity check — valid RSSI is roughly -30 to -100 dBm
		if rssi < -120 || rssi > 0 {
			continue
		}
		return &rssi
	}
	return nil
}

// ─── Hardware config ──────────────────────────────────────────────────────────

// applyHardwareConfig sets the mixer controls for fields that map to hardware.
// Called whenever the controller pushes a config message.
func applyHardwareConfig(msg config.ConfigMessage) {
	// Non-nil rather than non-zero: 0 is the bottom of each control's own
	// range and a legitimate setting. Under the old guard the dashboard
	// offered it, the config stored it, and the mic stayed where it was —
	// a control that appeared to work. Absent is still absent, so firmware
	// meeting a controller that omits the key behaves as it always did.
	if msg.AdcDigitalGain != nil {
		g := strconv.Itoa(*msg.AdcDigitalGain)
		for _, adc := range board.CurrentLayout().MicADCs() {
			mixer.Set("ADC_"+adc+" Digital Volume Control", g)
		}
	}
	if msg.AdcMicpga != nil {
		g := strconv.Itoa(*msg.AdcMicpga)
		for _, adc := range board.CurrentLayout().MicADCs() {
			mixer.Set("ADC_"+adc+" MICPGA Volume Ctrl", g)
		}
	}
}

// applyAecConfig pushes the current effective AEC config into the canceller.
// SetParams no-ops when nothing changed, so calling it on every config push
// is free; when delay/tail change it rebuilds the echo state (adaptive
// filter state is meaningless across a timing change anyway).
func applyAecConfig(canceller *aec.Canceller, dataClient *client.DataClient) {
	snap := config.Get().Snapshot()
	enabled := snap.AecEnabled != nil && *snap.AecEnabled
	delayMs := 250
	if snap.AecDelayMs != nil {
		delayMs = *snap.AecDelayMs
	}
	canceller.SetParams(enabled, delayMs, snap.AecTailMs)
	// The reference SOURCE lives on the data client, not the canceller: it
	// is the mic goroutine that extracts ch8 and decides per period whether
	// to hand it over, so that goroutine has to own the switch.
	dataClient.SetAecRefSource(snap.AecRefSource)
}

// applyBleConfig starts/stops the BLE proxy scanner from the current
// effective config. SetEnabled is idempotent, so calling it on every config
// push is free.
// shadowState remembers what the live scorer was built for, so a config push
// that changes neither the mode nor the model does not rebuild it. Rebuilding
// means reloading a 12MB runtime and starting a fresh ~1.28s not-ready window,
// and config pushes arrive on every reconnect — so "idempotent unless something
// changed" is the difference between a stable shadow run and one that is
// perpetually warming up.
var shadowState struct {
	mode    string
	model   string
	lastErr string
	// streamSig is the streaming embedding file the running scorer was
	// built beside (shadow.StreamFileSig), so one installed later is noticed.
	streamSig string
}

// applyShadowConfig starts, stops or re-points on-device wake word scoring from
// the current effective config.
//
// Failure to load is an ordinary condition, not an error state: the runtime and
// models are installed out of band, so "not installed" is what every device
// reports until someone puts them there. It is logged once per distinct reason
// rather than on every config push, and the device carries on with
// controller-side wake word exactly as before.
func applyShadowConfig(dc *client.DataClient, cc *client.ControlClient,
	spk *speaker.PcmSpeaker, srv *server.Server) {
	snap := config.Get().Snapshot()
	mode, model := snap.OwwOnDevice, snap.OwwModel
	threshold := float32(snap.OwwThreshold)

	if mode == config.OnDeviceOff {
		if dc.ShadowScorer() != nil {
			dc.SetShadowScorer(nil)
			log.Printf("[shadow] on-device wake word disabled")
		}
		shadowState.mode, shadowState.model, shadowState.lastErr = mode, model, ""
		return
	}

	// Already running for this model: thresholds and the mode change live.
	// Unless the streaming embedding model has appeared or changed since the
	// scorer was built (#893): the controller installs it after connect and
	// then pushes the config, and this is where that takes effect.
	streamSig := shadow.StreamFileSig()
	if sc := dc.ShadowScorer(); sc != nil && shadowState.model == model &&
		shadowState.streamSig == streamSig {
		sc.SetThreshold(threshold)
		sc.SetMinFrames(snap.OwwMinFrames)
		if snap.BargeInEnabled != nil && *snap.BargeInEnabled && spk != nil {
			sc.SetBargeThreshold(float32(snap.BargeInThreshold), speakerPlaying(spk))
		} else {
			sc.SetBargeThreshold(0, nil)
		}
		syncReplyTaps(dc, cc, spk, srv, model, threshold, false)
		if shadowState.mode != mode {
			shadowState.mode = mode
			log.Printf("[shadow] mode now %q (%s)", mode, actsOnCrossings(mode))
		}
		return
	}

	// The mode is read at CROSSING time, not baked in here, so flipping
	// between "shadow" and "on" costs nothing: the scorer is identical in
	// both and rebuilding it would reload a 12MB runtime and open a fresh
	// ~1.28s not-ready window every time someone changed their mind.
	sc, err := shadow.Open(model, threshold, func(score, crossed float32, at time.Time) {
		onWakeCrossing(cc, dc, spk, srv, score, crossed, at)
	})
	if err != nil {
		if msg := err.Error(); msg != shadowState.lastErr {
			shadowState.lastErr = msg
			log.Printf("[shadow] not started: %v", err)
		}
		dc.SetShadowScorer(nil)
		shadowState.mode, shadowState.model = mode, model
		return
	}
	sc.SetMinFrames(snap.OwwMinFrames)
	// Mirror the controller's barge-in behaviour: while the speaker is
	// streaming its wake bar drops to bargeInThreshold, and a device scoring
	// against the normal threshold would disagree on every barge-in.
	if snap.BargeInEnabled != nil && *snap.BargeInEnabled && spk != nil {
		sc.SetBargeThreshold(float32(snap.BargeInThreshold), speakerPlaying(spk))
	}
	if spk != nil && benchScorer != nil {
		benchScorer(sc, spk)
	}
	dc.SetShadowScorer(sc)
	syncReplyTaps(dc, cc, spk, srv, model, threshold, true)
	shadowState.mode, shadowState.model, shadowState.lastErr = mode, model, ""
	shadowState.streamSig = streamSig
	bargeNote := "barge-in off"
	if snap.BargeInEnabled != nil && *snap.BargeInEnabled {
		bargeNote = fmt.Sprintf("barge-in bar %.2f", snap.BargeInThreshold)
	}
	log.Printf("[shadow] on-device wake word scoring (%s, threshold %.2f, %s) — %s",
		sc.Info(), threshold, bargeNote, actsOnCrossings(mode))
}

// syncReplyTaps keeps the board's reply taps (MicArray.ReplyTaps) in step
// with the wake scorer: present while barge-in is on, rebuilt with it, and
// otherwise given its thresholds in place. A tap's crossing is the stream's:
// it goes to onWakeCrossing, where a second crossing inside an open session
// is refused.
func syncReplyTaps(dc *client.DataClient, cc *client.ControlClient, spk *speaker.PcmSpeaker,
	srv *server.Server, model string, threshold float32, rebuild bool) {
	snap := config.Get().Snapshot()
	n := board.CurrentLayout().Mics.ReplyTaps
	if n <= 0 || spk == nil || snap.BargeInEnabled == nil || !*snap.BargeInEnabled {
		if len(dc.TapScorers()) > 0 {
			dc.SetTapScorers(nil, nil)
			log.Printf("[taps] off")
		}
		return
	}
	bar := float32(snap.BargeInThreshold)
	tune := func(sc *shadow.Scorer) {
		sc.SetThreshold(threshold)
		sc.SetMinFrames(snap.OwwMinFrames)
		// Fed only while a reply plays, so always at the barge bar.
		sc.SetBargeThreshold(bar, func() bool { return true })
	}
	if have := dc.TapScorers(); !rebuild && len(have) == n {
		for _, sc := range have {
			tune(sc)
		}
		return
	}
	var scs []*shadow.Scorer
	for i := 0; i < n; i++ {
		sc, err := shadow.Open(model, threshold, func(score, crossed float32, at time.Time) {
			onWakeCrossing(cc, dc, spk, srv, score, crossed, at)
		})
		if err != nil {
			log.Printf("[taps] scorer %d not started: %v", i, err)
			for _, s := range scs {
				s.Close()
			}
			dc.SetTapScorers(nil, nil)
			return
		}
		tune(sc)
		scs = append(scs, sc)
	}
	dc.SetTapScorers(scs, func() bool { return spk.VoiceAudible(wakeword.ScoreSpan) })
	log.Printf("[taps] %d more microphones scored during replies", n)
}

// replyStillHeard reports whether a voice reply is queued, arriving or still
// coming out of the speaker.
func replyStillHeard(spk *speaker.PcmSpeaker) bool {
	return spk.VoiceAudible(0) || time.Now().Before(spk.VoiceSoundingUntil())
}

// speakerPlaying is when the wake bar drops to bargeInThreshold: a response,
// an alarm (both on the voice plane) or music. The controller has always
// scored wake-over-music at the barge bar when barge-in is enabled, and this
// is only ever installed when it is; a device that listens privately has to
// apply the rule itself, since the controller no longer hears the stream.
//
// "Playing" runs until the speaker has been quiet for wakeword.ScoreSpan:
// a wake word spoken in the last second of a reply is scored in frames whose
// window still holds the reply's echo, so it needs the lower bar too.
func speakerPlaying(spk *speaker.PcmSpeaker) func() bool {
	return func() bool {
		return spk.VoiceAudible(wakeword.ScoreSpan) || spk.MusicAudible(wakeword.ScoreSpan)
	}
}

// benchScorer instruments a newly opened scorer; set only in bench builds
// (trace_bench.go), nil in release.
var benchScorer func(*shadow.Scorer, *speaker.PcmSpeaker)

// benchSpeaker is handed the speaker at startup; set only in bench builds
// (play_bench.go).
var benchSpeaker func(*speaker.PcmSpeaker)

// actsOnCrossings describes what a crossing will DO, for the log line. The
// distinction is the whole difference between the two live modes and is not
// otherwise visible on the device.
func actsOnCrossings(mode string) string {
	if mode == config.OnDeviceOn {
		return "triggering turns"
	}
	return "reporting only, not triggering"
}

// wakeCues holds the cue at each level, rendered once: rendering on the wake
// path would put ~12k sin() calls between hearing the wake word and
// confirming it.
var wakeCues = func() map[string][]float64 {
	m := make(map[string][]float64, len(cue.Levels))
	for _, lv := range cue.Levels {
		m[lv] = cue.WakeCue(speakerRate, cue.LevelDBFS(lv))
	}
	return m
}()

// playWakeCue plays the wake sound at its configured level, if it is on.
// Anything unrecognised plays medium.
func playWakeCue(spk *speaker.PcmSpeaker) {
	on, level := config.Get().WakeSoundSetting()
	if !on || spk == nil {
		return
	}
	c, ok := wakeCues[level]
	if !ok {
		c = wakeCues[cue.LevelMedium]
	}
	spk.PlayCue(c)
}

// playVolumeCue previews the newly selected device volume. PlayCue is mixed
// after software volume (so wake sounds can stay absolute), therefore these
// samples carry the device-volume gain themselves, under the law in force.
func playVolumeCue(spk *speaker.PcmSpeaker, level int) {
	if spk == nil {
		return
	}
	spk.PlayCue(cue.VolumeCue(speakerRate, spk.CueGain(level)))
}

// speakerRate mirrors the speaker binding's rate, declared here so this file
// still builds on a host, where the //go:build server binding does not.
const speakerRate = 48000

// onWakeCrossing is what a threshold crossing does, decided fresh each time
// from the current config rather than at scorer-construction time.
//
// Mute is checked HERE, on the device, and that placement is deliberate. Mute
// is device-sovereign: the device already refuses every mic_start while muted
// and the ADC is muted in hardware, so a wake sent while muted could at worst
// start a turn that captures silence. But "at worst" still means the ring
// lights up and HA runs a pipeline because a muted device thought it heard
// something, and there is nothing on the device connecting the two for the
// person watching it happen. The controller-side check stays as well — this is
// the same belt-and-braces as the button path, not a replacement for it.
// crossed is the bar this score actually cleared — the lower barge-in one
// during playback. The controller records it against the turn, and recording
// the nominal threshold instead is what once made every barge-in look like a
// wake that had fired below its own bar.
//
// Under private listening a crossing OPENS A SESSION before it is reported, so
// the audio after the wake word is already on its way when the controller
// reads the wake. A crossing while a session is open is words inside it, not a
// new wake, and is dropped.
// localDuck is set in main before any wake can cross.
var localDuck *speaker.LocalDuck

func onWakeCrossing(cc *client.ControlClient, dc *client.DataClient,
	spk *speaker.PcmSpeaker, srv *server.Server,
	score, crossed float32, at time.Time) {
	ageMs := time.Since(at).Milliseconds()
	if config.Get().Snapshot().OwwOnDevice != config.OnDeviceOn {
		cc.SendOwwShadowCross(score, ageMs)
		return
	}
	if srv != nil && srv.IsMuted() {
		// Still reported, because a crossing while muted is real data about
		// the detector and shadow mode would have recorded it. It just does
		// not become a turn.
		cc.SendOwwShadowCross(score, ageMs)
		log.Printf("[shadow] wake %.3f suppressed — muted", score)
		return
	}
	if !config.Get().WakeWordOn() {
		cc.SendOwwShadowCross(score, ageMs)
		log.Printf("[shadow] wake %.3f suppressed — wake word off", score)
		return
	}
	var session uint32
	if dc.ListenState() == client.ListenLocal {
		var ok bool
		session, ok = dc.OpenListen(at)
		if !ok {
			log.Printf("[listen] wake %.3f inside open session %d — ignored", score, session)
			return
		}
		log.Printf("[listen] wake %.3f opened session %d", score, session)
	}
	// #263: light the listening ring NOW, from the one place that already
	// knows the wake happened. The crossing used to travel to the controller
	// and wait for leds_listening to come back — measured at +522ms before
	// the animation moved, on a link whose control-plane tail reaches 2s
	// (#139). The controller's own frame lands within an RTT and takes over
	// via StartAnim's generation counter; same pattern as the volume arc,
	// where the device draws immediately and the authoritative state follows.
	// No new arbitration: the LED priority system already handles a newer
	// frame superseding a local one. Only devices that have received a
	// listening spec (config push) can do this; everyone else keeps the old
	// behaviour exactly.
	if srv != nil {
		if raw := config.Get().Snapshot().ListeningAnim; len(raw) > 0 {
			var spec server.AnimSpec
			if err := json.Unmarshal(raw, &spec); err == nil && spec.Pattern != "" {
				srv.StartAnim(spec)
			}
		}
	}
	// Duck with the ring, not a round trip later. Music only: a reply being
	// barged over is cut, not ducked.
	if spk != nil && localDuck != nil && spk.MusicAudible(0) {
		localDuck.Start(config.Get().DuckDb)
	}
	barge := spk != nil && spk.VoiceAudible(wakeword.ScoreSpan)
	// Cut only a reply still to be heard: queued, arriving or playing out.
	// barge stays true for ScoreSpan after the reply ends (the model's window
	// still holds it), and a cut there flushed a silent speaker.
	if listen.CutReplyOnBarge(spk, barge && replyStillHeard(spk), config.Get().Snapshot().BargeInEnabled) {
		log.Printf("[listen] barge %.3f over the reply — cut here", score)
	}
	level, peak, ok := dc.WakeLevel(at)
	var lv *client.WakeLevel
	if ok {
		lv = &client.WakeLevel{Level: level, Peak: peak}
	}
	cc.SendOwwWake(score, crossed, at, session, dc.ListenFloor(), barge, lv)
}

// syncListenState resolves what the device does with its wake stream and
// tells the controller when that changes (always, when force is set). Called
// after every config push and on every connect: those are the only moments
// the mode, the controller's features or the scorer can change.
func syncListenState(dc *client.DataClient, cc *client.ControlClient, force bool) {
	snap := config.Get().Snapshot()
	state, reason := listen.Resolve(
		client.MicUnavailable(),
		snap.OwwOnDevice == config.OnDeviceOn,
		cc.HasFeature(client.FeatureListenSession),
		dc.ShadowScorer() != nil,
		shadowState.lastErr,
	)
	if dc.SetListenState(state) || force {
		if err := cc.SendListenState(state, reason); err != nil {
			log.Printf("[listen] could not report state %s: %v", state, err)
		}
	}
}

func applyBleConfig(scanner *bluetooth.Scanner, bridge *bluetooth.Bridge) {
	snap := config.Get().Snapshot()
	proxy := snap.BleProxyEnabled != nil && *snap.BleProxyEnabled
	scanner.SetEnabled(proxy)
	sendspinProxy(scanner.Enabled())
	// Connections live inside the scan session, so they need the proxy on.
	bridge.SetEnabled(proxy && snap.BleProxyConnections != nil && *snap.BleProxyConnections)
}

func allLEDs(r, g, b uint8) []led.Led {
	leds := make([]led.Led, 12)
	for i := range leds {
		leds[i] = led.Led{ID: i, R: r, G: g, B: b}
	}
	return leds
}

// ─── LED animations ───────────────────────────────────────────────────────────

// pulsePhase returns the current point in a cycle of `period` that began at
// `start`, as a fraction in [0,1).
//
// Elapsed time, not a step counter: a counter advances one step per tick
// whether or not the tick was on time, so a delayed tick stretches that cycle
// rather than skipping ahead within it — the ring slows down under load and
// never catches up. animator.go's runPulse already works this way.
func pulsePhase(start time.Time, period time.Duration) float64 {
	return math.Mod(float64(time.Since(start))/float64(period), 1.0)
}

// pulseOrange — sine-wave orange pulse while disconnected from server.
//
// Started ONCE per disconnection, not once per reconnect attempt — see
// pulseKind at the OnDisconnected call site. Cancelling and relaunching this
// resets the phase to mid-brightness, which is visible as a stutter.
func pulseOrange(ctx context.Context, s *server.Server) {
	const (
		minBr  = 0.05
		maxBr  = 0.6
		period = 2000 * time.Millisecond
		stepMs = 50
	)
	ticker := time.NewTicker(stepMs * time.Millisecond)
	defer ticker.Stop()
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t := pulsePhase(start, period)
			br := minBr + (maxBr-minBr)*(0.5+0.5*math.Sin(2*math.Pi*t))
			s.SetLEDs(allLEDs(uint8(255*br), uint8(40*br), 0), nil)
		}
	}
}

// pulseRefused — orange, odd and even LEDs crossfading against each other,
// while a controller refuses this device's credentials. Same colour as
// pulseOrange (a link problem), different shape (one the owner can fix).
func pulseRefused(ctx context.Context, s *server.Server) {
	const (
		minBr  = 0.03
		maxBr  = 0.6
		period = 1200 * time.Millisecond
		stepMs = 50
	)
	ticker := time.NewTicker(stepMs * time.Millisecond)
	defer ticker.Stop()
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a := 0.5 + 0.5*math.Sin(2*math.Pi*pulsePhase(start, period))
			leds := allLEDs(0, 0, 0)
			for i := range leds {
				w := a
				if i%2 == 1 {
					w = 1 - a
				}
				br := minBr + (maxBr-minBr)*w
				leds[i].R, leds[i].G = uint8(255*br), uint8(40*br)
			}
			s.SetLEDs(leds, nil)
		}
	}
}

// pulseWhite — slow white pulse while pending controller approval.
// Slower and dimmer than orange to be visually distinct.
func pulseWhite(ctx context.Context, s *server.Server) {
	const (
		minBr  = 0.02
		maxBr  = 0.35
		period = 3000 * time.Millisecond // slower than orange
		stepMs = 50
	)
	ticker := time.NewTicker(stepMs * time.Millisecond)
	defer ticker.Stop()
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t := pulsePhase(start, period)
			br := minBr + (maxBr-minBr)*(0.5+0.5*math.Sin(2*math.Pi*t))
			v := uint8(255 * br)
			s.SetLEDs(allLEDs(v, v, v), nil)
		}
	}
}

// ─── Thermals and core hotplug ────────────────────────────────────────────────
//
// Two facts about this SoC make these worth reporting, and they are related.
//
// The MT8163 is a QUAD-core Cortex-A53, but MediaTek's hotplug strategy parks
// cores that are not needed: /sys/devices/system/cpu/online is usually just
// "0". A second core comes online only after utilisation holds above
// /proc/hps/up_threshold (80%) for up_times (2) samples. So a device sitting
// at 54% is not near a ceiling — it is comfortably inside one core's budget
// with three more parked.
//
// That directly undermines cpuPct, which is derived from the aggregate
// /proc/stat line and is therefore a share of ONLINE capacity: the same
// absolute work halves its reported percentage the moment a second core
// appears. Reporting coresOnline alongside it is what makes the number
// interpretable rather than merely available.
//
// Thermals matter for the opposite reason — to show there is nothing to worry
// about, or to show when there is. thermalCoreLimit is the sharpest indicator
// this SoC offers: it is how many cores the thermal governor will currently
// permit, so anything below 4 means throttling has begun, which shows up as
// capacity loss long before a temperature reading looks alarming.

// thermalZones maps a zone type ("mtktscpu") to its temp file. Resolved once —
// the names are stable for the life of the boot, and rescanning 11 sysfs
// directories every 30s to learn nothing would be silly.
var (
	thermalOnce   sync.Once
	thermalByType map[string]string
)

func resolveThermalZones() map[string]string {
	thermalOnce.Do(func() {
		thermalByType = map[string]string{}
		dirs, err := filepath.Glob("/sys/class/thermal/thermal_zone*")
		if err != nil {
			return
		}
		for _, d := range dirs {
			b, err := os.ReadFile(filepath.Join(d, "type"))
			if err != nil {
				continue
			}
			thermalByType[strings.TrimSpace(string(b))] = filepath.Join(d, "temp")
		}
		log.Printf("[thermal] %d zones: %s", len(thermalByType), strings.Join(zoneTypes(), " "))
	})
	return thermalByType
}

func zoneTypes() []string {
	out := make([]string, 0, len(thermalByType))
	for t := range thermalByType {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// readMilliC reads a sysfs temperature (millidegrees C) as degrees.
func readMilliC(path string) (float64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, false
	}
	// Sanity bound: a plausible reading is roughly -20..150C. Some MTK zones
	// report a sentinel (0, or a huge value) when their sensor is not wired,
	// and averaging that into a trend would quietly ruin it — the same reason
	// the RF counters are deliberately not surfaced.
	c := float64(n) / 1000.0
	if c < -20 || c > 150 {
		return 0, false
	}
	return c, true
}

// thermals returns the CPU zone temperature, the hottest zone of any kind, and
// how many cores the thermal governor currently permits.
//
// mtktscpu is the SoC/CPU zone. The hottest-of-all figure is reported too
// because the PMIC and board sensors can run warmer than the CPU, and a device
// in trouble will not necessarily show it on the zone you thought to watch.
func thermals() (cpuC *float64, maxC *float64, coreLimit int) {
	zones := resolveThermalZones()
	if c, ok := readMilliC(zones["mtktscpu"]); ok {
		cpuC = &c
	}
	var hottest float64
	var any bool
	for _, p := range zones {
		if c, ok := readMilliC(p); ok && (!any || c > hottest) {
			hottest, any = c, true
		}
	}
	if any {
		maxC = &hottest
	}
	// /proc/hps/num_limit_thermal — cores the thermal governor allows. Absent
	// on a kernel without MTK HPS, reported as 0 = unknown rather than 0 cores.
	if b, err := os.ReadFile("/proc/hps/num_limit_thermal"); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			coreLimit = n
		}
	}
	return cpuC, maxC, coreLimit
}

// coresOnline counts online CPUs from /sys/devices/system/cpu/online, whose
// format is a range list ("0", "0-3", "0,2-3").
func coresOnline() int {
	b, err := os.ReadFile("/sys/devices/system/cpu/online")
	if err != nil {
		return 0
	}
	n := 0
	for _, part := range strings.Split(strings.TrimSpace(string(b)), ",") {
		if part == "" {
			continue
		}
		lo, hi, found := strings.Cut(part, "-")
		a, err1 := strconv.Atoi(strings.TrimSpace(lo))
		if !found {
			if err1 == nil {
				n++
			}
			continue
		}
		z, err2 := strconv.Atoi(strings.TrimSpace(hi))
		if err1 == nil && err2 == nil && z >= a {
			n += z - a + 1
		}
	}
	return n
}

// hpsCoreFloor is the minimum number of CPU cores kept online.
//
// The MT8163 has four Cortex-A53 cores and MediaTek's hotplug strategy parks
// all but one, bringing a second up only after utilisation holds above
// /proc/hps/up_threshold (80%) for up_times (2) samples. That is a sensible
// default for an idle appliance and a poor one for this workload: the mic
// pipeline has a hard 160ms deadline (the ALSA ring's whole depth) and now
// shares a core with wake word inference that runs in ~31ms bursts. Time-
// slicing those on one core works — measured, zero stalls — but it works with
// no margin for a coincidence, and it depends on hotplug reacting in time to a
// burst that has already started.
//
// A floor of 2 lets the two actually run in parallel, and leaves up_threshold
// to scale to 3 and 4 exactly as before. The cost is one A53 core out of idle,
// which on a mains-powered device sitting at 33C is not a real cost: measured
// +0.3C at the PMIC and no change at the CPU zone.
//
// Set via num_base_perf_serv, which is HPS's core-count FLOOR (the num_limit_*
// files are its ceilings, all 4 here). Deliberately NOT done by writing
// cpu1/online directly: HPS would re-park it within down_times samples, and
// fighting the governor is how you get a setting that appears to work and
// silently stops.
const hpsCoreFloor = 2

// platformInitMarker is how start_server.sh tells a binary that has the
// platform-init mode from one that would ignore the argument and start a
// second server. It greps the binary for this string.
const platformInitMarker = "EM_PLATFORM_INIT_V1"

// platformInit applies the detected board's kernel tuning and exits. emOS only:
// on FireOS the vendor's thermal_manager owns this. An unknown board is not a
// failure — it keeps the kernel defaults, which are the stricter setting.
func platformInit() int {
	fmt.Printf("platform-init (%s) base=%s", platformInitMarker, platform.Base())
	b := board.Detect("")
	fmt.Printf(" board=%s", board.IDOf(b))
	if platform.Base() != platform.EmOS {
		fmt.Println(" — not emOS, nothing to do")
		return 0
	}
	if b == nil || b.Tuning == nil {
		fmt.Println(" — no profile, kernel defaults kept")
		return 0
	}
	lines, err := board.Apply("", b.Tuning)
	for _, l := range lines {
		fmt.Printf(" | %s", l)
	}
	if err != nil {
		fmt.Printf(" — FAILED: %v\n", err)
		return 1
	}
	fmt.Println(" — ok")
	return 0
}

// applyCoreFloor raises the hotplug floor, best-effort.
//
// procfs, so it does not survive a reboot — which is why it lives here, in the
// binary, rather than in a provisioning script: it travels with the firmware
// and re-applies on every start. Absent on a kernel without MTK HPS, in which
// case there is nothing to do and nothing to warn about.
func applyCoreFloor() {
	const path = "/proc/hps/num_base_perf_serv"
	before, err := os.ReadFile(path)
	if err != nil {
		return // not an MTK HPS kernel
	}
	if strings.TrimSpace(string(before)) == strconv.Itoa(hpsCoreFloor) {
		return
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(hpsCoreFloor)), 0o644); err != nil {
		log.Printf("[cpu] could not raise core floor to %d: %v", hpsCoreFloor, err)
		return
	}
	log.Printf("[cpu] core floor %s -> %d (online=%d, hotplug still scales above up_threshold)",
		strings.TrimSpace(string(before)), hpsCoreFloor, coresOnline())
}

// coresTotal is how many cores the SoC has, online or parked. Reported so a
// "1 of 4 online" reads as a power state rather than a one-core device — which
// is how the MT8163's hotplug behaviour gets misread.
func coresTotal() int {
	b, err := os.ReadFile("/sys/devices/system/cpu/present")
	if err != nil {
		return 0
	}
	n := 0
	for _, part := range strings.Split(strings.TrimSpace(string(b)), ",") {
		lo, hi, found := strings.Cut(part, "-")
		a, err1 := strconv.Atoi(strings.TrimSpace(lo))
		if !found {
			if err1 == nil {
				n++
			}
			continue
		}
		z, err2 := strconv.Atoi(strings.TrimSpace(hi))
		if err1 == nil && err2 == nil && z >= a {
			n += z - a + 1
		}
	}
	return n
}
