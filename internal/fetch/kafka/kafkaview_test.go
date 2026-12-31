package kafka

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/kafkatest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// sharingKafka is a collector with request.metadata_ttl, a minute.
func sharingKafka(t *testing.T, edit func(*model.Collector, *KafkaConfig)) *model.Collector {
	t.Helper()
	return kafkaCollector(t, func(c *model.Collector, r *KafkaConfig) {
		c.Name = "sharing"
		r.MetadataTTL = model.Duration(time.Minute)
		if edit != nil {
			edit(c, r)
		}
	})
}

func kafkaShardOf(k *kafkatest.Cluster, i, n int) string {
	return fmt.Sprintf("%s/shards/%dof%d", k.Brokers[0].Addr, i, n)
}

// reported is what a shard reports, without what turns on when it was
// scraped.
func reported(t *testing.T, doc kafkaDocument) string {
	t.Helper()
	doc.Groups = withoutSeconds(doc.Groups)
	doc.Address, doc.DurationSeconds = "", 0
	return kafkaJSON(t, doc)
}

// With request.metadata_ttl the shards that one exporter reads ask the whole
// metadata once, and each its own topics' alone; what
// they report is what each would by itself, whatever the cluster went through
// since: here each change is made between the scrape that read the view and
// those that share it.
func TestKafkaShardsShareTheirMetadata(t *testing.T) {
	const shards = 3
	for name, change := range map[string]func(k *kafkatest.Cluster){
		"nothing": func(*kafkatest.Cluster) {},
		"leaders moved": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) {
				for i := range 12 {
					for j := range c.Topics[i].Partitions {
						c.Topics[i].Partitions[j].Leader = 3 - c.Topics[i].Partitions[j].Leader
						c.Topics[i].Partitions[j].ISR = []int32{3 - c.Topics[i].Partitions[j].Leader}
					}
				}
			})
		},
		"leaders are gone": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) {
				for i := range 6 {
					c.Topics[i].Partitions[1].Leader = -1
				}
			})
		},
		"leaders are back": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) {
				for i := range 12 {
					c.Topics[i].Partitions[1].Leader = 2
				}
			})
		},
		"a broker is gone and its partitions and groups moved": func(k *kafkatest.Cluster) {
			k.Stop(2)
			k.Disconnect()
			k.Edit(func(c *kafkatest.Cluster) {
				for i := range 12 {
					c.Topics[i].Partitions[1].Leader = 1
				}
				for i := range c.Groups {
					if c.Groups[i].Coordinator == 2 {
						c.Groups[i].Coordinator = 3
					}
				}
				c.Brokers = slices.Delete(c.Brokers, 1, 2)
			})
		},
		"a broker is gone and the cluster has not said so": func(k *kafkatest.Cluster) {
			k.Stop(3)
			k.Disconnect()
			k.Edit(func(c *kafkatest.Cluster) {
				c.Groups = slices.DeleteFunc(c.Groups, func(g kafkatest.Group) bool { return g.Coordinator == 3 })
				c.Topics = c.Topics[:12]
			})
		},
		"groups moved with the partitions they are kept in": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) {
				for i := range c.Groups {
					c.Groups[i].Coordinator = c.Groups[i].Coordinator%3 + 1
				}
				c.Topics[12].Partitions[0].Leader = 1
			})
		},
		"groups moved and the login does not see where to": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) {
				for i := range c.Groups {
					c.Groups[i].Coordinator = c.Groups[i].Coordinator%3 + 1
				}
			})
		},
		"a group is deleted": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) { c.Groups = c.Groups[3:] })
		},
		"a topic has more partitions": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) {
				for i := range 12 {
					c.Topics[i].Partitions = append(c.Topics[i].Partitions, kafkatest.Partition{Leader: 3, Replicas: []int32{3}, ISR: []int32{3}, Newest: 70})
				}
				for i := range c.Groups {
					for topic := range c.Groups[i].Offsets {
						c.Groups[i].Offsets[topic][2] = 7
					}
				}
			})
		},
		"topics are deleted": func(k *kafkatest.Cluster) {
			k.Edit(func(c *kafkatest.Cluster) { c.Topics = c.Topics[4:] })
		},
	} {
		t.Run(name, func(t *testing.T) {
			k := kafkaShardedCluster(t)
			k.Edit(func(c *kafkatest.Cluster) {
				if strings.Contains(name, "does not see") {
					c.Topics = c.Topics[:12]
				}
				if name == "leaders are back" {
					for i := range 12 {
						c.Topics[i].Partitions[1].Leader = -1
					}
				}
				// Broker 3 leads some too.
				c.Topics[7].Partitions[0].Leader, c.Topics[7].Partitions[0].Replicas = 3, []int32{3, 1}
			})
			settings := func(_ *model.Collector, r *KafkaConfig) {
				r.LogDirs, r.TopicConfigs = true, []string{"retention.ms"}
			}
			sharing, alone := sharingKafka(t, settings), kafkaCollector(t, settings)
			from := k.WholeMetadata()
			if _, err := kafkaDoc(t, sharing, kafkaShardOf(k, 1, shards)); err != nil {
				t.Fatal(err)
			}
			change(k)
			// The first shard reads the view again, so it comes last.
			for _, i := range []int{2, 3, 1} {
				got, err := kafkaDoc(t, sharing, kafkaShardOf(k, i, shards))
				if err != nil {
					t.Fatal(err)
				}
				if name == "nothing" && i == 2 {
					if read := k.WholeMetadata() - from; read != 1 {
						t.Errorf("the whole metadata was asked for %d times by two shards, want once", read)
					}
				}
				want, err := kafkaDoc(t, alone, kafkaShardOf(k, i, shards))
				if err != nil {
					t.Fatal(err)
				}
				if g, w := reported(t, got), reported(t, want); g != w {
					t.Errorf("shard %d\n%s\nwant\n%s", i, g, w)
				}
			}
		})
	}
}

