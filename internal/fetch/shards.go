package fetch

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// A target of the gcpmonitoring and kafka request types may name a part of
// what it would read, <target>/shards/<number>of<shards>. The shards of a
// target together read what the target would, each series in one of them, and
// each is a target of its own, which the Target Allocator places by itself.
// Which part is a shard's is told by hashes and its number alone, so the
// instance that reads one needs to know nothing of the others.

// MaxShards bounds the shards of one target.
const MaxShards = 1000

// Shard is a part of a target, Index of Count, from 0; the zero Shard is the
// whole.
type Shard struct{ Index, Count int }

// Whole says the shard is all of its target.
func (s Shard) Whole() bool { return s.Count <= 1 }

// Has says what key names, such as a metric type or a consumer group, is the
// shard's.
func (s Shard) Has(key string) bool {
	if s.Whole() {
		return true
	}
	sum := sha256.Sum256([]byte(key))
	return binary.BigEndian.Uint64(sum[:8])%uint64(s.Count) == uint64(s.Index) //nolint:gosec // G115: 0 <= Index < Count <= MaxShards
}

// HasNumber says what is numbered n, from 0, is the shard's.
func (s Shard) HasNumber(n int) bool { return s.Whole() || n%s.Count == s.Index }

// Of is target's name with the shard after it, as the target of the shard is
// written; the zero Shard's is target.
func (s Shard) Of(target string) string {
	if s.Count == 0 {
		return target
	}
	return fmt.Sprintf("%s/shards/%dof%d", target, s.Index+1, s.Count)
}

// shardPattern is what follows /shards/ in a target.
var shardPattern = regexp.MustCompile(`^([1-9][0-9]{0,3})of([1-9][0-9]{0,3})$`)

// CutShard parts a target from the shard it names, the zero Shard for one
// that names none.
func CutShard(target string) (string, Shard, error) {
	target = strings.TrimSpace(target)
	base, part, sharded := strings.Cut(target, "/shards/")
	if !sharded {
		return target, Shard{}, nil
	}
	m := shardPattern.FindStringSubmatch(part)
	if m == nil {
		return base, Shard{}, fmt.Errorf("has the target %q, whose shard is not <number>of<shards>, such as %s/shards/1of8", target, base)
	}
	index, _ := strconv.Atoi(m[1])
	count, _ := strconv.Atoi(m[2])
	if index > count || count > MaxShards {
		return base, Shard{}, fmt.Errorf("has the target %q, whose shard is not from 1of%d to %dof%d, of %d shards at most", target, count, count, count, MaxShards)
	}
	return base, Shard{index - 1, count}, nil
}
