package setup

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wilbowes/EchoMuse/internal/announce"
	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/wifi"
	"golang.org/x/crypto/bcrypt"
)

//go:embed page.html static/logo.jpg
var pageFS embed.FS

// Memory is the settings page's view of the store (SPEC §4.4): the v2
// Markdown store. Nil means the memory package is not linked: those four
// routes answer 503.
type Memory interface {
	Stats() (bytes int, entries int)
	Export() ([]byte, error)
	Import(data []byte) error
	Clear() error
	CoreTokens() int
}

// Paths are the files the daemon and init share. Tests point them at a temp dir.
type Paths struct {
	Mode            string
	SetupRequested  string
	JoinRequested   string
	AnnouncePending string
	WpaConf         string
	Config          string
	MAC             string
}

// DefaultPaths are the on-device locations.
func DefaultPaths() Paths {
	return Paths{
		Mode:            "/run/setup-mode",
		SetupRequested:  "/data/opendot/setup.requested",
		JoinRequested:   "/run/join-requested",
		AnnouncePending: "/data/opendot/announce-ip.pending",
		WpaConf:         "/data/emos/wpa.conf",
		Config:          opendotcfg.Path,
		MAC:             "/sys/class/net/wlan0/address",
	}
}

// MDNSInfo describes the station-mode mDNS hostnames currently advertised by
// this Dot so UI pages reflect live conflict/claim state accurately.
type MDNSInfo struct {
	Active         bool
	UniqueHostname string
	ShortHostname  string
	ShortClaimed   bool
	IP             string
}

var wakeModels = []string{
	"hey_jarvis_v0.1",
	"alexa_v0.1",
	"hey_mycroft_v0.1",
	"hey_rhasspy_v0.1",
	"hey_coco",
}

// App is the settings and setup HTTP API.
type App struct {
	Paths     Paths
	Mem       Memory
	SetVolume func(int)
	MDNS      func() MDNSInfo
	SpeakIP   func() bool

	mu       sync.Mutex
	sessions map[string]struct{}
	scanAt   time.Time
	scan     []wifi.Network
	scanErr  string

	writeStation func([]byte, string) error
	scanFn       func() ([]wifi.Network, error)
	now          func() time.Time
	client       *http.Client
	handoffPause time.Duration
	page         *template.Template
}

func New(p Paths, mem Memory, vol func(int)) *App {
	if p.AnnouncePending == "" && p.Config != "" {
		p.AnnouncePending = filepath.Join(filepath.Dir(p.Config), "announce-ip.pending")
	}
	t, err := template.ParseFS(pageFS, "page.html")
	if err != nil {
		panic(err)
	}
	return &App{
		Paths:        p,
		Mem:          mem,
		SetVolume:    vol,
		sessions:     map[string]struct{}{},
		writeStation: wifi.WriteStationConf,
		scanFn:       wifi.Scan,
		now:          time.Now,
		client:       http.DefaultClient,
		page:         t,
	}
}

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", a.getRoot)
	mux.HandleFunc("GET /static/logo.jpg", a.getLogo)
	mux.HandleFunc("GET /scan", a.getScan)
	mux.HandleFunc("POST /wifi", a.postWifi)
	mux.HandleFunc("POST /wifi/forget", a.postForget)
	mux.HandleFunc("POST /announce-ip", a.postAnnounceIP)
	mux.HandleFunc("POST /pin", a.postPin)
	mux.HandleFunc("POST /settings", a.postSettings)
	mux.HandleFunc("GET /memory", a.getMemory)
	mux.HandleFunc("GET /memory/export", a.getExport)
	mux.HandleFunc("POST /memory/import", a.postImport)
	mux.HandleFunc("POST /memory/clear", a.postClear)
	mux.HandleFunc("POST /reset", a.postReset)
	for _, p := range []string{"/generate_204", "/gen_204", "/hotspot-detect.html", "/library/test/success.html", "/connecttest.txt", "/ncsi.txt"} {
		mux.HandleFunc("GET "+p, a.captive)
	}
	return mux
}

