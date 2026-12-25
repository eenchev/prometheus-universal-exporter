package gcpmonitoring

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A target may name a part of what a project, a folder or an organization
// is read for: projects/eu-monitoring/shards/3of8 is the third of eight.
// The shards of a target together read what the target would, each series
// in one of them, so a scoping project with hundreds of projects behind it
// is no longer one exporter's to read: the Target Allocator places each
// shard as the target it is. A gcp_shards discovery source writes them out.
//
// What a shard reads is told by hashes alone, so its instance needs to know
// nothing of the others:
//
//   - A metric type is one shard's, by the hash of its name. The calls a
//     read of the whole target makes are so split over the shards, not
//     multiplied by them.
//   - The types of an entry with shard_by: project are every shard's, each
//     reading them of the monitored projects that hash to it. That splits a
//     type with more series than one shard should read, at a call for each
//     shard and type.
//   - A PromQL query is one shard's, by its place in promql.

const (
	shardByType    = "type"
	shardByProject = "project"
	// maxShards bounds the shards of one target.
	maxShards = 1000
	// projectsPerRead bounds the projects a read's filter names, so the
	// call's URL stays short, and the pages of a type of many projects are
	// read a few chains at once rather than one after another.
	projectsPerRead = 100
)

var shardBys = []string{shardByType, shardByProject}

// shard is a part of a target, index of count, from 0; the zero shard is
// the whole.
type shard struct{ index, count int }

// whole says the shard is all of its target.
func (s shard) whole() bool { return s.count <= 1 }

// has says what key names, a metric type or a project, is the shard's.
func (s shard) has(key string) bool {
	if s.whole() {
		return true
	}
	sum := sha256.Sum256([]byte(key))
	return binary.BigEndian.Uint64(sum[:8])%uint64(s.count) == uint64(s.index) //nolint:gosec // G115: 0 <= index < count <= maxShards
}

// shardPattern is what follows /shards/ in a target.
var shardPattern = regexp.MustCompile(`^([1-9][0-9]{0,3})of([1-9][0-9]{0,3})$`)

// parseTarget is the name a target gives its calls, projects/<id>,
// folders/<number> or organizations/<number>, and its shard.
func parseTarget(target string) (string, shard, error) {
	base, part, sharded := strings.Cut(strings.TrimSpace(target), "/shards/")
	name, err := resourceName(base)
	if err != nil || !sharded {
		return name, shard{}, err
	}
	m := shardPattern.FindStringSubmatch(part)
	if m == nil {
		return "", shard{}, fmt.Errorf("has the target %q, whose shard is not <number>of<shards>, such as %s/shards/1of8", target, name)
	}
	index, _ := strconv.Atoi(m[1])
	count, _ := strconv.Atoi(m[2])
	if index > count || count > maxShards {
		return "", shard{}, fmt.Errorf("has the target %q, whose shard is not from 1of%d to %dof%d, of %d shards at most", target, count, count, count, maxShards)
	}
	return name, shard{index - 1, count}, nil
}

// targetName is a target written out, its shard with it, as logs, labels
// and the status page show it.
func targetName(target string) (string, error) {
	name, s, err := parseTarget(target)
	if err == nil && s.count > 0 {
		name = fmt.Sprintf("%s/shards/%dof%d", name, s.index+1, s.count)
	}
	return name, err
}

// checkShardBy checks an entry's shard_by, where at names the entry. The
// series a reducer makes are of every project it reads, so an entry split
// by project needs one that keeps the projects apart: each shard would
// otherwise answer a part of a sum as if it were the whole.
func checkShardBy(at, scope string, m Metric) error {
	switch {
	case m.ShardBy == "" || m.ShardBy == shardByType:
		return nil
	case m.ShardBy != shardByProject:
		return fmt.Errorf("%s.shard_by is %q; want type or project", at, m.ShardBy)
	case scope != scopeScope:
		return fmt.Errorf("%s.shard_by project splits the projects a metrics scope monitors, but scope own reads one project; set scope: scope, or leave shard_by out", at)
	}
	if a := m.Aggregation; a != nil && a.Reducer != "" && a.Reducer != "REDUCE_NONE" &&
		!slices.Contains(a.GroupBy, "resource.labels.project_id") && !slices.Contains(a.GroupBy, "project") {
		return fmt.Errorf("%s.shard_by project with the reducer %s needs resource.labels.project_id in aggregation.group_by: each read has a part of the projects, and a series of them all would be a part of its value", at, a.Reducer)
	}
	return nil
}

// projectsOf are the monitored projects the shard reads, in groups of
// projectsPerRead at most, each group a read of its own.
func (s shard) projectsOf(projects []string) [][]string {
	var own []string
	for _, p := range projects {
		if s.has(p) {
			own = append(own, p)
		}
	}
	return slices.Collect(slices.Chunk(own, projectsPerRead))
}

// monitored is the projects the metrics scope of name, a project, monitors,
// name's own among them, by number, kept as a listing of types is.
func (k *caller) monitored(ctx context.Context, name string, ttl time.Duration) (*listing, error) {
	key := listingKey{credentials: gcpRequest(k.c).CredentialsFile, endpoint: k.endpoint, name: name, projects: true}
	return keptListing(ctx, key, ttl, func() (*listing, error) {
		// name is the scope's, and each project's <the scope's>/projects/<number>.
		var scope struct {
			Name              string `json:"name"`
			MonitoredProjects []struct {
				Name         string `json:"name"`
				IsTombstoned bool   `json:"isTombstoned"`
			} `json:"monitoredProjects"`
		}
		if err := k.get(ctx, "v1/locations/global/metricsScopes/"+strings.TrimPrefix(name, "projects/"), nil, &scope); err != nil {
			return nil, fmt.Errorf("listing the projects %s monitors: %w", name, err)
		}
		var projects []string
		add := func(id string) {
			if projectPattern.MatchString(id) {
				projects = append(projects, id)
			}
		}
		add(scope.Name[strings.LastIndex(scope.Name, "/")+1:])
		for _, p := range scope.MonitoredProjects {
			if !p.IsTombstoned {
				add(p.Name[strings.LastIndex(p.Name, "/")+1:])
			}
		}
		if len(projects) == 0 {
			return nil, errors.New("listing the projects " + name + " monitors: the answer names none")
		}
		slices.Sort(projects)
		return &listing{projects: slices.Compact(projects)}, nil
	})
}