// A topic made since the view was read is reported once it is
// request.metadata_ttl old, a group at once, and a view of the cluster the
// broker was one of before is not used.
func TestTheSharedKafkaMetadataIsReadAgain(t *testing.T) {
	k := kafkaShardedCluster(t)
	now := time.Now()
	t.Cleanup(kafkaViewsNow.Set(func() time.Time { now = now.Add(time.Millisecond); return now }))
	c := sharingKafka(t, nil)
	has := func(after string, topics, groups bool) {
		t.Helper()
		doc, err := kafkaDoc(t, c, kafkaShardOf(k, 2, 2))
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.ContainsFunc(doc.Topics, func(d kafkaTopicDoc) bool { return strings.HasPrefix(d.Name, "new") }); got != topics {
			t.Errorf("%s: new topics %v, want %v", after, got, topics)
		}
		if got := slices.ContainsFunc(doc.Groups, func(d kafkaGroupDoc) bool { return strings.HasPrefix(d.Group, "new") }); got != groups {
			t.Errorf("%s: new groups %v, want %v", after, got, groups)
		}
	}
	has("at first", false, false)
	add := func(c *kafkatest.Cluster) {
		for i := range 20 {
			c.Groups = append(c.Groups, kafkatest.Group{Name: fmt.Sprint("new", i), Protocol: "consumer", State: "Empty", Coordinator: 1})
			c.Topics = append(c.Topics, kafkatest.Topic{Name: fmt.Sprint("new", i), Partitions: []kafkatest.Partition{{Leader: 1, Replicas: []int32{1}, ISR: []int32{1}}}})
		}
	}
	k.Edit(add)
	has("within metadata_ttl", false, true)
	now = now.Add(time.Minute)
	has("after metadata_ttl", true, true)
	k.Edit(func(c *kafkatest.Cluster) { c.ClusterID, c.Topics, c.Groups = "another", c.Topics[:12], c.Groups[:12] })
	has("of another cluster", false, false)
	k.Edit(add)
	has("of another cluster, within metadata_ttl", false, true)
}

