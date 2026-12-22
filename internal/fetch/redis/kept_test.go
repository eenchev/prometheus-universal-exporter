package redis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redistest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// keptRedis is a server with a password, and a collector that keeps its
// connection, logged in and with a database selected.
func keptRedis(t *testing.T, server *redistest.Server, edit ...func(*model.Collector)) *model.Collector {
	t.Helper()
	server.SetInfo(redisInfo...)
	server.RequirePassword("", "server-pass")
	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte("server-pass"), 0o600); err != nil {
		t.Fatal(err)
	}
	return redisCollector(t, append(edit, func(c *model.Collector) {
		c.Request.KeepConnection, c.Request.PasswordFile = true, file
		testutil.EditCollectorOwn(c, func(r *RedisConfig) { r.DB = 3 })
	})...)
}

// With keep_connection scrapes share a connection, on which AUTH and SELECT
// are sent once, and a changed password logs in again.
func TestAKeptRedisConnection(t *testing.T) {
	for scheme, server := range map[string]*redistest.Server{"redis": redistest.New(t), "rediss": redistest.NewTLS(t)} {
		t.Run(scheme, func(t *testing.T) {
			c := keptRedis(t, server, func(c *model.Collector) { c.Request.TLS.CAFile = server.CAFile })
			kept := fetchtest.Kept{Collector: c, Server: server.Addr, Target: func(addr string) string { return scheme + "://" + addr }}
			fetchtest.CheckKept(t, kept)
			before := len(server.Commands())
			fetchtest.CheckKeptLogin(t, kept, func() {
				if err := os.WriteFile(c.Request.PasswordFile, []byte("another"), 0o600); err != nil {
					t.Fatal(err)
				}
				server.RequirePassword("", "another")
			})
			var sent []string
			for _, command := range server.Commands()[before:] {
				sent = append(sent, strings.Join(command, " "))
			}
			if got, want := strings.Join(sent, "|"), "AUTH server-pass|SELECT 3|INFO|INFO|AUTH another|SELECT 3|INFO|INFO"; got != want {
				t.Errorf("the server was sent %s, want %s", got, want)
			}
			fetchtest.CheckKeptFields(t, *c)
		})
	}
}

// The connection to a Sentinel is kept as the primary's is, and the
// Sentinel is asked at each scrape, so a failover is followed.
func TestAKeptRedisSentinelConnection(t *testing.T) {
	primary := redistest.New(t)
	sentinel := redisSentinelOf(t, primary.Addr)
	c := keptRedis(t, primary, withSentinel(RedisSentinel{Master: "mymaster"}))
	kept := fetchtest.Kept{Collector: c, Server: sentinel.Addr, Target: func(addr string) string { return addr }, Beside: 1}
	fetchtest.CheckKept(t, kept)
	if _, err := redisScrape(t, c, sentinel.Addr, nil); err != nil {
		t.Fatal(err)
	}
	other := redistest.New(t)
	other.SetInfo(redisInfo...)
	other.RequirePassword("", "server-pass")
	host, port, _ := strings.Cut(other.Addr, ":")
	sentinel.Reply("SENTINEL GET-MASTER-ADDR-BY-NAME mymaster", "*2\r\n"+redistest.Bulk(host)+redistest.Bulk(port))
	if body, err := redisScrape(t, c, sentinel.Addr, nil); err != nil || !strings.Contains(body, other.Addr) {
		t.Errorf("after a failover the scrape read %s, %v", body, err)
	}
}
