package srt

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	gosync "sync"
	"testing"
	"time"

	gosrt "github.com/datarhei/gosrt"
	"github.com/voc/srtrelay/internal/corpus"
	"github.com/voc/srtrelay/relay"
	"github.com/voc/srtrelay/stream"
	"github.com/voc/srtrelay/timesync"
)

func compareStats(got, expected []*relay.StreamStatistics) error {
	if len(got) != len(expected) {
		return fmt.Errorf("Wrong number of streams: got %d, expected %d", len(got), len(expected))
	}
	for i, v := range expected {
		if !reflect.DeepEqual(*v, *got[i]) {
			return fmt.Errorf("Invalid stream statistics: got %v, expected %v", *got[i], *v)
		}
	}
	return nil
}

func TestServerImpl_GetStatistics(t *testing.T) {
	r := relay.NewRelay(&relay.RelayConfig{
		BufferSize: 1,
		PacketSize: 1,
	})
	s := &Server{
		relay: r,
		config: &ServerConfig{
			Addresses: []netip.AddrPort{
				netip.MustParseAddrPort("127.0.0.1:1337"),
				netip.MustParseAddrPort("[::1]:1337"),
			}, PublicAddress: "testserver.de:1337",
		},
	}
	if _, err := r.Publish("s1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Subscribe("s1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Subscribe("s1"); err != nil {
		t.Fatal(err)
	}
	streams := s.GetStatistics()

	expected := []*relay.StreamStatistics{
		{Name: "s1", URL: "srt://testserver.de:1337?streamid=#!::m=request,r=s1", Clients: 2, Created: streams[0].Created}, // New Format
	}
	if err := compareStats(streams, expected); err != nil {
		t.Error(err)
	}
}

type testSocket struct {
	N  int
	ch chan []byte

	numWritten int
}

func (s *testSocket) Read(b []byte) (int, error) {
	buf, ok := <-s.ch
	if !ok {
		return 0, io.EOF
	}
	length := copy(b, buf)
	return length, nil
}

func (s *testSocket) Write(b []byte) (int, error) {
	s.numWritten++
	return len(b), nil
}

func (s *testSocket) Close() error { return nil }

func (s *testSocket) Stats(*gosrt.Statistics) {
}

func (s *testSocket) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1234}
}

func TestPublish(t *testing.T) {
	t.Run("without sync", func(t *testing.T) { testPublish(t, nil) })
	// data without time stamps passes straight through
	t.Run("with sync", func(t *testing.T) { testPublish(t, timesync.NewManager(timesync.Config{})) })
}

func testPublish(t *testing.T, sync *timesync.Manager) {
	s := NewServer(&Config{
		Server: ServerConfig{PacketSize: 1316, Sync: sync},
		Relay:  relay.RelayConfig{BufferSize: 50, PacketSize: 1316},
	})

	rd := testSocket{ch: make(chan []byte)}
	wr := testSocket{}
	id, err := stream.NewStreamID("test", "", stream.ModePublish)
	if err != nil {
		t.Fatal(err)
	}

	var wg gosync.WaitGroup
	wg.Add(2)

	// pub routine
	go func() {
		defer wg.Done()
		err = s.publish(&srtConn{
			log:      slog.Default(),
			socket:   &rd,
			streamid: id,
		})
		if err != io.EOF {
			t.Error("publisher error", err)
		}
	}()

	// sub routine
	go func() {
		defer wg.Done()
		time.Sleep(50 * time.Millisecond)
		err := s.play(&srtConn{
			log:      slog.Default(),
			socket:   &wr,
			streamid: id,
		})
		if err != nil {
			t.Error("player error", err)
		}
	}()

	time.Sleep(100 * time.Millisecond)
	for i := 0; i < 100; i++ {
		rd.ch <- []byte{1, 2, 3, 4}
		time.Sleep(1 * time.Millisecond)
	}
	close(rd.ch)
	wg.Wait()
	if wr.numWritten != 100 {
		t.Errorf("Wrong number of packets written: got %d, expected %d", wr.numWritten, 100)
	}
}

// TestPublish_ClockOffset publishes a stream whose time stamps are days away from the relay's
// clock: the relay drops it
func TestPublish_ClockOffset(t *testing.T) {
	if testing.Short() {
		t.Skip("runs in real time")
	}
	sync := timesync.NewManager(timesync.Config{})
	go sync.Run(t.Context())
	s := NewServer(&Config{
		Server: ServerConfig{PacketSize: corpus.ChunkLen, Sync: sync},
		Relay:  relay.RelayConfig{BufferSize: 1 << 20, PacketSize: corpus.ChunkLen},
	})
	chunks, err := corpus.Streams[0].Chunks()
	if err != nil {
		t.Fatal(err)
	}
	id, err := stream.NewStreamID("test", "", stream.ModePublish)
	if err != nil {
		t.Fatal(err)
	}

	// the corpus was captured at corpus.Start, unless that is today, shift it out of range
	if d := time.Since(corpus.Start); d < 2*timesync.DefaultTargetLatency && d > -2*timesync.DefaultTargetLatency {
		t.Skip("the corpus is too recent to be out of range")
	}
	rd := testSocket{ch: make(chan []byte)}
	go func() {
		start := time.Now()
		for _, c := range chunks {
			time.Sleep(time.Until(start.Add(c.At)))
			select {
			case rd.ch <- c.Data:
			case <-t.Context().Done():
				return
			}
		}
	}()
	err = s.publish(&srtConn{log: slog.Default(), socket: &rd, streamid: id})
	if err != timesync.ErrClockOffset {
		t.Errorf("publish returned %v, want %v", err, timesync.ErrClockOffset)
	}
}
