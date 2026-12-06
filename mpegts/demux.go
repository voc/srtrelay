package mpegts

import (
	"errors"
	"io"
)

// TimestampWrap is the modulus of 33-bit MPEG-TS timestamps: PTS, DTS and the PCR base, all at 90 kHz.
const TimestampWrap = 1 << 33

// TimestampHz is the clock rate of PTS, DTS and the PCR base.
const TimestampHz = 90000

// Adaptation field flags (ISO/IEC 13818-1 2.4.3.4)
const (
	afFlagDiscontinuity = 0x80
	afFlagPCR           = 0x10
	afPCRLen            = 6
)

// PES constants (ISO/IEC 13818-1 2.4.3.6)
const (
	pesOptionalHeaderLen = 9 // through PES_header_data_length
	pesTimestampLen      = 5
	pesFlagsPTS          = 0x2
	pesFlagsPTSDTS       = 0x3
)

// ErrInvalidPES is returned for data that does not start with a PES packet header
var ErrInvalidPES = errors.New("invalid PES header")

// PCR returns the 90 kHz base of the packet's program clock reference, if it carries one
func (pkt *Packet) PCR() (uint64, bool) {
	af := pkt.adaptationField
	if len(af) < 1+afPCRLen || af[0]&afFlagPCR == 0 {
		return 0, false
	}
	base := uint64(af[1])<<25 | uint64(af[2])<<17 | uint64(af[3])<<9 | uint64(af[4])<<1 | uint64(af[5])>>7
	return base, true
}

// Discontinuity reports the adaptation field's discontinuity_indicator
func (pkt *Packet) Discontinuity() bool {
	af := pkt.adaptationField
	return len(af) > 0 && af[0]&afFlagDiscontinuity != 0
}

// PESHeader holds the fields of a PES packet header that srtrelay uses
type PESHeader struct {
	StreamID byte
	PTS      uint64
	DTS      uint64
	HasPTS   bool
	HasDTS   bool
	// Len is the length of the header, the elementary stream data follows it
	Len int
}

// hasOptionalHeader reports whether PES packets of a stream_id carry the optional header (Table 2-21)
func hasOptionalHeader(streamID byte) bool {
	switch streamID {
	case 0xbc, 0xbe, 0xbf, 0xf0, 0xf1, 0xf2, 0xf8, 0xff:
		return false
	}
	return true
}

func parseTimestamp(b []byte) uint64 {
	return uint64(b[0]>>1&0x07)<<30 | uint64(b[1])<<22 | uint64(b[2]>>1)<<15 | uint64(b[3])<<7 | uint64(b[4]>>1)
}

// ParsePESHeader parses the PES packet header at the start of b
func ParsePESHeader(b []byte) (PESHeader, error) {
	if len(b) < PESHeaderSize || b[0] != 0 || b[1] != 0 || b[2] != 1 {
		return PESHeader{}, ErrInvalidPES
	}
	h := PESHeader{StreamID: b[3], Len: PESHeaderSize}
	if !hasOptionalHeader(h.StreamID) {
		return h, nil
	}
	if len(b) < pesOptionalHeaderLen {
		return h, io.ErrUnexpectedEOF
	}
	h.Len = pesOptionalHeaderLen + int(b[8])
	if len(b) < h.Len {
		return h, io.ErrUnexpectedEOF
	}
	flags := b[7] >> 6
	if flags&pesFlagsPTS != 0 {
		if h.Len < pesOptionalHeaderLen+pesTimestampLen {
			return h, ErrInvalidPES
		}
		h.PTS = parseTimestamp(b[pesOptionalHeaderLen:])
		h.HasPTS = true
	}
	if flags == pesFlagsPTSDTS {
		if h.Len < pesOptionalHeaderLen+2*pesTimestampLen {
			return h, ErrInvalidPES
		}
		h.DTS = parseTimestamp(b[pesOptionalHeaderLen+pesTimestampLen:])
		h.HasDTS = true
	}
	return h, nil
}

// AccessUnit is the start of a video PES packet, which normally carries one coded picture
type AccessUnit struct {
	StreamType byte
	PTS        uint64
	HasPTS     bool
	// Data holds the start of the elementary stream data (Annex B), at most VideoDemuxer.MaxPrefix bytes
	Data []byte
}

// DefaultMaxPrefix is how much of each video PES packet a VideoDemuxer keeps by default.
// Parameter sets and SEI precede the slice data of a picture, so a prefix holds them.
const DefaultMaxPrefix = 64 * 1024

// VideoDemuxer follows the first H.264 or H.265 stream of the first program of a transport stream.
// It reports the program's clock references and each PES packet of the video stream.
type VideoDemuxer struct {
	// OnPCR is called with the 90 kHz base of each PCR of the program
	OnPCR func(pcr uint64, discontinuity bool)
	// OnAccessUnit is called when a video PES packet is complete; au is only valid during the call
	OnAccessUnit func(au *AccessUnit)
	// MaxPrefix bounds how much of each PES packet is kept
	MaxPrefix int

	pmtPID     uint16
	hasPMT     bool
	pcrPID     uint16
	hasPCR     bool
	videoPID   uint16
	hasVideo   bool
	streamType byte

	cur     AccessUnit
	inPES   bool
	lastCC  byte
	ccValid bool

	rest []byte // partial packet carried over to the next Write
	pkt  Packet
}

