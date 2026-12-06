// Command mkcorpus builds the test corpus in testdata/: short H.264 and H.265 transport streams
// whose pictures carry MISB ST 0604 Precision Time Stamps, as an encoder that writes them would.
//
// FFmpeg encodes each stream to fragmented MP4, where every sample has its exact presentation time
// even with B-frames. Each sample gets the time stamp of its place in presentation order, in a
// user_data_unregistered SEI message before its first slice, written with mp4ff. FFmpeg muxes the
// result to MPEG-TS, and FFmpeg's trace_headers bitstream filter, whose SEI parser is independent
// of ours, reads the time stamp of every picture back.
//
// Run it from the repository root, with ffmpeg on the PATH:
//
//	go run ./cmd/mkcorpus
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"github.com/Eyevinn/mp4ff/avc"
	"github.com/Eyevinn/mp4ff/hevc"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/Eyevinn/mp4ff/sei"

	"github.com/voc/srtrelay/internal/corpus"
	"github.com/voc/srtrelay/misb"
)

func main() {
	tmp, err := os.MkdirTemp("", "mkcorpus-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmp)

	for _, s := range corpus.Streams {
		if err := build(s, tmp, s.Path()); err != nil {
			log.Fatalf("%s: %v", s.Name, err)
		}
		log.Printf("%s: ok", s.Name)
	}
}

func build(s corpus.Stream, tmp, out string) error {
	base := filepath.Join(tmp, s.Name+".base.mp4")
	stamped := filepath.Join(tmp, s.Name+".stamped.mp4")

	rate := strconv.Itoa(s.Rate)
	args := []string{"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=320x180:rate=%d", s.Rate),
		"-t", strconv.Itoa(s.Seconds), "-pix_fmt", "yuv420p", "-g", rate, "-bf", "3"}
	args = append(args, s.Encode...)
	args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4", base)
	if err := run("ffmpeg", args...); err != nil {
		return fmt.Errorf("encode: %w", err)
	}

	if err := stampFile(s, base, stamped); err != nil {
		return fmt.Errorf("stamp: %w", err)
	}

	args = []string{"-hide_banner", "-loglevel", "error", "-y", "-i", stamped, "-c", "copy"}
	args = append(args, s.Mux...)
	args = append(args, "-f", "mpegts", out)
	if err := run("ffmpeg", args...); err != nil {
		return fmt.Errorf("mux: %w", err)
	}

	return verify(s, out)
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func stampFile(s corpus.Stream, in, out string) error {
	r, err := os.Open(in)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := mp4.DecodeFile(r)
	if err != nil {
		return err
	}
	if f.Init == nil || f.Init.Moov.Mvex == nil {
		return errors.New("not a fragmented MP4 file")
	}
	trak := f.Init.Moov.Trak
	trex := f.Init.Moov.Mvex.Trex

	var frags [][]mp4.FullSample
	var minPTS int64 = -1
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			samples, err := frag.GetFullSamples(trex)
			if err != nil {
				return err
			}
			for _, fs := range samples {
				if pts := fs.PresentationTime(); minPTS < 0 || pts < minPTS {
					minPTS = pts
				}
			}
			frags = append(frags, samples)
		}
	}
	if len(frags) == 0 || len(frags[0]) == 0 {
		return errors.New("no samples")
	}
	frameDur := int64(frags[0][0].Dur)

	w, err := os.Create(out)
	if err != nil {
		return err
	}
	defer w.Close()
	if err := f.Init.Encode(w); err != nil {
		return err
	}
	for i, samples := range frags {
		newFrag, err := mp4.CreateFragment(uint32(i+1), trak.Tkhd.TrackID)
		if err != nil {
			return err
		}
		for _, fs := range samples {
			offset := fs.PresentationTime() - minPTS
			if offset%frameDur != 0 {
				return fmt.Errorf("presentation time %d isn't a multiple of the frame duration", offset)
			}
			if fs.Data, err = stamp(s.Codec, fs.Data, s.Timestamp(int(offset/frameDur))); err != nil {
				return err
			}
			fs.Size = uint32(len(fs.Data))
			newFrag.AddFullSample(fs)
		}
		if err := newFrag.Encode(w); err != nil {
			return err
		}
	}
	return w.Close()
}

