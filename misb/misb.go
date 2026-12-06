// Package misb reads and writes MISB ST 0604 Precision Time Stamps in H.264 and H.265 access units.
//
// ST 0604 carries a Precision Time Stamp, a count of microseconds of MISP time (MISB ST 0603), in
// a user_data_unregistered SEI message on every frame (ST 0604.3-07). A 16-byte UUID identifies
// the message, and 12 bytes of data follow it: a status byte, then the 8-byte time stamp in
// two-byte pairs separated by 0xFF bytes that prevent start code emulation (ST 0604.3 Table 2).
// GStreamer's gst_video_sei_user_data_unregistered_parse_precision_time_stamp
// (gst-libs/gst/video/video-sei.c) reads the same layout.
package misb

import (
	"bytes"
	"time"

	"github.com/Eyevinn/mp4ff/avc"
	"github.com/Eyevinn/mp4ff/hevc"
	"github.com/Eyevinn/mp4ff/sei"
)

// Codec selects the bitstream syntax of an access unit
type Codec int

// Supported codecs
const (
	H264 Codec = iota
	H265
)

// UUIDs that identify a Precision Time Stamp in user_data_unregistered SEI
var (
	// UUIDH264 is the ASCII string MISPmicrosectime (ST 0604.3 Table 1)
	UUIDH264 = [16]byte{'M', 'I', 'S', 'P', 'm', 'i', 'c', 'r', 'o', 's', 'e', 'c', 't', 'i', 'm', 'e'}
	// UUIDH265 is a8687dd4-d759-3758-a5ce-f0338b6545f1, as GStreamer's video-sei.h has it
	// (H265_MISP_MICROSECONDS). ST 0604.3 covers only MPEG-2 and H.264; ST 0604.4, which adds
	// H.265, hasn't been read.
	UUIDH265 = [16]byte{0xa8, 0x68, 0x7d, 0xd4, 0xd7, 0x59, 0x37, 0x58, 0xa5, 0xce, 0xf0, 0x33, 0x8b, 0x65, 0x45, 0xf1}
)

// UUID returns the UUID ST 0604 gives a codec
func (c Codec) UUID() [16]byte {
	if c == H265 {
		return UUIDH265
	}
	return UUIDH264
}

const (
	uuidLen = 16
	// dataLen is the status byte and the 11-byte modified time stamp
	dataLen = 12
	// emulationPrevention separates the pairs of time stamp bytes
	emulationPrevention = 0xff
	// StatusDiscontinuity is set in the status byte when time hasn't incremented normally since
	// the previous time stamp (status bit 6, defined in MISB ST 0603)
	StatusDiscontinuity = 0x40
)

// MISPOffset is how far MISP time runs ahead of UTC. MISP time is TAI - 8.000082 s (ST 0603.5
// section 6, as misb-rs and Sightline's EAN-KLV Metadata note cite it), and TAI - UTC has been
// 37 s since 2017-01-01: IERS Bulletin C 72 (2026-07-06) announced no leap second for the end
// of 2026. A leap second announced later changes this constant.
const MISPOffset = 37*time.Second - 8_000_082*time.Microsecond

// Timestamp is a Precision Time Stamp with its status
type Timestamp struct {
	// Micros counts microseconds of MISP time since 1970-01-01T00:00:00Z
	Micros uint64
	Status byte
}

// Discontinuity reports whether the status marks a discontinuity
func (t Timestamp) Discontinuity() bool {
	return t.Status&StatusDiscontinuity != 0
}

// Time converts the time stamp to UTC
func (t Timestamp) Time() time.Time {
	return time.UnixMicro(int64(t.Micros)).Add(-MISPOffset)
}

// FromTime returns the MISP time of a time, in microseconds
func FromTime(t time.Time) uint64 {
	return uint64(t.Add(MISPOffset).UnixMicro())
}

// ParseUserData reads a Precision Time Stamp from the payload of a user_data_unregistered SEI
// message: its UUID followed by its data. Either UUID is accepted with either codec.
func ParseUserData(payload []byte) (Timestamp, bool) {
	if len(payload) < uuidLen+dataLen {
		return Timestamp{}, false
	}
	if !bytes.Equal(payload[:uuidLen], UUIDH264[:]) && !bytes.Equal(payload[:uuidLen], UUIDH265[:]) {
		return Timestamp{}, false
	}
	d := payload[uuidLen:]
	if d[3] != emulationPrevention || d[6] != emulationPrevention || d[9] != emulationPrevention {
		return Timestamp{}, false
	}
	micros := uint64(d[1])<<56 | uint64(d[2])<<48 | uint64(d[4])<<40 | uint64(d[5])<<32 |
		uint64(d[7])<<24 | uint64(d[8])<<16 | uint64(d[10])<<8 | uint64(d[11])
	return Timestamp{Micros: micros, Status: d[0]}, true
}

// UserDataPayload returns the payload of the user_data_unregistered SEI message that carries a
// time stamp in a codec's stream
func UserDataPayload(codec Codec, t Timestamp) []byte {
	uuid := codec.UUID()
	m := t.Micros
	return append(uuid[:],
		t.Status,
		byte(m>>56), byte(m>>48), emulationPrevention,
		byte(m>>40), byte(m>>32), emulationPrevention,
		byte(m>>24), byte(m>>16), emulationPrevention,
		byte(m>>8), byte(m),
	)
}

// FromAccessUnit returns the Precision Time Stamp of an access unit in Annex B format, if it
// carries one. H.264 SEI precedes the first slice; H.265 time stamps are read from prefix and
// suffix SEI.
func FromAccessUnit(codec Codec, data []byte) (Timestamp, bool) {
	for _, nalu := range avc.ExtractNalusFromByteStream(data) {
		var rbsp []byte
		switch codec {
		case H264:
			if len(nalu) < 1 {
				continue
			}
			switch avc.GetNaluType(nalu[0]) {
			case avc.NALU_NON_IDR, avc.NALU_IDR:
				return Timestamp{}, false
			case avc.NALU_SEI:
				rbsp = nalu[1:]
			}
		case H265:
			if len(nalu) < 2 {
				continue
			}
			switch hevc.GetNaluType(nalu[0]) {
			case hevc.NALU_SEI_PREFIX, hevc.NALU_SEI_SUFFIX:
				rbsp = nalu[2:]
			}
		}
		if rbsp == nil {
			continue
		}
		datas, _ := sei.ExtractSEIData(bytes.NewReader(rbsp))
		for i := range datas {
			if datas[i].Type() != sei.SEIUserDataUnregisteredType {
				continue
			}
			if t, ok := ParseUserData(datas[i].Payload()); ok {
				return t, true
			}
		}
	}
	return Timestamp{}, false
}
