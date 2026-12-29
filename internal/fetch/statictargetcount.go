package fetch

import "sync/atomic"

// staticTargetCount is how many static targets are in force.
var staticTargetCount atomic.Int64

// StaticTargets is how many static targets are in force, which a cache of
// something for each target keeps beside its own bound. The bound is there
// because a probe chooses its target. The static targets the operator chose,
// and the exporter scrapes them in turn: were there more of them than places
// in a cache, each would find its own dropped for another's at every scrape.
func StaticTargets() int { return int(staticTargetCount.Load()) }
