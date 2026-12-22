package redis

import (
	"bufio"
	"bytes"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// FuzzRedisReplyReadsAnyAnswer holds the reader of a RESP2 reply, and the
// readers of what it read in every shape, to any bytes: they read them or
// refuse them, never panicking, and the reply is held to the budget
// (go test -run=^$ -fuzz=FuzzRedisReplyReadsAnyAnswer ./internal/fetch/redis).
func FuzzRedisReplyReadsAnyAnswer(f *testing.F) {
	for _, seed := range []string{
		"+OK\r\n", "-ERR no\r\n", ":12\r\n", "$3\r\nabc\r\n", "$-1\r\n", "*2\r\n$1\r\na\r\n:1\r\n",
		"*1\r\n*2\r\n+a\r\n+b\r\n", "$20\r\n# Server\r\nversion:7\r\n\r\n", "*-1\r\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		s := &redisConn{net: &fetch.NetConn{Reader: bufio.NewReader(bytes.NewReader(b))}, limit: 1 << 16}
		reply, err := s.reply(0)
		if s.read > s.limit+redisMaxLine {
			t.Fatalf("%d bytes read of a budget of %d", s.read, s.limit)
		}
		if err != nil {
			return
		}
		for _, shape := range []redisReplyShape{redisPlain, redisPairs, redisPairsList, redisInfoText} {
			_, _ = redisJSON(reply, shape)
		}
		redisKind(reply)
		parseRedisInfo(string(b), map[string]map[string]any{})
	})
}
