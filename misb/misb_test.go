package misb

import (
	"bytes"
	"testing"
	"time"

	"github.com/Eyevinn/mp4ff/avc"
	"github.com/Eyevinn/mp4ff/hevc"
	"github.com/Eyevinn/mp4ff/sei"
)

func TestUserData_RoundTrip(t *testing.T) {
	ts := Timestamp{Micros: 0x0102030405060708, Status: StatusDiscontinuity}
	for _, codec := range []Codec{H264, H265} {
		payload := UserDataPayload(codec, ts)
		uuid := codec.UUID()
		want := append(uuid[:], 0x40, 0x01, 0x02, 0xff, 0x03, 0x04, 0xff, 0x05, 0x06, 0xff, 0x07, 0x08)
		if !bytes.Equal(payload, want) {
			t.Errorf("codec %d: payload % x, want % x", codec, payload, want)
		}
		got, ok := ParseUserData(payload)
		if !ok || got != ts {
			t.Errorf("codec %d: parsed %+v (%v), want %+v", codec, got, ok, ts)
		}
		if !got.Discontinuity() {
			t.Error("discontinuity not reported")
		}
	}
}

func TestParseUserData_Rejects(t *testing.T) {
	valid := UserDataPayload(H264, Timestamp{Micros: 1})
	tests := map[string][]byte{
		"short":            valid[:len(valid)-1],
		"other UUID":       append([]byte("someone else's!!"), valid[uuidLen:]...),
		"no 0xff in place": append(append([]byte{}, valid[:uuidLen+3]...), append([]byte{0}, valid[uuidLen+4:]...)...),
	}
	for name, payload := range tests {
		if _, ok := ParseUserData(payload); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMISPTime(t *testing.T) {
	utc := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	micros := FromTime(utc)
	// MISP time runs 28.999918 s ahead of UTC since 2017
	if want := uint64(utc.UnixMicro()) + 28_999_918; micros != want {
		t.Errorf("FromTime = %d, want %d", micros, want)
	}
	if back := (Timestamp{Micros: micros}).Time(); !back.Equal(utc) {
		t.Errorf("Time = %v, want %v", back, utc)
	}
}

// annexB joins NAL units with start codes
func annexB(nalus ...[]byte) []byte {
	var b []byte
	for _, n := range nalus {
		b = append(b, 0, 0, 0, 1)
		b = append(b, n...)
	}
	return b
}

func TestFromAccessUnit(t *testing.T) {
	ts := Timestamp{Micros: FromTime(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC))}
	other := sei.NewSEIData(sei.SEIUserDataUnregisteredType, append([]byte("someone else's!!"), 1, 2, 3))

	t.Run("H.264", func(t *testing.T) {
		seiNALU, err := avc.CreateSEINalu([]sei.SEIMessage{other, sei.NewSEIData(sei.SEIUserDataUnregisteredType, UserDataPayload(H264, ts))})
		if err != nil {
			t.Fatal(err)
		}
		aud := []byte{0x09, 0xf0}
		idr := []byte{0x65, 0x88, 0x84, 0x00}
		if got, ok := FromAccessUnit(H264, annexB(aud, seiNALU, idr)); !ok || got != ts {
			t.Errorf("got %+v (%v), want %+v", got, ok, ts)
		}
		// SEI after the first slice isn't part of the picture's prefix
		if _, ok := FromAccessUnit(H264, annexB(aud, idr, seiNALU)); ok {
			t.Error("read SEI after the slice")
		}
	})
	t.Run("H.265", func(t *testing.T) {
		seiNALU, err := hevc.CreateSEINalu([]sei.SEIMessage{sei.NewSEIData(sei.SEIUserDataUnregisteredType, UserDataPayload(H265, ts))})
		if err != nil {
			t.Fatal(err)
		}
		aud := []byte{0x46, 0x01, 0x50}
		idr := []byte{0x26, 0x01, 0xaf, 0x00}
		if got, ok := FromAccessUnit(H265, annexB(aud, seiNALU, idr)); !ok || got != ts {
			t.Errorf("got %+v (%v), want %+v", got, ok, ts)
		}
		if _, ok := FromAccessUnit(H265, annexB(aud, idr)); ok {
			t.Error("found a time stamp in an access unit without one")
		}
	})
}