// Scrapes of another collector, another login or a whole cluster do not share
// a view, and neither do those of a collector without request.metadata_ttl.
func TestKafkaMetadataIsSharedByOneLogin(t *testing.T) {
	k := kafkaShardedCluster(t)
	k.Edit(func(c *kafkatest.Cluster) {
		c.Mechanisms, c.Users = []string{"PLAIN"}, map[string]string{"ann": "one", "bob": "one"}
	})
	password := kafkaFile(t, "one")
	as := func(name, user string, ttl time.Duration) *model.Collector {
		return kafkaCollector(t, func(c *model.Collector, r *KafkaConfig) {
			c.Name, c.Request.Username, c.Request.PasswordFile, r.MetadataTTL = name, user, password, model.Duration(ttl)
		})
	}
	reads := func(c *model.Collector, target string) bool {
		t.Helper()
		from := k.WholeMetadata()
		if _, err := kafkaDoc(t, c, target); err != nil {
			t.Fatal(err)
		}
		return k.WholeMetadata() > from
	}
	second, third, whole := kafkaShardOf(k, 2, 3), kafkaShardOf(k, 3, 3), k.Brokers[0].Addr
	for _, step := range []struct {
		what   string
		c      *model.Collector
		target string
		reads  bool
	}{
		{"the first scrape", as("a", "ann", time.Minute), second, true},
		{"another shard", as("a", "ann", time.Minute), third, false},
		{"the first shard", as("a", "ann", time.Minute), kafkaShardOf(k, 1, 3), true},
		{"the whole", as("a", "ann", time.Minute), whole, true},
		{"another user", as("a", "bob", time.Minute), third, true},
		{"another collector", as("b", "ann", time.Minute), third, true},
		{"a collector that does not share", as("a", "ann", 0), third, true},
		{"the first login again", as("a", "ann", time.Minute), second, false},
	} {
		if got := reads(step.c, step.target); got != step.reads {
			t.Errorf("%s: reads %v, want %v", step.what, got, step.reads)
		}
	}
	k.Edit(func(c *kafkatest.Cluster) { c.Users["ann"] = "two" })
	if err := os.WriteFile(password, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !reads(as("a", "ann", time.Minute), third) {
		t.Error("another password shares the view of the one before")
	}
}

// Shards scraped at once wait for the one that reads the view, with kept
// connections that another waits for too, and one that waits ends by its own
// deadline or reads the view itself while the other is held up.
func TestKafkaShardsWaitForTheirMetadata(t *testing.T) {
	k := kafkaShardedCluster(t)
	one := 1
	c := sharingKafka(t, func(c *model.Collector, _ *KafkaConfig) {
		c.Request.KeepConnection, c.Request.Connections = true, &model.Connections{MaxPerTarget: &one}
	})
	t.Cleanup(fetch.CloseConnections)
	from := k.WholeMetadata()
	var all sync.WaitGroup
	for i := range 8 {
		all.Go(func() {
			if doc, err := kafkaDoc(t, c, kafkaShardOf(k, i+1, 8)); err != nil || len(doc.Errors) > 0 {
				t.Errorf("shard %d: %v, %q", i+1, err, doc.Errors)
			}
		})
	}
	all.Wait()
	// The first shard reads one of its own unless it is the one that reads.
	if n := k.WholeMetadata() - from; n > 2 {
		t.Errorf("the whole metadata was asked for %d times by eight shards", n)
	}

	forgetKafkaClusters()
	c = sharingKafka(t, nil)
	held, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	var let sync.Once
	defer let.Do(func() { close(release) })
	k.Edit(func(cluster *kafkatest.Cluster) {
		cluster.Wait = func(_ int32, api int16) {
			if api == kafkatest.Metadata && first.CompareAndSwap(false, true) {
				close(held)
				<-release
			}
		}
	})
	var reader sync.WaitGroup
	reader.Go(func() { _, _ = kafkaDoc(t, c, kafkaShardOf(k, 1, 3)) })
	<-held
	began := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := fetch.FetchCollector(ctx, kafkaShardOf(k, 2, 3), c, fetch.RequestOverrides{}, nil); err != nil || time.Since(began) < 400*time.Millisecond {
		t.Errorf("beside a scrape that is held up: %v after %s, want its own answer after half of its time", err, time.Since(began))
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if _, err := fetch.FetchCollector(ended, kafkaShardOf(k, 3, 3), c, fetch.RequestOverrides{}, nil); err == nil {
		t.Error("a scrape that was ended has an answer")
	}
	let.Do(func() { close(release) })
	reader.Wait()
}

// A shared view counts in the response limit of each scrape that has it, and
// the views kept are held to kafkaMaxViewBytes, the last read kept.
func TestTheSharedKafkaMetadataIsBounded(t *testing.T) {
	k := kafkaShardedCluster(t)
	c := sharingKafka(t, nil)
	if _, err := kafkaDoc(t, c, kafkaShardOf(k, 1, 3)); err != nil {
		t.Fatal(err)
	}
	c.Limits.MaxResponseBytes = 600
	if _, err := kafkaDoc(t, c, kafkaShardOf(k, 2, 3)); err == nil || !strings.Contains(err.Error(), "response limit of 600 bytes") {
		t.Errorf("a view past the limit: %v", err)
	}
	c.Limits.MaxResponseBytes = 0
	t.Cleanup(kafkaMaxViewBytes.Set(1))
	other := sharingKafka(t, func(c *model.Collector, _ *KafkaConfig) { c.Name = "other" })
	if _, err := kafkaDoc(t, other, kafkaShardOf(k, 2, 3)); err != nil {
		t.Fatal(err)
	}
	kafkaViews.Lock()
	defer kafkaViews.Unlock()
	if len(kafkaViews.kept) != 1 {
		t.Errorf("%d views are kept, want the last", len(kafkaViews.kept))
	}
	for key := range kafkaViews.kept {
		if key.collector != "other" {
			t.Errorf("the view of %s is kept", key.collector)
		}
	}
}
