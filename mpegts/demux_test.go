package mpegts

import (
	"os"
	"testing"
)

func TestParsePESHeader(t *testing.T) {
	// video PES header with PTS 0x1_2345_6789 and DTS 0x0_0000_0001
	data := []byte{
		0x00, 0x00, 0x01, 0xe0, 0x00, 0x00, 0x80, 0xc0, 0x0a,
		0x39, 0x8d, 0x15, 0xcf, 0x13, // PTS
		0x11, 0x00, 0x01, 0x00, 0x03, // DTS
		0x00, 0x00, 0x00, 0x01, 0x09,
	}
	hdr, err := ParsePESHeader(data)
	if err != nil {
		t.Fatal(err)
	}
	if !hdr.HasPTS || hdr.PTS != 0x123456789 {
		t.Errorf("PTS = %#x (%v), want 0x123456789", hdr.PTS, hdr.HasPTS)
	}
	if !hdr.HasDTS || hdr.DTS != 1 {
		t.Errorf("DTS = %#x (%v), want 1", hdr.DTS, hdr.HasDTS)
	}
	if hdr.Len != 19 {
		t.Errorf("Len = %d, want 19", hdr.Len)
	}

	if _, err := ParsePESHeader([]byte{0x47, 0x00, 0x01, 0xe0, 0, 0}); err != ErrInvalidPES {
		t.Errorf("missing start code: err = %v, want ErrInvalidPES", err)
	}
}

func TestPacket_PCR(t *testing.T) {
	af := []byte{afFlagPCR, 0x12, 0x34, 0x56, 0x78, 0x80 | 0x7e, 0x00}
	buf := make([]byte, PacketLen)
	if err := CreatePacket(0x100).WithAdaptationField(af).ToBytes(buf); err != nil {
		t.Fatal(err)
	}
	var pkt Packet
	if err := pkt.FromBytes(buf); err != nil {
		t.Fatal(err)
	}
	pcr, ok := pkt.PCR()
	if want := uint64(0x12345678)<<1 | 1; !ok || pcr != want {
		t.Errorf("PCR = %#x (%v), want %#x", pcr, ok, want)
	}
}

func TestVideoDemuxer(t *testing.T) {
	tests := []struct {
		file       string
		streamType byte
		frames     int
	}{
		{"h264.ts", StreamTypeH264, 25},
		{"h265.ts", StreamTypeH265, 25},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			data, err := os.ReadFile(tt.file)
			if err != nil {
				t.Fatal(err)
			}

			d := NewVideoDemuxer()
			var pcrs, aus int
			var lastPCR uint64
			d.OnPCR = func(pcr uint64, _ bool) {
				if pcrs > 0 && pcr <= lastPCR {
					t.Errorf("PCR %d not after %d", pcr, lastPCR)
				}
				lastPCR = pcr
				pcrs++
			}
			d.OnAccessUnit = func(au *AccessUnit) {
				if !au.HasPTS {
					t.Error("access unit without PTS")
				}
				if len(au.Data) < 4 || au.Data[0] != 0 || au.Data[1] != 0 {
					t.Errorf("access unit doesn't start with a start code: % x", au.Data[:min(len(au.Data), 8)])
				}
				aus++
			}

			// feed in uneven chunks to exercise packet reassembly
			for len(data) > 0 {
				n := min(len(data), 1000)
				if _, err := d.Write(data[:n]); err != nil {
					t.Fatal(err)
				}
				data = data[n:]
			}
			d.Flush()

			if d.StreamType() != tt.streamType {
				t.Errorf("stream type = %#x, want %#x", d.StreamType(), tt.streamType)
			}
			if aus != tt.frames {
				t.Errorf("got %d access units, want %d", aus, tt.frames)
			}
			if pcrs == 0 {
				t.Error("no PCR reported")
			}
		})
	}
}
