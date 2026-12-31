package discovery

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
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
	// defaultShardsRefresh is how often a gcp_shards or a kafka_shards
	// source, whose targets are always the same, is run again.
	defaultShardsRefresh = 5 * time.Minute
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
	case g.Shards < 1 || g.Shards > fetch.MaxShards:
		return fmt.Errorf("gcp_shards.shards is %d; want 1 to %d", g.Shards, fetch.MaxShards)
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

// RefreshGCPShards is every shard of g's targets, with their labels, the
// labels mapping applied. More than limit is refused.
func RefreshGCPShards(g *model.GCPShardsConfig, mapping map[string]string, limit int) ([]Target, error) {
	return writeShards(g.Targets, g.Shards, mapping, limit, func(target string) (string, map[string]string) {
		_, id, _ := strings.Cut(target, "/")
		return target, map[string]string{"__meta_gcp_shard_target": target, "__meta_gcp_shard_target_id": id}
	}, "__meta_gcp_shard")
}

// writeShards is every one of the shards of each of targets, which of gives
// as the shard's target names it, with its labels: those of gives, and the
// shard's number and how many there are, named number and number with an s
// after it, the labels mapping applied. More than limit is refused.
func writeShards(targets []string, shards int, mapping map[string]string, limit int, of func(string) (string, map[string]string), number string) ([]Target, error) {
	if n := len(targets) * shards; n > limit {
		return nil, fmt.Errorf("the source makes %d shards, more than the %d targets max_targets allows", n, limit)
	}
	var out []Target
	for _, t := range targets {
		for i := range shards {
			address, labels := of(t)
			labels[number], labels[number+"s"] = strconv.Itoa(i+1), strconv.Itoa(shards)
			out = append(out, Target{Address: fetch.Shard{Index: i, Count: shards}.Of(address), Labels: MapLabels(labels, mapping)})
		}
	}
	return out, nil
}
