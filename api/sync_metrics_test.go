package api

import (
	"testing"
	"time"

	"github.com/voc/srtrelay/timesync"

	"github.com/prometheus/client_golang/prometheus"
)

type fakeSync []timesync.StreamStatistics

func (f fakeSync) GetSyncStatistics() []timesync.StreamStatistics { return f }

func TestSyncExporter(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(NewSyncExporter(fakeSync{
		{Name: "a", State: "aligned", Latency: 1200 * time.Millisecond, HasLatency: true,
			Delay: 300 * time.Millisecond},
		{Name: "u", State: "no_stamps"},
	}))
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	got := make(map[string]float64)
	for _, f := range families {
		for _, m := range f.GetMetric() {
			key := f.GetName()
			for _, l := range m.GetLabel() {
				key += "," + l.GetName() + "=" + l.GetValue()
			}
			got[key] = m.GetGauge().GetValue()
		}
	}
	want := map[string]float64{
		"srtrelay_misb_sync_state,state=aligned,stream=a":   1,
		"srtrelay_misb_sync_latency_seconds,stream=a":       1.2,
		"srtrelay_misb_sync_delay_seconds,stream=a":         0.3,
		"srtrelay_misb_sync_state,state=no_stamps,stream=u": 1,
		"srtrelay_misb_sync_delay_seconds,stream=u":         0,
	}
	for key, v := range want {
		if g, ok := got[key]; !ok || g != v {
			t.Errorf("%s = %v (present %v), want %v", key, g, ok, v)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("unexpected %s = %v", key, got[key])
		}
	}
}

func TestSyncExporter_Off(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(NewSyncExporter(fakeSync(nil)))
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 0 {
		t.Errorf("with sync off, gathered %d metric families, want none", len(families))
	}
}