func (a *App) setup() bool {
	_, err := osStat(a.Paths.Mode)
	return err == nil
}

func (a *App) captive(w http.ResponseWriter, r *http.Request) {
	if !a.setup() {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "http://192.168.4.1/", http.StatusFound)
}

func (a *App) getRoot(w http.ResponseWriter, r *http.Request) {
	cfg := opendotcfg.Read(a.Paths.Config)
	view := a.baseView()
	view.Cfg = cfg
	view.Wake = a.wakeOptions(cfg.WakeModel)
	if cfg.Temperature != nil {
		view.Temp = strconv.FormatFloat(*cfg.Temperature, 'f', -1, 64)
	}
	view.TokenSet = cfg.Token != ""
	if r.URL.Query().Get("notice") == "speaking" {
		view.Notice = "Your Dot is speaking its IP address out loud now."
	}
	if a.setup() {
		view.Setup = true
		nets, err := a.cachedScan()
		view.Networks = nets
		if err != nil {
			view.ScanErr = err.Error()
		}
		a.render(w, view)
		return
	}
	if cfg.PinHash == "" {
		view.SetPIN = true
		a.render(w, view)
		return
	}
	if !a.sessionOK(r) {
		view.AskPIN = true
		a.render(w, view)
		return
	}
	a.mu.Lock()
	a.mu.Unlock()
	if a.Mem != nil {
		view.MemBytes, view.MemEntries = a.Mem.Stats()
		view.MemCoreTokens = a.Mem.CoreTokens()
	}
	a.render(w, view)
}

func (a *App) macSuffix() string {
	b, err := os.ReadFile(a.Paths.MAC)
	if err != nil {
		return "0000"
	}
	return SuffixFromMAC(string(b))
}

func (a *App) baseView() pageView {
	uniqueHost := "opendot-" + a.macSuffix() + ".local"
	shortHost := "opendot.local"
	ip := lanIP()
	showShort := false

	if a.MDNS != nil {
		info := a.MDNS()
		if info.UniqueHostname != "" {
			uniqueHost = info.UniqueHostname
		}
		if info.ShortHostname != "" {
			shortHost = info.ShortHostname
		}
		if info.IP != "" {
			ip = info.IP
		}
		showShort = info.Active && info.ShortClaimed
	}

	primaryHost := uniqueHost
	if showShort {
		primaryHost = shortHost
	}
	return pageView{
		IP:            ip,
		UniqueHost:    uniqueHost,
		ShortHost:     shortHost,
		PrimaryHost:   primaryHost,
		ShowShortHost: showShort,
	}
}

func (a *App) joiningView(ssid string) pageView {
	v := a.baseView()
	v.Joining = true
	v.JoinedSSID = ssid
	// Before station probing runs, show opendot.local as primary AND always
	// show opendot-XXXX.local alongside it as this Dot's guaranteed address;
	// if mDNS already observed a conflict on opendot.local, show only the
	// unique address as primary.
	yielded := false
	if a.MDNS != nil {
		info := a.MDNS()
		if info.Active && !info.ShortClaimed {
			yielded = true
		}
	}
	if yielded {
		v.JoiningPrimaryURL = "http://" + v.UniqueHost
		v.JoiningShowUnique = false
	} else {
		v.JoiningPrimaryURL = "http://" + v.ShortHost
		v.JoiningShowUnique = true
	}
	return v
}

func (a *App) render(w http.ResponseWriter, v pageView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := a.page.Execute(w, v); err != nil {
		log.Printf("[setup] page: %v", err)
	}
}

