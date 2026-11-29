package model

import "time"

// PipelineRun is what one pipeline did for a request: the graph it ran, the
// work its own nodes did (forward and backward, without the pipelines they
// delegated to nor the model calls they opened), and whether one of its nodes
// refused the request — raised the refusal, not passed on the one of a
// pipeline it delegated to.
type PipelineRun struct {
	Graph    PipelineGraphRef
	OwnWork  time.Duration
	Rejected bool
}

// PipelineRuns returns the pipelines a request ran, from its trace, in the
// order they first ran. A graph reached several times by one request is one
// run, its work summed.
func PipelineRuns(trace *UsageTrace) []PipelineRun {
	if trace == nil {
		return nil
	}
	// A node's span encloses the pipeline it delegates to: the nodes of that
	// run open under it, and their time is not its own work.
	nested := map[int]time.Duration{}
	// A refusal ends every span on its way up: a node that delegated to the
	// pipeline that refused passes it on, it did not raise it.
	passedOn := map[int]bool{}
	for _, s := range trace.Spans {
		if s.Kind == TraceSpanPipelineNode && s.Parent >= 0 {
			nested[s.Parent] += s.Duration
			if s.Status == TraceSpanRejected {
				passedOn[s.Parent] = true
			}
		}
	}
	var runs []PipelineRun
	index := map[PipelineGraphRef]int{}
	for i, s := range trace.Spans {
		if s.Kind != TraceSpanPipelineNode {
			continue
		}
		ref, ok := ParsePipelineGraphRef(s.Attributes[TraceAttributeGraph])
		if !ok {
			continue
		}
		at, seen := index[ref]
		if !seen {
			at = len(runs)
			index[ref] = at
			runs = append(runs, PipelineRun{Graph: ref})
		}
		if own := s.Duration - nested[i]; own > 0 {
			runs[at].OwnWork += own
		}
		if s.Status == TraceSpanRejected && !passedOn[i] && s.Attributes["phase"] != "backward" {
			runs[at].Rejected = true
		}
	}
	return runs
}
