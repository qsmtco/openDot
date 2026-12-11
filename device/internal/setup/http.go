package setup

import (
	"bytes"
	"context"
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
	"github.com/wilbowes/EchoMuse/internal/clock"
	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/wifi"
	"golang.org/x/crypto/bcrypt"
)

//go:embed page.html static/logo.jpg
var pageFS embed.FS

// Memory is the settings page's view of the store. Nil means the memory
// package is not linked: those four routes answer 503.
type Memory interface {
	Stats() (bytes int, turns int)
	Export() ([]byte, error)
	Import(data []byte) error
	Clear() error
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

var fallbackModels = []string{"openai/gpt-audio", "openai/gpt-audio-mini"}

const (
	modelWarn      = "This model is not in the audio list. A text-only model will not speak."
	transcribeWarn = "Transcription is sent to a different host. That host's terms apply to the audio."
)

// App is the settings and setup HTTP API.
type App struct {
	Paths     Paths
	Mem       Memory
	SetVolume func(int)
	MDNS      func() MDNSInfo
	SpeakIP   func() bool

	mu        sync.Mutex
	sessions  map[string]struct{}
	scanAt    time.Time
	scan      []wifi.Network
	scanErr   string
	models    []string
	modelsAt  time.Time
	modelWarn string

	writeStation func([]byte, string) error
	scanFn       func() ([]wifi.Network, error)
	now          func() time.Time
	client       *http.Client
	allowFetch   bool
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
		models:       append([]string(nil), fallbackModels...),
		writeStation: wifi.WriteStationConf,
		scanFn:       wifi.Scan,
		now:          time.Now,
		client:       http.DefaultClient,
		allowFetch:   true,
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
	a.maybeRefreshModels()
	cfg := opendotcfg.Read(a.Paths.Config)
	view := a.baseView()
	view.Cfg = cfg
	view.Models = a.modelList()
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
	if hostsDiffer(cfg.TranscribeURL, cfg.Endpoint) {
		view.TranscribeWarn = transcribeWarn
	}
	a.mu.Lock()
	view.ModelWarn = a.modelWarn
	a.mu.Unlock()
	if a.Mem != nil {
		view.MemBytes, view.MemTurns = a.Mem.Stats()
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
	next.Endpoint = f.Get("endpoint")
	next.Model = f.Get("model")
	if tok := strings.TrimSpace(f.Get("token")); tok != "" {
		next.Token = tok
	}
	next.Voice = f.Get("voice")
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
	if _, ok := f["transcribeUrl"]; ok {
		next.TranscribeURL = f.Get("transcribeUrl")
	}
	if _, ok := f["transcribeModel"]; ok {
		next.TranscribeModel = f.Get("transcribeModel")
	}
	if _, ok := f["cleanupUrl"]; ok {
		next.CleanupURL = f.Get("cleanupUrl")
	}
	if _, ok := f["cleanupModel"]; ok {
		next.CleanupModel = f.Get("cleanupModel")
	}
	if _, ok := f["cleanupOn"]; ok {
		next.CleanupOn = f.Get("cleanupOn") == "1"
	}
	next.MemoryOn = f.Get("memoryOn") == "1"
	if n, err := strconv.Atoi(f.Get("recentTurns")); err == nil {
		if n < 10 {
			n = 10
		}
		if n > 20 {
			n = 20
		}
		next.RecentTurns = n
	}
	if n, err := strconv.Atoi(f.Get("summaryEvery")); err == nil {
		if n < 5 {
			n = 5
		}
		if n > 30 {
			n = 30
		}
		next.SummaryEvery = n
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
	if err := opendotcfg.Save(a.Paths.Config, next); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("settings saved %s", strings.Join(changedFields(prev, next), " "))
	a.mu.Lock()
	if !contains(a.models, next.Model) {
		a.modelWarn = modelWarn
	} else {
		a.modelWarn = ""
	}
	a.mu.Unlock()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func changedFields(a, b opendotcfg.File) []string {
	var out []string
	add := func(name string, diff bool) {
		if diff {
			out = append(out, name)
		}
	}
	add("endpoint", a.Endpoint != b.Endpoint)
	add("model", a.Model != b.Model)
	add("token", a.Token != b.Token)
	add("voice", a.Voice != b.Voice)
	add("system", a.System != b.System)
	add("wakeModel", a.WakeModel != b.WakeModel)
	add("transcribeUrl", a.TranscribeURL != b.TranscribeURL)
	add("transcribeModel", a.TranscribeModel != b.TranscribeModel)
	add("cleanupUrl", a.CleanupURL != b.CleanupURL)
	add("cleanupModel", a.CleanupModel != b.CleanupModel)
	add("cleanupOn", a.CleanupOn != b.CleanupOn)
	add("memoryOn", a.MemoryOn != b.MemoryOn)
	add("recentTurns", a.RecentTurns != b.RecentTurns)
	add("summaryEvery", a.SummaryEvery != b.SummaryEvery)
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
	_ = json.NewEncoder(w).Encode(map[string]int{"bytes": b, "turns": n})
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
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="opendot-memory.json"`)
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
	if a.Mem != nil {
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

func (a *App) maybeRefreshModels() {
	a.mu.Lock()
	stale := a.now().Sub(a.modelsAt) > time.Hour
	a.mu.Unlock()
	if !a.allowFetch || (!stale && !a.modelsAt.IsZero()) {
		return
	}
	go a.fetchModels()
}

func (a *App) fetchModels() {
	_ = clock.EnsureSynced(context.Background(), opendotcfg.Read(a.Paths.Config).Endpoint)
	req, err := http.NewRequest(http.MethodGet, "https://openrouter.ai/api/v1/models?output_modalities=audio", nil)
	if err != nil {
		return
	}
	resp, err := a.client.Do(req)
	if err != nil {
		log.Printf("[setup] models: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("[setup] models: http %d", resp.StatusCode)
		return
	}
	var body struct {
		Data []struct {
			ID   string `json:"id"`
			Arch struct {
				In  []string `json:"input_modalities"`
				Out []string `json:"output_modalities"`
			} `json:"architecture"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		log.Printf("[setup] models: %v", err)
		return
	}
	var ids []string
	for _, m := range body.Data {
		if has(m.Arch.In, "text") && has(m.Arch.In, "audio") && has(m.Arch.Out, "audio") {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	a.mu.Lock()
	a.models = ids
	a.modelsAt = a.now()
	a.mu.Unlock()
}

func (a *App) modelList() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.models) == 0 {
		return append([]string(nil), fallbackModels...)
	}
	return append([]string(nil), a.models...)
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
	Models            []string
	Wake              []wakeOpt
	ModelWarn         string
	TranscribeWarn    string
	IP                string
	UniqueHost        string
	ShortHost         string
	PrimaryHost       string
	ShowShortHost     bool
	MemBytes          int
	MemTurns          int
}

type wakeOpt struct {
	ID       string
	Selected bool
}

func hostsDiffer(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	return !strings.EqualFold(ua.Host, ub.Host)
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

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func has(ss []string, s string) bool {
	for _, x := range ss {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

type errString string

func (e errString) Error() string { return string(e) }
