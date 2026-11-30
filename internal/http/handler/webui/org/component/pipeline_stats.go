package component

import (
	"time"

	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// PipelineStatsPeriod is the period the stats of a virtual or personal model
// cover.
const PipelineStatsPeriod = 30 * 24 * time.Hour

// PipelineStats is what a virtual or personal model's pipeline did over
// PipelineStatsPeriod (#268): the requests that ran it, reached directly or
// through another graph, the refusals its own nodes raised, and the latency
// its own nodes added. Read reports whether the figures could be read.
type PipelineStats struct {
	Read     bool
	Runs     int64
	Refusals int64
	// AddedLatency is the time the pipeline's own nodes added to each request,
	// without the models nor the pipelines it delegated to.
	AddedLatency model.LatencyHistogram
}

// PipelineStatsOf returns the stats of the graph ref designates among the
// rows of a read, Read set: a graph absent from them did not run.
func PipelineStatsOf(rows []port.PipelineUsage, ref model.PipelineGraphRef) PipelineStats {
	stats := PipelineStats{Read: true}
	for _, row := range rows {
		if row.Graph == ref {
			stats.Runs += row.Runs
			stats.Refusals += row.Refusals
			stats.AddedLatency.Add(row.AddedLatency)
		}
	}
	return stats
}

// refusalsTone draws the refusals of a pipeline that refused requests in the
// warning tone: a block node or a plugin is doing its work, worth a look.
func refusalsTone(stats PipelineStats) common.Tone {
	if stats.Read && stats.Refusals > 0 {
		return common.ToneWarning
	}
	return common.ToneNeutral
}
