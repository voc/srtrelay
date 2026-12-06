package mpegts

import (
	"encoding/binary"
	"io"
)

// PSI constants
const (
	PSIHeaderLen = 8
)

// PSI table type constants
const (
	TableTypePAT = 0x0
	TableTypePMT = 0x2
)

// Elementary Stream StreamType constants
const (
	StreamTypeAudio    = 0xf
	StreamTypeAVCVideo = 0x1b
)

// PSIHeader struct
type PSIHeader struct {
	tableID           byte
	sectionLength     uint16
	versionNumber     byte
	currentNext       bool // true means current table version is valid, false means current table version not yet valid
	sectionNumber     byte // number of current section
	lastSectionNumber byte // number of last table section
}

// PSI section layout, counted from table_id (ISO/IEC 13818-1 2.4.4)
const (
	psiCRCLen       = 4
	pmtFixedLen     = 4 // PCR_PID and program_info_length
	patEntryLen     = 4
	pmtESHeaderLen  = 5
	psiSectionStart = 3 // table_id and section_length precede the counted bytes
)

// PATProgram is an entry of a Program Association Table section
type PATProgram struct {
	ProgramNumber uint16
	PID           uint16 // PMT PID, or network PID for program 0
}

// PMTStream is an elementary stream entry of a Program Map Table section
type PMTStream struct {
	StreamType byte
	PID        uint16
}

// sectionLoop returns the bytes between the fixed header and the CRC of the section that starts at data[0]
func sectionLoop(data []byte, hdr *PSIHeader) []byte {
	end := psiSectionStart + int(hdr.sectionLength) - psiCRCLen
	if end < PSIHeaderLen || end > len(data) {
		return nil
	}
	return data[PSIHeaderLen:end]
}

// PATPrograms lists the programs of a PAT section, data starting at table_id
func PATPrograms(data []byte, hdr *PSIHeader) []PATProgram {
	loop := sectionLoop(data, hdr)
	programs := make([]PATProgram, 0, len(loop)/patEntryLen)
	for ; len(loop) >= patEntryLen; loop = loop[patEntryLen:] {
		programs = append(programs, PATProgram{
			ProgramNumber: binary.BigEndian.Uint16(loop[0:2]),
			PID:           binary.BigEndian.Uint16(loop[2:4]) & 0x1fff,
		})
	}
	return programs
}

// PMTStreams returns the PCR PID and the elementary streams of a PMT section, data starting at table_id
func PMTStreams(data []byte, hdr *PSIHeader) (pcrPID uint16, streams []PMTStream) {
	loop := sectionLoop(data, hdr)
	if len(loop) < pmtFixedLen {
		return 0, nil
	}
	pcrPID = binary.BigEndian.Uint16(loop[0:2]) & 0x1fff
	programInfoLength := int(binary.BigEndian.Uint16(loop[2:4]) & 0xfff)
	if pmtFixedLen+programInfoLength > len(loop) {
		return pcrPID, nil
	}
	loop = loop[pmtFixedLen+programInfoLength:]
	for len(loop) >= pmtESHeaderLen {
		esInfoLength := int(binary.BigEndian.Uint16(loop[3:5]) & 0xfff)
		streams = append(streams, PMTStream{
			StreamType: loop[0],
			PID:        binary.BigEndian.Uint16(loop[1:3]) & 0x1fff,
		})
		if pmtESHeaderLen+esInfoLength > len(loop) {
			break
		}
		loop = loop[pmtESHeaderLen+esInfoLength:]
	}
	return pcrPID, streams
}

// ParsePSIHeader func
func ParsePSIHeader(data []byte) (*PSIHeader, error) {
	hdr := PSIHeader{}
	if len(data) < 3 {
		return nil, io.ErrUnexpectedEOF
	}
	hdr.tableID = data[0]
	hdr.sectionLength = binary.BigEndian.Uint16(data[1:3]) & 0xfff

	if len(data) < int(3+hdr.sectionLength) || len(data) < PSIHeaderLen {
		return nil, io.ErrUnexpectedEOF
	}

	hdr.versionNumber = data[5] >> 1 & 0x1f
	currentNext := data[5] & 0x1
	if currentNext == 1 {
		hdr.currentNext = true
	}

	hdr.sectionNumber = data[6]
	hdr.lastSectionNumber = data[7]

	return &hdr, nil
}