// NewVideoDemuxer creates a VideoDemuxer
func NewVideoDemuxer() *VideoDemuxer {
	return &VideoDemuxer{MaxPrefix: DefaultMaxPrefix}
}

// StreamType returns the stream type of the followed video stream, 0 before the PMT is seen
func (d *VideoDemuxer) StreamType() byte {
	return d.streamType
}

// Write feeds transport stream data, which may split packets anywhere
func (d *VideoDemuxer) Write(data []byte) (int, error) {
	n := len(data)
	if len(d.rest) > 0 {
		need := PacketLen - len(d.rest)
		if len(data) < need {
			d.rest = append(d.rest, data...)
			return n, nil
		}
		d.rest = append(d.rest, data[:need]...)
		data = data[need:]
		d.packet(d.rest)
		d.rest = d.rest[:0]
	}
	for len(data) >= PacketLen {
		if data[0] != SyncByte {
			// resynchronize on the next sync byte
			data = data[1:]
			continue
		}
		d.packet(data[:PacketLen])
		data = data[PacketLen:]
	}
	if len(data) > 0 && data[0] == SyncByte {
		d.rest = append(d.rest, data...)
	}
	return n, nil
}

// Flush completes the PES packet in progress
func (d *VideoDemuxer) Flush() {
	d.finishPES()
}

func (d *VideoDemuxer) packet(b []byte) {
	if err := d.pkt.FromBytes(b); err != nil {
		return
	}
	pkt := &d.pkt
	pid := pkt.PID()

	// tables are read from their first packet only, larger sections are ignored
	switch {
	case pid == PIDPAT:
		if pkt.PUSI() {
			d.parsePAT(pkt.Payload())
		}
		return
	case d.hasPMT && pid == d.pmtPID:
		if pkt.PUSI() {
			d.parsePMT(pkt.Payload())
		}
		return
	}

	if d.hasPCR && pid == d.pcrPID && d.OnPCR != nil {
		if pcr, ok := pkt.PCR(); ok {
			d.OnPCR(pcr, pkt.Discontinuity())
		}
	}

	if d.hasVideo && pid == d.videoPID {
		d.videoPacket(pkt)
	}
}

func (d *VideoDemuxer) videoPacket(pkt *Packet) {
	payload := pkt.Payload()
	if payload == nil {
		return
	}

	// continuity check, a gap loses the PES packet in progress
	cc := pkt.Continuity()
	if d.ccValid && !pkt.Discontinuity() {
		if cc == d.lastCC {
			return // duplicate packet
		}
		if cc != (d.lastCC+1)&ContinuityHdrMask {
			d.inPES = false
		}
	}
	d.lastCC = cc
	d.ccValid = true

	if pkt.PUSI() {
		d.finishPES()
		hdr, err := ParsePESHeader(payload)
		if err != nil {
			return
		}
		d.inPES = true
		d.cur.StreamType = d.streamType
		d.cur.PTS = hdr.PTS
		d.cur.HasPTS = hdr.HasPTS
		d.cur.Data = d.cur.Data[:0]
		payload = payload[hdr.Len:]
	}
	if !d.inPES {
		return
	}
	if room := d.MaxPrefix - len(d.cur.Data); room > 0 {
		d.cur.Data = append(d.cur.Data, payload[:min(room, len(payload))]...)
	}
}

func (d *VideoDemuxer) finishPES() {
	if !d.inPES {
		return
	}
	d.inPES = false
	if d.OnAccessUnit != nil {
		d.OnAccessUnit(&d.cur)
	}
}

func (d *VideoDemuxer) parsePAT(payload []byte) {
	section, hdr, ok := psiSection(payload, TableTypePAT)
	if !ok {
		return
	}
	for _, program := range PATPrograms(section, hdr) {
		if program.ProgramNumber == 0 {
			continue
		}
		if !d.hasPMT || d.pmtPID != program.PID {
			d.pmtPID = program.PID
			d.hasPMT = true
			d.hasPCR = false
			d.resetVideo()
		}
		return
	}
}

func (d *VideoDemuxer) parsePMT(payload []byte) {
	section, hdr, ok := psiSection(payload, TableTypePMT)
	if !ok {
		return
	}
	pcrPID, streams := PMTStreams(section, hdr)
	d.pcrPID = pcrPID
	d.hasPCR = pcrPID != PIDNull
	for _, stream := range streams {
		if stream.StreamType != StreamTypeH264 && stream.StreamType != StreamTypeH265 {
			continue
		}
		if !d.hasVideo || d.videoPID != stream.PID || d.streamType != stream.StreamType {
			d.resetVideo()
			d.videoPID = stream.PID
			d.streamType = stream.StreamType
			d.hasVideo = true
		}
		return
	}
}

func (d *VideoDemuxer) resetVideo() {
	d.hasVideo = false
	d.inPES = false
	d.ccValid = false
}

// psiSection locates a complete, current PSI section of the given table in a PUSI packet payload
func psiSection(payload []byte, tableID byte) ([]byte, *PSIHeader, bool) {
	if len(payload) < 1 {
		return nil, nil, false
	}
	start := 1 + int(payload[0])
	if start >= len(payload) {
		return nil, nil, false
	}
	section := payload[start:]
	hdr, err := ParsePSIHeader(section)
	if err != nil || hdr.tableID != tableID || !hdr.currentNext {
		return nil, nil, false
	}
	return section, hdr, true
}
