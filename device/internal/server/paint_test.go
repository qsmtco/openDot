package server

import "testing"

func TestPaintSolid(t *testing.T) {
	ring := &recordingRing{}
	s := testServer(ring)
	if err := s.PaintSolid(0, 80, 180); err != nil {
		t.Fatal(err)
	}
	got := ring.last()
	if got.R != 0 || got.G != 80 || got.B != 180 || got.ID != 0 {
		t.Fatalf("%+v", got)
	}
	if err := (&Server{}).PaintSolid(1, 2, 3); err == nil {
		t.Fatal("expected an error when the ring is not up")
	}
}