func (a *App) getLogo(w http.ResponseWriter, _ *http.Request) {
	b, err := pageFS.ReadFile("static/logo.jpg")
	if err != nil {
		http.Error(w, "logo missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

func (a *App) getScan(w http.ResponseWriter, r *http.Request) {
	if !a.setup() {
		http.NotFound(w, r)
		return
	}
	nets, err := a.cachedScan()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(nets)
}

func (a *App) cachedScan() ([]wifi.Network, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.now().Sub(a.scanAt) < 3*time.Second && (a.scan != nil || a.scanErr != "") {
		if a.scanErr != "" {
			return nil, errString(a.scanErr)
		}
		return a.scan, nil
	}
	nets, err := a.scanFn()
	a.scanAt = a.now()
	if err != nil {
		a.scanErr = err.Error()
		a.scan = nil
		return nil, err
	}
	a.scanErr = ""
	a.scan = nets
	return nets, nil
}

func (a *App) postWifi(w http.ResponseWriter, r *http.Request) {
	wasSetup := a.setup()
	if !wasSetup && !a.requireSession(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ssid, err := ssidFromForm(r.Form)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	psk := r.Form.Get("psk")
	if err := a.writeStation(ssid, psk); err != nil {
		log.Printf("[setup] wifi save %s: %v", wifi.SSIDText(ssid), err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if wasSetup {
		if err := announce.MarkFirstJoinPending(a.Paths.AnnouncePending); err != nil {
			log.Printf("[setup] mark announce pending: %v", err)
		}
		var body bytes.Buffer
		if err := a.page.Execute(&body, a.joiningView(wifi.SSIDText(ssid))); err != nil {
			log.Printf("[setup] joining page: %v", err)
		}
		if a.handoffPause > 0 {
			// Production path: finish and flush the entire HTTP 200 HTML
			// confirmation response over p2p0 BEFORE Handoff() triggers AP
			// teardown so the phone browser never loses the response mid-flight.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
			_, _ = w.Write(body.Bytes())
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			time.AfterFunc(a.handoffPause, func() {
				if err := a.Handoff(); err != nil {
					log.Printf("[setup] handoff: %v", err)
				}
			})
			return
		}
		if err := a.Handoff(); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
		_, _ = w.Write(body.Bytes())
		return
	}
	if err := a.Handoff(); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) postAnnounceIP(w http.ResponseWriter, r *http.Request) {
	if a.setup() {
		http.NotFound(w, r)
		return
	}
	if !a.requireSession(w, r) {
		return
	}
	if a.SpeakIP == nil || !a.SpeakIP() {
		http.Error(w, "spoken IP unavailable", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, "/?notice=speaking", http.StatusSeeOther)
}

func ssidFromForm(v url.Values) ([]byte, error) {
	hexSSID := strings.TrimSpace(v.Get("ssid_hex"))
	if hexSSID == "" {
		text := v.Get("ssid")
		if text == "" {
			return nil, errString("empty SSID")
		}
		return []byte(text), nil
	}
	b, err := hex.DecodeString(hexSSID)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (a *App) postPin(w http.ResponseWriter, r *http.Request) {
	if a.setup() {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pin := oneNewline(r.Form.Get("pin"))
	cfg := opendotcfg.Read(a.Paths.Config)
	if cfg.PinHash == "" {
		pin2 := oneNewline(r.Form.Get("pin2"))
		if pin != pin2 || !pinOK(pin) {
			http.Error(w, "PIN must match and be 4 to 32 bytes", http.StatusBadRequest)
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(pin), 10)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		cfg.PinHash = string(hash)
		if err := opendotcfg.Save(a.Paths.Config, cfg); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		a.setSession(w)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(cfg.PinHash), []byte(pin)) != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		v := a.baseView()
		v.AskPIN = true
		v.Err = "Wrong PIN"
		_ = a.page.Execute(w, v)
		return
	}
	a.setSession(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func pinOK(pin string) bool {
	n := len([]byte(pin))
	return n >= 4 && n <= 32
}

func oneNewline(s string) string {
	if strings.HasSuffix(s, "\r\n") {
		return strings.TrimSuffix(s, "\r\n")
	}
	return strings.TrimSuffix(s, "\n")
}

func (a *App) postSettings(w http.ResponseWriter, r *http.Request) {
	if !a.requireSession(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	prev := opendotcfg.Read(a.Paths.Config)
	next := prev
	f := r.Form
	next.ToolEndpoint = strings.TrimSpace(f.Get("toolEndpoint"))
	if next.ToolEndpoint == "" {
		next.ToolEndpoint = opendotcfg.Defaults().ToolEndpoint
	}
	next.SpeechEndpoint = strings.TrimSpace(f.Get("speechEndpoint"))
	if next.SpeechEndpoint == "" {
		next.SpeechEndpoint = opendotcfg.Defaults().SpeechEndpoint
	}
	next.Model = f.Get("model")
	if tok := strings.TrimSpace(f.Get("token")); tok != "" {
		next.Token = tok
	}
	next.Voice = f.Get("voice")
	if _, ok := f["decisionModel"]; ok {
		next.DecisionModel = strings.TrimSpace(f.Get("decisionModel"))
	}
	if _, ok := f["ackTask"]; ok {
		next.AckTask = strings.TrimSpace(f.Get("ackTask"))
	}
	if _, ok := f["ackLookup"]; ok {
		next.AckLookup = strings.TrimSpace(f.Get("ackLookup"))
	}
	if _, ok := f["instructions"]; ok {
		next.Instructions = opendotcfg.InstructionText(f.Get("instructions"))
	}
	if _, ok := f["assistantName"]; ok {
		name, tooLong := opendotcfg.AssistantNameText(f.Get("assistantName"))
		if tooLong {
			http.Error(w, "assistant name is too long", http.StatusBadRequest)
			return
		}
		next.AssistantName = name
	}
	if f.Get("reset_system") == "1" {
		next.System = opendotcfg.DefaultSystem
	} else if _, ok := f["system"]; ok {
		next.System = f.Get("system")
	}
	if t := strings.TrimSpace(f.Get("temperature")); t == "" {
		next.Temperature = nil
	} else if n, err := strconv.ParseFloat(t, 64); err == nil {
		next.Temperature = &n
	}
	next.WakeModel = f.Get("wakeModel")
	next.MemoryOn = f.Get("memoryOn") == "1"
	next.AckPrefetch = f.Get("ackPrefetch") == "1"
	next.AckSideTalk = f.Get("ackSideTalk") == "1"
	next.AckFastPath = f.Get("ackFastPath") == "1"
	if n, err := strconv.Atoi(f.Get("recentTurns")); err == nil {
		if n < 10 {
			n = 10
		}
		if n > 20 {
			n = 20
		}
		next.RecentTurns = n
	}
	if n, err := strconv.Atoi(f.Get("volume")); err == nil {
		if n < 0 {
			n = 0
		}
		if n > 127 {
			n = 127
		}
		next.Volume = n
		if a.SetVolume != nil && n != prev.Volume {
			a.SetVolume(n)
		}
	}
	if f.Get("v2") == "1" {
		if err := applyV2(&next, f); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := testTwilio(r.Context(), &next); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	// The three bounded-reasoning reads. They are PRESENCE-gated on the
	// two-value f["key"] form, not on f.Get("v2")=="1" alone: the page
	// sends v2=1 as a hidden input on every save, so gating on it alone
	// does not gate — the base form would have to pass these reads too.
	// They live in postSettings, NOT applyV2, because v2form's house style
	// skips empty values, which would turn the mandated errors into silent
	// no-ops (SPEC §2.7).
	if raw, ok := f["reasoningEffort"]; ok {
		switch e := strings.TrimSpace(raw[0]); e {
		case "":
			// blank means "keep the current value" — the select always
			// posts one of four values, so a blank is hand-built
		case "minimal", "low", "medium", "high":
			next.V2.ReasoningEffort = e
		default:
			http.Error(w, "bad reasoning effort", http.StatusBadRequest)
			return
		}
	}
	if raw, ok := f["hearTimeoutSeconds"]; ok {
		if err := setIntV2(&next.V2.HearTimeoutSeconds, raw[0], 1, 120, "Hear timeout"); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if raw, ok := f["hearMaxTokens"]; ok {
		if err := setIntV2Optional(&next.V2.HearMaxTokens, raw[0], 1, 4096, "Hear max tokens"); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if err := opendotcfg.Save(a.Paths.Config, next); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("settings saved %s", strings.Join(changedFields(prev, next), " "))
	if RebuildAck != nil && ackIdentityChanged(prev, next) {
		go RebuildAck(next)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// RebuildAck builds the acknowledgement clips again after a Save.
// It must not play them. A nil hook means this process has no speaker path.
var RebuildAck func(opendotcfg.File)

func ackIdentityChanged(a, b opendotcfg.File) bool {
	return a.Model != b.Model || a.Voice != b.Voice || a.AckTask != b.AckTask || a.AckLookup != b.AckLookup
}

// setIntV2 parses a required integer field for a form that posted the key.
// An empty or non-numeric value is an error: the page always renders a
// value, so an empty post is malformed, not "use the default". Deliberately
// NOT v2form.go's setInt, whose empty policy is the opposite. The two
// policies must not be confused: a blank here is a 400, a blank in
// setIntV2Optional keeps the previous value.
func setIntV2(dst *int, raw string, lo, hi int, label string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errString(label + " is required.")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return errString(label + " is out of range.")
	}
	*dst = n
	return nil
}

// setIntV2Optional parses an optional integer field. Blank keeps the
// previous value (dst untouched): the page renders an empty input when the
// feature is off, and 0 is the struct's "off" that opendotcfg's backfill
// reads as "absent". A present-but-invalid value is still an error.
func setIntV2Optional(dst *int, raw string, lo, hi int, label string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil // keep previous
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return errString(label + " is out of range.")
	}
	*dst = n
	return nil
}

func changedFields(a, b opendotcfg.File) []string {
	var out []string
	add := func(name string, diff bool) {
		if diff {
			out = append(out, name)
		}
	}
	add("toolEndpoint", a.ToolEndpoint != b.ToolEndpoint)
	add("speechEndpoint", a.SpeechEndpoint != b.SpeechEndpoint)
	add("model", a.Model != b.Model)
	add("token", a.Token != b.Token)
	add("voice", a.Voice != b.Voice)
	add("decisionModel", a.DecisionModel != b.DecisionModel)
	add("ackTask", a.AckTask != b.AckTask)
	add("ackLookup", a.AckLookup != b.AckLookup)
	add("instructions", a.Instructions != b.Instructions)
	add("assistantName", a.AssistantName != b.AssistantName)
	add("system", a.System != b.System)
	add("wakeModel", a.WakeModel != b.WakeModel)
	add("memoryOn", a.MemoryOn != b.MemoryOn)
	add("ackPrefetch", a.AckPrefetch != b.AckPrefetch)
	add("ackSideTalk", a.AckSideTalk != b.AckSideTalk)
	add("ackFastPath", a.AckFastPath != b.AckFastPath)
	add("reasoningEffort", a.V2.ReasoningEffort != b.V2.ReasoningEffort)
	add("hearTimeoutSeconds", a.V2.HearTimeoutSeconds != b.V2.HearTimeoutSeconds)
	add("hearMaxTokens", a.V2.HearMaxTokens != b.V2.HearMaxTokens)
	add("recentTurns", a.RecentTurns != b.RecentTurns)
	add("volume", a.Volume != b.Volume)
	return out
}

func (a *App) postForget(w http.ResponseWriter, r *http.Request) {
	if !a.requireSession(w, r) {
		return
	}
	_ = osRemove(a.Paths.WpaConf)
	if err := writeEmpty(a.Paths.SetupRequested); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) getMemory(w http.ResponseWriter, r *http.Request) {
	if !a.requireSession(w, r) {
		return
	}
	if a.Mem == nil {
		http.Error(w, "memory unavailable", http.StatusServiceUnavailable)
		return
	}
	b, n := a.Mem.Stats()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int{"bytes": b, "entries": n})
}

func (a *App) getExport(w http.ResponseWriter, r *http.Request) {
	if !a.requireSession(w, r) {
		return
	}
	if a.Mem == nil {
		http.Error(w, "memory unavailable", http.StatusServiceUnavailable)
		return
	}
	b, err := a.Mem.Export()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="opendot-memory.zip"`)
	_, _ = w.Write(b)
}

func (a *App) postImport(w http.ResponseWriter, r *http.Request) {
	if !a.requireSession(w, r) {
		return
	}
	if a.Mem == nil {
		http.Error(w, "memory unavailable", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := r.ParseMultipartForm(2 << 20); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fh, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer fh.Close()
	_ = hdr
	b, err := io.ReadAll(io.LimitReader(fh, 2<<20+1))
	if err != nil || len(b) > 2<<20 {
		http.Error(w, "import too large", http.StatusBadRequest)
		return
	}
	if err := a.Mem.Import(b); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) postClear(w http.ResponseWriter, r *http.Request) {
	if !a.requireSession(w, r) {
		return
	}
	if a.Mem == nil {
		http.Error(w, "memory unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil || r.Form.Get("confirm") != "clear" {
		http.Error(w, "confirm=clear required", http.StatusBadRequest)
		return
	}
	_ = osRemove(filepath.Join(filepath.Dir(a.Paths.Config), "memory.json"))
	if err := a.Mem.Clear(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) postReset(w http.ResponseWriter, r *http.Request) {
	if !a.requireSession(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil || r.Form.Get("confirm") != "factory" {
		http.Error(w, "confirm=factory required", http.StatusBadRequest)
		return
	}
	_ = osRemove(a.Paths.Config)
	_ = osRemove(a.Paths.WpaConf)
	_ = osRemove(a.Paths.AnnouncePending)
	_ = osRemove(filepath.Join(filepath.Dir(a.Paths.Config), "memory.json"))
	if a.Mem != nil {
		// v2 store (§4.4): Clear removes CORE.md, every week file, and the
		// index — not just the legacy memory.json above.
		_ = a.Mem.Clear()
	}
	if err := writeEmpty(a.Paths.SetupRequested); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) requireSession(w http.ResponseWriter, r *http.Request) bool {
	if a.sessionOK(r) {
		return true
	}
	http.Error(w, "PIN required", http.StatusUnauthorized)
	return false
}

func (a *App) sessionOK(r *http.Request) bool {
	c, err := r.Cookie("od")
	if err != nil || c.Value == "" {
		return false
	}
	a.mu.Lock()
	_, ok := a.sessions[c.Value]
	a.mu.Unlock()
	return ok
}

func (a *App) setSession(w http.ResponseWriter) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		log.Printf("[setup] session: %v", err)
		return
	}
	val := hex.EncodeToString(buf)
	a.mu.Lock()
	a.sessions[val] = struct{}{}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: "od", Value: val, Path: "/", MaxAge: 43200,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (a *App) wakeOptions(cur string) []wakeOpt {
	seen := map[string]bool{}
	var out []wakeOpt
	for _, id := range wakeModels {
		seen[id] = true
		out = append(out, wakeOpt{ID: id, Selected: id == cur})
	}
	if cur != "" && !seen[cur] {
		out = append(out, wakeOpt{ID: cur, Selected: true})
	}
	return out
}

type pageView struct {
	Setup             bool
	Joining           bool
	JoinedSSID        string
	JoiningPrimaryURL string
	JoiningShowUnique bool
	SetPIN            bool
	AskPIN            bool
	Err               string
	Notice            string
	ScanErr           string
	Networks          []wifi.Network
	Cfg               opendotcfg.File
	TokenSet          bool
	Temp              string
	Wake              []wakeOpt
	IP                string
	UniqueHost        string
	ShortHost         string
	PrimaryHost       string
	ShowShortHost     bool
	MemBytes          int
	MemEntries        int
	MemCoreTokens     int
}

type wakeOpt struct {
	ID       string
	Selected bool
}

func lanIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "Not on the home network"
	}
	for _, ifc := range ifaces {
		if ifc.Name != "wlan0" {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			break
		}
		for _, ad := range addrs {
			ipnet, ok := ad.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil || ipnet.IP.IsLoopback() {
				continue
			}
			if ipnet.IP.String() == "192.168.4.1" {
				continue
			}
			return ipnet.IP.String()
		}
	}
	return "Not on the home network"
}

type errString string

func (e errString) Error() string { return string(e) }
