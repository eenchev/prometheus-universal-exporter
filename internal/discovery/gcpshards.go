package discovery

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A gcp_shards source writes out the shards of what a gcpmonitoring
// collector reads, <target>/shards/<number>of<shards>, each a target of its
// own that the target allocator places by itself: one scoping project with
// hundreds of projects behind it is so read by every exporter instance
// together. It asks nothing and needs no credentials. What each shard reads
// is the request type's (internal/fetch/gcpmonitoring/shards.go).
//
// Each target has these labels: __meta_gcp_shard_target, what was split,
// such as projects/eu-monitoring; __meta_gcp_shard_target_id, its ID,
// eu-monitoring; __meta_gcp_shard, the shard's number, from 1; and
// __meta_gcp_shards, how many there are.

const (
	// MaxGCPShards bounds gcp_shards.shards, as the request type bounds a
	// target's.
	MaxGCPShards = 1000
	// defaultGCPShardsRefresh is how often a gcp_shards source, whose
	// targets are always the same, is run again.
	defaultGCPShardsRefresh = 5 * time.Minute
)

// GCPShardTarget is an entry of gcp_shards.targets.
var GCPShardTarget = regexp.MustCompile(`^(projects/([a-z0-9.-]+:)?[a-z0-9][a-z0-9-]{0,62}|(folders|organizations)/[0-9]{1,20})$`)

// CheckGCPShards checks a gcp_shards source.
func CheckGCPShards(g *model.GCPShardsConfig) error {
	switch {
	case len(g.Targets) == 0:
		return errors.New("gcp_shards.targets must not be empty; name what to split, such as projects/eu-monitoring")
	case len(g.Targets) > MaxGCPParents:
		return fmt.Errorf("gcp_shards.targets has %d entries, more than %d", len(g.Targets), MaxGCPParents)
	case g.Shards < 1 || g.Shards > MaxGCPShards:
		return fmt.Errorf("gcp_shards.shards is %d; want 1 to %d", g.Shards, MaxGCPShards)
	}
	for i, t := range g.Targets {
		if !GCPShardTarget.MatchString(t) {
			return fmt.Errorf("gcp_shards.targets[%d] %q is no project, folder or organization; write projects/<id>, folders/<number> or organizations/<number>", i, t)
		}
		if slices.Contains(g.Targets[:i], t) {
			return fmt.Errorf("gcp_shards.targets lists %s twice", t)
		}
	}
	return nil
}

// shardTarget is a shard of target, number of shards.
func shardTarget(target string, number, shards int) string {
	return fmt.Sprintf("%s/shards/%dof%d", target, number, shards)
}

// RefreshGCPShards is every shard of g's targets, with their labels, the
// labels mapping applied. More than limit is refused.
func RefreshGCPShards(g *model.GCPShardsConfig, mapping map[string]string, limit int) ([]Target, error) {
	if n := len(g.Targets) * g.Shards; n > limit {
		return nil, fmt.Errorf("the source makes %d shards, more than the %d targets max_targets allows", n, limit)
	}
	var out []Target
	for _, t := range g.Targets {
		_, id, _ := strings.Cut(t, "/")
		for i := range g.Shards {
			out = append(out, Target{Address: shardTarget(t, i+1, g.Shards), Labels: MapLabels(map[string]string{
				"__meta_gcp_shard_target":    t,
				"__meta_gcp_shard_target_id": id,
				"__meta_gcp_shard":           strconv.Itoa(i + 1),
				"__meta_gcp_shards":          strconv.Itoa(g.Shards),
			}, mapping)})
		}
	}
	return out, nil
}
