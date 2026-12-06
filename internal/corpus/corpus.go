// Package corpus describes the test corpus in testdata/, which cmd/tccorpus builds
package corpus

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/voc/srtrelay/misb"
	"github.com/voc/srtrelay/mpegts"
)

// Stream describes one file of the corpus
type Stream struct {
	Name    string
	Codec   misb.Codec
	Rate    int // frames per second
	Seconds int
	// Encode holds encoder arguments in addition to the common ones
	Encode []string
	// Mux holds MPEG-TS muxer arguments
	Mux []string
}

// Start is when every stream's first picture, in presentation order, was captured
var Start = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// Frames is the number of pictures in the stream
func (s Stream) Frames() int {
	return s.Rate * s.Seconds
}

// Captured returns when the stream's i-th picture in presentation order was captured
func (s Stream) Captured(i int) time.Time {
	return Start.Add(time.Duration(i) * time.Second / time.Duration(s.Rate))
}

// Timestamp returns the Precision Time Stamp of the stream's i-th picture in presentation order
func (s Stream) Timestamp(i int) misb.Timestamp {
	return misb.Timestamp{Micros: misb.FromTime(s.Captured(i))}
}

// root is the repository's root directory
func root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

// Path is the stream's file
func (s Stream) Path() string {
	return filepath.Join(root(), "testdata", s.Name)
}

// UntimedPath is a stream without time stamps: a fixture of the mpegts package
func UntimedPath() string {
	return filepath.Join(root(), "mpegts", "h264.ts")
}

// ChunkLen is the size of an SRT payload of MPEG-TS: seven packets
const ChunkLen = 7 * mpegts.PacketLen

// Chunk is one SRT payload of a stream and when it is sent, relative to the first
type Chunk struct {
	Data []byte
	At   time.Duration
}

// Chunks splits the stream into SRT payloads, each sent when the stream's clock reaches the
// last PCR before or in it, as a sender pacing by PCR would
func (s Stream) Chunks() ([]Chunk, error) {
	return FileChunks(s.Path())
}

// FileChunks splits any transport stream file into SRT payloads, as Chunks does
func FileChunks(path string) ([]Chunk, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var chunks []Chunk
	var first, last uint64
	hasPCR := false
	var pkt mpegts.Packet
	for len(data) > 0 {
		n := min(len(data), ChunkLen)
		chunk := data[:n]
		for p := 0; p+mpegts.PacketLen <= n; p += mpegts.PacketLen {
			if err := pkt.FromBytes(chunk[p:]); err != nil {
				return nil, err
			}
			if pcr, ok := pkt.PCR(); ok {
				if !hasPCR {
					first, hasPCR = pcr, true
				}
				last = pcr
			}
		}
		at := time.Duration(last-first) * time.Second / mpegts.TimestampHz
		chunks = append(chunks, Chunk{Data: chunk, At: at})
		data = data[n:]
	}
	return chunks, nil
}

// FirstPCR returns the stream's first PCR base
func (s Stream) FirstPCR() (uint64, error) {
	data, err := os.ReadFile(s.Path())
	if err != nil {
		return 0, err
	}
	var pkt mpegts.Packet
	for ; len(data) >= mpegts.PacketLen; data = data[mpegts.PacketLen:] {
		if err := pkt.FromBytes(data); err != nil {
			return 0, err
		}
		if pcr, ok := pkt.PCR(); ok {
			return pcr, nil
		}
	}
	return 0, errors.New("no PCR")
}

// Streams lists the corpus. The first three are captured at the same times at 25 fps but differ
// in codec, PTS origin and mux delay, as streams from separate encoders would; the last one runs
// at 50 fps.
var Streams = []Stream{
	{
		Name: "h264_0604.ts", Codec: misb.H264, Rate: 25, Seconds: 6,
		Encode: []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "40"},
	},
	{
		Name: "h264_0604_muxdelay.ts", Codec: misb.H264, Rate: 25, Seconds: 6,
		Encode: []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "40"},
		Mux:    []string{"-output_ts_offset", "30", "-muxdelay", "1.2"},
	},
	{
		Name: "h265_0604.ts", Codec: misb.H265, Rate: 25, Seconds: 6,
		Encode: []string{"-c:v", "libx265", "-preset", "veryfast", "-crf", "40",
			"-x265-params", "log-level=error", "-tag:v", "hvc1"},
		Mux: []string{"-output_ts_offset", "100"},
	},
	{
		Name: "h265_0604_50.ts", Codec: misb.H265, Rate: 50, Seconds: 6,
		Encode: []string{"-c:v", "libx265", "-preset", "veryfast", "-crf", "40",
			"-x265-params", "log-level=error", "-tag:v", "hvc1"},
	},
}
