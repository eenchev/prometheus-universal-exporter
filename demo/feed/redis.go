package main

// The warehouses' queues, on a Redis that speaks enough of RESP2 for the
// demo's redis collectors: INFO, LLEN and HGETALL. A packing line pushes
// each parcel it packs onto its warehouse's list, dispatch:<warehouse>, and
// the dispatch job empties it down to the parcels it leaves for its next
// runs, so a list is as long as the parcels MySQL says wait to be shipped
// (fulfilment.go). warehouse:<warehouse> is a hash of the same warehouse's
// counts.

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// serveRedis answers each command of a connection, one after another, and
// ends one that sent none for a minute: dispatch_queue_redis keeps its
// connection between scrapes.
func serveRedis(l net.Listener) error {
	return accept(l, func(conn net.Conn) {
		r := bufio.NewReader(conn)
		for {
			args, err := redisCommand(r)
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(time.Minute))
			if _, err := io.WriteString(conn, redisReply(args)); err != nil {
				return
			}
		}
	})
}

// redisCommand reads a command as a client sends it: an array of bulk
// strings, none long.
func redisCommand(r *bufio.Reader) ([]string, error) {
	n, err := redisLength(r, '*', 16)
	if err != nil {
		return nil, err
	}
	args := make([]string, n)
	for i := range args {
		size, err := redisLength(r, '$', 4096)
		if err != nil {
			return nil, err
		}
		data := make([]byte, size+2)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, err
		}
		args[i] = string(data[:size])
	}
	return args, nil
}

// redisLength reads a line of kind and a length, from 0 to most.
func redisLength(r *bufio.Reader, kind byte, most int) (int, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil || line[0] != kind || n < 0 || n > most {
		return 0, fmt.Errorf("not a command: %q", line)
	}
	return n, nil
}

func redisBulk(s string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s) }

func redisReply(args []string) string {
	if len(args) == 0 {
		return "-ERR no command\r\n"
	}
	arg := ""
	if len(args) > 1 {
		arg = args[1]
	}
	switch strings.ToUpper(args[0]) {
	case "INFO":
		return redisBulk(redisInfo(strings.ToLower(arg)))
	case "LLEN":
		if w, ok := strings.CutPrefix(arg, "dispatch:"); ok && index(warehouses, w) >= 0 {
			f := fulfilmentAt(w, worldSeconds())
			return fmt.Sprintf(":%d\r\n", f.packed-f.shipped)
		}
		return ":0\r\n"
	case "HGETALL":
		w, ok := strings.CutPrefix(arg, "warehouse:")
		if !ok || index(warehouses, w) < 0 {
			return "*0\r\n"
		}
		f := fulfilmentAt(w, worldSeconds())
		var b strings.Builder
		b.WriteString("*8\r\n")
		for _, s := range []string{"region", warehouseRegion(w), "ordered", strconv.Itoa(f.ordered), "packed", strconv.Itoa(f.packed), "shipped", strconv.Itoa(f.shipped)} {
			b.WriteString(redisBulk(s))
		}
		return b.String()
	}
	return fmt.Sprintf("-ERR unknown command '%s'\r\n", args[0])
}

// redisInfo is INFO's text, of one section or of them all. The commands and
// the lookups grow with the parcels, and the memory with those waiting.
func redisInfo(section string) string {
	t := worldSeconds()
	packed, shipped := 0, 0
	for _, w := range warehouses {
		f := fulfilmentAt(w, t)
		packed, shipped = packed+f.packed, shipped+f.shipped
	}
	waiting := packed - shipped
	memory := 1<<20 + waiting*512
	sections := []struct {
		name  string
		lines []string
	}{
		{"Server", []string{"redis_version:8.4.0", "redis_mode:standalone", fmt.Sprintf("uptime_in_seconds:%d", int(t))}},
		// A packing line and a dispatch job of each warehouse.
		{"Clients", []string{fmt.Sprintf("connected_clients:%d", 2*len(warehouses)+1), "blocked_clients:0", "maxclients:10000"}},
		{"Memory", []string{fmt.Sprintf("used_memory:%d", memory), fmt.Sprintf("used_memory_human:%.2fM", float64(memory)/(1<<20)), "maxmemory:16777216", "maxmemory_policy:noeviction"}},
		// Each parcel is pushed, popped, and counted in its hash at both.
		{"Stats", []string{fmt.Sprintf("total_commands_processed:%d", 2*(packed+shipped)), fmt.Sprintf("keyspace_hits:%d", packed+2*shipped), fmt.Sprintf("keyspace_misses:%d", shipped/60), "evicted_keys:0"}},
		{"Keyspace", []string{fmt.Sprintf("db0:keys=%d,expires=0,avg_ttl=0", 2*len(warehouses))}},
	}
	var b strings.Builder
	for _, s := range sections {
		if section != "" && section != strings.ToLower(s.name) {
			continue
		}
		fmt.Fprintf(&b, "# %s\r\n%s\r\n\r\n", s.name, strings.Join(s.lines, "\r\n"))
	}
	return b.String()
}
