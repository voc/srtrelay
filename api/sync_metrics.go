package api

import (
	"github.com/voc/srtrelay/internal/metrics"
	"github.com/voc/srtrelay/timesync"

	"github.com/prometheus/client_golang/prometheus"
)

const misbSyncSubsystem = "misb_sync"

var (
	syncStateDesc = prometheus.NewDesc(
		prometheus.BuildFQName(metrics.Namespace, misbSyncSubsystem, "state"),
		"state of a published stream's alignment by its MISB ST 0604 time stamps, 1 for its current state",
		[]string{"stream", "state"}, nil,
	)

	syncLatencyDesc = prometheus.NewDesc(
		prometheus.BuildFQName(metrics.Namespace, misbSyncSubsystem, "latency_seconds"),
		"latency of a published stream, from capture by its MISB ST 0604 time stamps to presentation by the relay's clock",
		[]string{"stream"}, nil,
	)

	syncDelayDesc = prometheus.NewDesc(
		prometheus.BuildFQName(metrics.Namespace, misbSyncSubsystem, "delay_seconds"),
		"how long the relay holds a published stream's packets back to align it",
		[]string{"stream"}, nil,
	)
)

// syncSource reports the alignment of the published streams
type syncSource interface {
	GetSyncStatistics() []timesync.StreamStatistics
}

// SyncExporter collects the alignment of the published streams by their MISB ST 0604 time
// stamps. It implements prometheus.Collector.
type SyncExporter struct {
	source syncSource
}

func NewSyncExporter(s syncSource) *SyncExporter {
	return &SyncExporter{source: s}
}

// Describe implements prometheus.Collector.
func (e *SyncExporter) Describe(ch chan<- *prometheus.Desc) {
	ch <- syncStateDesc
	ch <- syncLatencyDesc
	ch <- syncDelayDesc
}

// Collect implements prometheus.Collector.
func (e *SyncExporter) Collect(ch chan<- prometheus.Metric) {
	for _, st := range e.source.GetSyncStatistics() {
		ch <- prometheus.MustNewConstMetric(syncStateDesc, prometheus.GaugeValue, 1, st.Name, st.State)
		ch <- prometheus.MustNewConstMetric(syncDelayDesc, prometheus.GaugeValue, st.Delay.Seconds(), st.Name)
		if st.HasLatency {
			ch <- prometheus.MustNewConstMetric(syncLatencyDesc, prometheus.GaugeValue, st.Latency.Seconds(), st.Name)
		}
	}
}
