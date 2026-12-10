package clock

import (
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func buildSNTPResponse(t time.Time, li uint8, stratum uint8) [48]byte {
	var pkt [48]byte
	pkt[0] = (li << 6) | (4 << 3) | 4 // VN=4, Mode=4 (server)
	pkt[1] = stratum
	sec := uint32(t.Unix() + ntpEpochOffset)
	binary.BigEndian.PutUint32(pkt[40:44], sec)
	return pkt
}

func startFakeSNTP(t *testing.T, reply [48]byte) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		var buf [64]byte
		n, addr, err := pc.ReadFrom(buf[:])
		if err != nil || n < 48 {
			return
		}
		_, _ = pc.WriteTo(reply[:], addr)
	}()
	return pc.LocalAddr().String()
}

func TestSyncOnceUsesSNTPFirst(t *testing.T) {
	boot := time.Date(2010, 1, 1, 0, 0, 5, 0, time.UTC)
	want := time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC)
	srvAddr := startFakeSNTP(t, buildSNTPResponse(want, 0, 2))

	var stepped int64
	s := &Syncer{
		NTPServers: []string{srvAddr},
		Now:        func() time.Time { return boot },
		Step: func(ms int64) error {
			stepped = ms
			return nil
		},
	}

	got, src, err := s.SyncOnce(context.Background(), "")
	if err != nil {
		t.Fatalf("SyncOnce error: %v", err)
	}
	if !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if stepped != want.UnixMilli() {
		t.Fatalf("stepped %d, want %d", stepped, want.UnixMilli())
	}
	if src != "ntp:"+srvAddr {
		t.Fatalf("unexpected source %q", src)
	}
}

func TestSyncOnceFallsBackToHTTPDateWithoutFollowingHTTPSRedirect(t *testing.T) {
	boot := time.Date(2010, 1, 1, 0, 0, 5, 0, time.UTC)
	want := time.Date(2026, 12, 9, 22, 15, 0, 0, time.UTC)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("expected HEAD, got %s", r.Method)
		}
		w.Header().Set("Date", want.Format(http.TimeFormat))
		w.Header().Set("Location", "https://openrouter.example.invalid/")
		w.WriteHeader(http.StatusMovedPermanently)
	}))
	defer ts.Close()

	// Dead UDP port forces SNTP failure and exercises HTTP Date fallback.
	deadPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := deadPC.LocalAddr().String()
	_ = deadPC.Close()

	var stepped int64
	s := &Syncer{
		NTPServers: []string{deadAddr},
		Now:        func() time.Time { return boot },
		Step: func(ms int64) error {
			stepped = ms
			return nil
		},
	}

	got, src, err := s.SyncOnce(context.Background(), ts.URL+"/api/v1/chat/completions")
	if err != nil {
		t.Fatalf("SyncOnce fallback error: %v", err)
	}
	if !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if stepped != want.UnixMilli() {
		t.Fatalf("stepped %d, want %d", stepped, want.UnixMilli())
	}
	if src != "http:"+ts.URL+"/" {
		t.Fatalf("unexpected source %q", src)
	}
}

func TestSyncOnceRejectsBogusTimeAndSkipsWhenAlreadySynced(t *testing.T) {
	bogus := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)
	srvAddr := startFakeSNTP(t, buildSNTPResponse(bogus, 0, 2))

	calls := 0
	s := &Syncer{
		NTPServers: []string{srvAddr},
		Now:        func() time.Time { return bogus },
		Step: func(int64) error {
			calls++
			return nil
		},
	}
	if _, _, err := s.SyncOnce(context.Background(), ""); err == nil {
		t.Fatal("expected bogus 2010 SNTP timestamp to be rejected")
	}
	if calls != 0 {
		t.Fatalf("Step called %d times on bogus timestamp", calls)
	}

	now2026 := time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now2026 }
	got, src, err := s.SyncOnce(context.Background(), "")
	if err != nil {
		t.Fatalf("already-synced SyncOnce error: %v", err)
	}
	if !got.Equal(now2026) || src != "already-synced" || calls != 0 {
		t.Fatalf("got=(%v, %q, calls=%d), want (%v, already-synced, 0)", got, src, calls, now2026)
	}
}

func TestPlainHTTPDateURL(t *testing.T) {
	u, ok := plainHTTPDateURL("https://openrouter.ai/api/v1/chat/completions")
	if !ok || u != "http://openrouter.ai/" {
		t.Fatalf("got (%q, %v), want (http://openrouter.ai/, true)", u, ok)
	}
	if _, ok := plainHTTPDateURL("https://127.0.0.1:8443/v1"); ok {
		t.Fatal("https loopback has no port-80 assumption and should return false")
	}
	u, ok = plainHTTPDateURL("http://127.0.0.1:18080/v1")
	if !ok || u != "http://127.0.0.1:18080/" {
		t.Fatalf("got (%q, %v), want (http://127.0.0.1:18080/, true)", u, ok)
	}
}
