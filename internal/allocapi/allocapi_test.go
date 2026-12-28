package allocapi

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

// scoreOracle is the rendezvous weight as the contract words it, written
// out again: the first 8 bytes of SHA-256 of each name, exclusive or, mixed
// by SplitMix64's finalizer.
func scoreOracle(member, key string) uint64 {
	m, k := sha256.Sum256([]byte(member)), sha256.Sum256([]byte(key))
	x := binary.BigEndian.Uint64(m[:8]) ^ binary.BigEndian.Uint64(k[:8])
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

// The keys spread evenly over the members, and a member that joins takes keys
// from each of the others alike: the mixing leaves no pattern of the names.
func TestTheScoresSpreadKeysEvenly(t *testing.T) {
	const keys = 20000
	var members []string
	for i := range 11 {
		members = append(members, fmt.Sprintf("exporter-%d", i))
	}
	had, taken := map[string]int{}, map[string]int{}
	for i := range keys {
		key := fmt.Sprintf("http://10.0.%d.%d:9100/metrics", i/256, i%256)
		before, _ := Owner(members[:10], key)
		after, _ := Owner(members, key)
		had[before]++
		if after != before {
			if after != members[10] {
				t.Fatalf("%s moved from %s to %s, not to the member that joined", key, before, after)
			}
			taken[before]++
		}
	}
	for _, m := range members[:10] {
		if n := had[m]; n < keys/10*9/10 || n > keys/10*11/10 {
			t.Errorf("%s has %d of %d keys over 10 members", m, n, keys)
		}
		if n := taken[m]; n < keys/110*7/10 || n > keys/110*13/10 {
			t.Errorf("the member that joined took %d keys from %s, about %d expected", n, m, keys/110)
		}
	}
}

// Owner is the member of the highest score, whatever the order the members
// are given in, and there is no owner without members.
func TestOwnerIsTheMemberOfTheHighestScore(t *testing.T) {
	if _, err := Owner(nil, "k"); !errors.Is(err, ErrNoMembers) {
		t.Errorf("no members: got %v, want ErrNoMembers", err)
	}
	members := []string{"r1", "r2", "r3", "r4", "r5"}
	reversed := []string{"r5", "r4", "r3", "r2", "r1"}
	for i := range 500 {
		key := fmt.Sprintf("target-%d", i)
		want, best := "", uint64(0)
		for j, m := range members {
			if s := scoreOracle(m, key); j == 0 || s > best {
				want, best = m, s
			}
			if Score(Hash(m), Hash(key)) != scoreOracle(m, key) {
				t.Fatalf("the score of %s for %s is not the mixed SHA-256 of both", m, key)
			}
		}
		for _, list := range [][]string{members, reversed} {
			if got, err := Owner(list, key); err != nil || got != want {
				t.Fatalf("Owner(%v, %s) = %s %v, want %s", list, key, got, err, want)
			}
		}
	}
}

// Adding a member moves only the keys it now owns, and about 1/(N+1) of
// them; removing it again, read the other way, moves only its own.
func TestOwnerMovesOnlyWhatAMemberChangeMust(t *testing.T) {
	before := []string{"r1", "r2", "r3"}
	after := []string{"r1", "r2", "r3", "r4"}
	moved := 0
	const keys = 4000
	for i := range keys {
		key := fmt.Sprintf("k%d", i)
		was, _ := Owner(before, key)
		is, _ := Owner(after, key)
		if was != is {
			moved++
			if is != "r4" {
				t.Fatalf("%s moved from %s to %s, not to the new member", key, was, is)
			}
		}
	}
	if moved < keys/4-250 || moved > keys/4+250 {
		t.Errorf("adding a fourth member moved %d of %d keys, far from a quarter", moved, keys)
	}
}

// The generation depends on the files alone: the same files give the same
// generation whatever order the map holds them in, any change to a name or
// a content changes it, and a name and a content cannot trade bytes.
func TestGenerationIsTheDigestOfTheFiles(t *testing.T) {
	a := map[string]string{"config.yaml": "collectors: []\n", "teams/a.yaml": "x"}
	b := map[string]string{"teams/a.yaml": "x", "config.yaml": "collectors: []\n"}
	if Generation(a) != Generation(b) {
		t.Error("the same files gave two generations")
	}
	if len(Generation(a)) != 32 {
		t.Errorf("the generation %q is not 32 hex digits", Generation(a))
	}
	for _, other := range []map[string]string{
		{"config.yaml": "collectors: []\n", "teams/a.yaml": "y"},
		{"config.yaml": "collectors: []\n", "teams/b.yaml": "x"},
		{"config.yaml": "collectors: []\n"},
	} {
		if Generation(other) == Generation(a) {
			t.Errorf("%v has the generation of %v", other, a)
		}
	}
	if Generation(map[string]string{"ab": "c"}) == Generation(map[string]string{"a": "bc"}) {
		t.Error("a name and a content traded a byte and kept the generation")
	}
	bundle := &Bundle{Files: a}
	bundle.Seal()
	if bundle.Generation != Generation(a) {
		t.Errorf("Seal set %s, want %s", bundle.Generation, Generation(a))
	}
}

// CheckFiles takes a bundle of relative paths inside its directory with a
// configuration, and refuses every other.
func TestCheckFilesRefusesPathsOutsideTheBundle(t *testing.T) {
	ok := map[string]string{ConfigFile: "", StaticTargetsFile: "", "teams/a.yaml": "", "a/b/c.yaml": ""}
	if err := CheckFiles(ok); err != nil {
		t.Errorf("a good bundle was refused: %v", err)
	}
	if err := CheckFiles(map[string]string{StaticTargetsFile: ""}); err == nil {
		t.Error("a bundle without its configuration was taken")
	}
	for _, name := range []string{"", "/etc/passwd", "../x", "a/../../x", "a/../b", "./a", "a//b", "a/", ".", "..", `a\b`, "a\x00b"} {
		if err := CheckFiles(map[string]string{ConfigFile: "", name: ""}); err == nil {
			t.Errorf("the file name %q was taken", name)
		}
	}
}

// CheckFiles refuses a bundle that names a file also as a directory of
// another, by whole path components: no directory can hold both, so such a
// bundle could never be written. Names that only share leading characters
// are taken.
func TestCheckFilesRefusesAFileThatIsAlsoADirectory(t *testing.T) {
	for _, names := range [][]string{{"a", "a/b"}, {"a/b", "a/b/c.yaml"}, {ConfigFile + "/x"}} {
		files := map[string]string{ConfigFile: ""}
		for _, name := range names {
			files[name] = ""
		}
		err := CheckFiles(files)
		if err == nil || !strings.Contains(err.Error(), "both as a file and as a directory") {
			t.Errorf("%v: %v", names, err)
		}
	}
	if err := CheckFiles(map[string]string{ConfigFile: "", "a": "", "ab/c": "", "a.d/e": "", "a-b": ""}); err != nil {
		t.Errorf("names sharing leading characters were refused: %v", err)
	}
}

// A heartbeat's capacity is taken in thousandths within MinCapacity and
// MaxCapacity, the nearest bound for one outside them, NaN included, and
// DefaultCapacity for none; the field is left out of a heartbeat that has
// none.
func TestCapacityMilli(t *testing.T) {
	for capacity, want := range map[float64]int64{0: 1000, 1: 1000, 2.5: 2500, 1.2345: 1235, 0.1: 100, 0.0999: 100, -3: 100, 100: 100000, 1e9: 100000, math.Inf(1): 100000, math.NaN(): 100} {
		if got := CapacityMilli(capacity); got != want {
			t.Errorf("a capacity of %v is %d thousandths, want %d", capacity, got, want)
		}
	}
	if b, _ := json.Marshal(Heartbeat{Member: "m"}); strings.Contains(string(b), "capacity") {
		t.Errorf("a heartbeat of no capacity says %s", b)
	}
}

// A share is written as a bundle's rate-share.yaml and read back; one
// outside (0, 1], or none, is refused.
func TestARateShareIsWrittenAndRead(t *testing.T) {
	for _, share := range []float64{1, 0.25, 1.0 / 3} {
		if got, err := ParseRateShare(RateShareText(share)); err != nil || got != share {
			t.Errorf("%v: read %v, %v", share, got, err)
		}
	}
	for _, text := range []string{"share: 0\n", "share: 1.5\n", "share: x\n", "# nothing\n"} {
		if _, err := ParseRateShare(text); err == nil {
			t.Errorf("%q was read", text)
		}
	}
}

// A replica's address is a host name or an IP address and a port from 1 to
// 65535, what Prometheus can be sent as a probe's __address__; a URL, a
// host with a space, a slash or an @, a bare IPv6 address, a zone and a
// named or out-of-range port are none.
func TestAReplicasAddressIsAHostAndAPort(t *testing.T) {
	for address, want := range map[string]bool{
		"exporter-0.exporter.monitoring.svc:8080": true, "10.0.0.7:8080": true, "[fd00::12]:8080": true, "my_host:1": true, "h:65535": true,
		"http://exporter-0:8080": false, "a b:1": false, "user@h:1": false, "a/b:1": false, "h:0": false, "h:65536": false, "h:http": false,
		"h:+1": false, ":8080": false, "h": false, "[fd00::12%eth0]:8080": false, "[10.0.0.7]:8080": false, "<b>:1": false, "h\x1b:1": false,
	} {
		if got := ValidAddress(address); got != want {
			t.Errorf("%q is taken: %t, want %t", address, got, want)
		}
	}
}