// appendNALU appends a NAL unit with a 4-byte length, the size FFmpeg's MP4 muxer uses
func appendNALU(sample, nalu []byte) []byte {
	sample = binary.BigEndian.AppendUint32(sample, uint32(len(nalu)))
	return append(sample, nalu...)
}

// stamp inserts an SEI NAL unit with the time stamp before the first slice of a sample
func stamp(codec misb.Codec, sample []byte, ts misb.Timestamp) ([]byte, error) {
	msg := []sei.SEIMessage{sei.NewSEIData(sei.SEIUserDataUnregisteredType, misb.UserDataPayload(codec, ts))}
	var seiNALU []byte
	var err error
	isSlice := func(b byte) bool { return avc.IsVideoNaluType(avc.GetNaluType(b)) }
	if codec == misb.H265 {
		seiNALU, err = hevc.CreateSEINalu(msg)
		isSlice = func(b byte) bool { return hevc.IsVideoNaluType(hevc.GetNaluType(b)) }
	} else {
		seiNALU, err = avc.CreateSEINalu(msg)
	}
	if err != nil {
		return nil, err
	}

	nalus, err := avc.GetNalusFromSample(sample)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(sample)+len(seiNALU)+4)
	inserted := false
	for _, nalu := range nalus {
		if !inserted && isSlice(nalu[0]) {
			out = appendNALU(out, seiNALU)
			inserted = true
		}
		out = appendNALU(out, nalu)
	}
	if !inserted {
		return nil, errors.New("access unit without slice")
	}
	return out, nil
}

var (
	tracePacket  = regexp.MustCompile(`Packet: \d+ bytes.*pts (-?\d+)`)
	traceUUID    = regexp.MustCompile(`uuid_iso_iec_11578\[(\d+)\]\s+[01]+ = (\d+)`)
	tracePayload = regexp.MustCompile(`user_data_payload_byte\[(\d+)\]\s+[01]+ = (\d+)`)
)

// verify reads the time stamps back with FFmpeg's trace_headers and checks that the pictures, in
// presentation order, carry the time stamps of their places
func verify(s corpus.Stream, file string) error {
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "info", "-i", file,
		"-c", "copy", "-bsf:v", "trace_headers", "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("trace_headers: %w", err)
	}

	// each packet's user_data_unregistered messages, as UUID and payload bytes
	type picture struct {
		pts      int64
		messages [][]byte
	}
	var pictures []picture
	scanner := bufio.NewScanner(&stderr)
	for scanner.Scan() {
		line := scanner.Text()
		if m := tracePacket.FindStringSubmatch(line); m != nil {
			pts, _ := strconv.ParseInt(m[1], 10, 64)
			pictures = append(pictures, picture{pts: pts})
			continue
		}
		if len(pictures) == 0 {
			continue
		}
		p := &pictures[len(pictures)-1]
		if m := traceUUID.FindStringSubmatch(line); m != nil {
			if m[1] == "0" {
				p.messages = append(p.messages, nil)
			}
			v, _ := strconv.Atoi(m[2])
			p.messages[len(p.messages)-1] = append(p.messages[len(p.messages)-1], byte(v))
		} else if m := tracePayload.FindStringSubmatch(line); m != nil && len(p.messages) > 0 {
			v, _ := strconv.Atoi(m[2])
			p.messages[len(p.messages)-1] = append(p.messages[len(p.messages)-1], byte(v))
		}
	}

	if len(pictures) != s.Frames() {
		return fmt.Errorf("trace_headers read %d pictures, want %d", len(pictures), s.Frames())
	}
	slices.SortFunc(pictures, func(a, b picture) int { return int(a.pts - b.pts) })
	for i, p := range pictures {
		want := s.Timestamp(i)
		found := false
		for _, msg := range p.messages {
			if got, ok := misb.ParseUserData(msg); ok {
				if got != want {
					return fmt.Errorf("picture %d (pts %d): time stamp %+v, want %+v", i, p.pts, got, want)
				}
				found = true
			}
		}
		if !found {
			return fmt.Errorf("picture %d (pts %d): no time stamp among %d messages", i, p.pts, len(p.messages))
		}
	}
	return nil
}
