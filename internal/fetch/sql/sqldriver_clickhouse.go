//go:build sql_driver_clickhouse

package sql

import (
	"context"
	"crypto/tls"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/chcol"
	chproto "github.com/ClickHouse/clickhouse-go/v2/lib/proto"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The clickhouse driver is ClickHouse/clickhouse-go. It is built in only
// with the sql_driver_clickhouse tag (SQL_DRIVERS=clickhouse). ClickHouse
// has no transactions. Every statement is sent with the setting
// readonly=1, which only lets it read. The server stops it at the scrape's
// deadline, when the driver cancels it: on the native protocol with a
// cancel packet, and on http by ending the request, with the setting
// cancel_http_readonly_queries_on_client_close=1 so the server then stops
// the statement. A limit of the account's that would cut the answer short
// fails the statement instead (clickHouseOverflowModes). protocol is native (port 9000, or 9440 with TLS) or http
// (8123, or 8443 with TLS). compress is none, lz4 or zstd. secure turns on
// TLS. On the http protocol, the driver's requests go to the target, never
// through a proxy (clickHouseNoProxy).
func init() {
	registerSQLDriver(&sqlDriver{
		name:      fetch.SQLDriverClickHouse,
		port:      clickHousePort,
		options:   map[string][]string{"protocol": {"native", "http"}, "compress": {"none", "lz4", "zstd"}, "secure": {"false", "true"}},
		tlsOption: "secure",
		tlsModes:  map[string]sqlTLSMode{"false": sqlTLSOff, "true": sqlTLSVerify},
		connect:   connectClickHouse,
		run:       sqlPlain,
		readOnly:  "setting",
		value:     clickHouseValue,

		serverError: clickHouseServerError,
	})
}

// clickHouseValue reads the values the driver gives in forms of their own.
// An Int128, UInt128, Int256 or UInt256 is a big.Int, not a pointer to one. A
// value of a LowCardinality(Nullable(...)) is a pointer, nil for NULL. A
// Dynamic or a Variant, as a JSON column's path is, holds the value of
// whichever type it has. An Array(UInt8) is a []byte, which would be read as
// text, so it is refused as every other array is.
func clickHouseValue(v any, dbType string) (any, error) {
	switch x := v.(type) {
	case big.Int:
		return &x, nil
	case *big.Int:
		if x == nil {
			return nil, nil
		}
		return x, nil
	case chcol.Variant:
		if x.Nil() {
			return nil, nil
		}
		return clickHouseValue(x.Any(), dbType)
	case []byte:
		return nil, fmt.Errorf("holds an array, of the column type %s, which the exporter does not read; convert it in the statement to a number or text", dbType)
	}
	if p := reflect.ValueOf(v); p.Kind() == reflect.Pointer {
		if p.IsNil() {
			return nil, nil
		}
		if p.Elem().Kind() != reflect.Struct || p.Elem().Type() == reflect.TypeFor[time.Time]() {
			return p.Elem().Interface(), nil
		}
	}
	return v, nil
}

// clickHouseServerError recognises the server's exception, which the driver
// gives as a proto.Exception on either protocol, by its code. Its message
// quotes the statement it failed on.
func clickHouseServerError(err error) (string, bool) {
	var exception *chproto.Exception
	if !errors.As(err, &exception) {
		return "", false
	}
	return "code " + strconv.Itoa(int(exception.Code)), true
}

// clickHousePort is the port of a target that names none: the protocol's,
// plain or with TLS.
func clickHousePort(options map[string]string) string {
	secure := options["secure"] == "true"
	if options["protocol"] == "http" {
		if secure {
			return "8443"
		}
		return "8123"
	}
	if secure {
		return "9440"
	}
	return "9000"
}

// clickHouseOverflowModes are the settings that say what a statement past
// one of the account's limits (max_rows_to_read, max_result_rows,
// max_execution_time and the like) does. The server's default is throw, an
// error. A profile that sets one to break, or any for group_by, has the
// server answer with what it had read by then and say nothing of it: a
// count of a part of the table, which nothing tells from the whole's. So
// every statement is sent with throw. An account of readonly=1 may change no
// setting, but may be sent those it has already. Its statements are refused
// only when its profile has another mode.
var clickHouseOverflowModes = []string{
	"read_overflow_mode", "result_overflow_mode", "timeout_overflow_mode", "group_by_overflow_mode", "sort_overflow_mode",
	"set_overflow_mode", "join_overflow_mode", "distinct_overflow_mode", "transfer_overflow_mode",
}

// clickHouseOptions is the configuration of a connection made with spec.
func clickHouseOptions(spec *sqlConnectSpec) *clickhouse.Options {
	options := &clickhouse.Options{
		Addr:        []string{spec.hostPort},
		Auth:        clickhouse.Auth{Database: spec.database, Username: spec.username, Password: spec.password},
		TLS:         spec.tls,
		Settings:    clickhouse.Settings{"readonly": 1},
		DialContext: clickHouseDial(spec),
		ClientInfo:  clickhouse.ClientInfo{Products: []struct{ Name, Version string }{{Name: spec.appName}}},
		DialTimeout: 30 * time.Second,
	}
	for _, mode := range clickHouseOverflowModes {
		options.Settings[mode] = "throw"
	}
	if spec.options["protocol"] == "http" {
		options.Protocol = clickhouse.HTTP
		options.TransportFunc = clickHouseNoProxy
		// Over http the driver cancels a statement at the deadline by
		// ending its request. The server stops a read-only statement whose
		// client went away only with this setting, which is off by default.
		// The driver sends its settings with every request (conn_http.go).
		options.Settings["cancel_http_readonly_queries_on_client_close"] = 1
	}
	switch spec.options["compress"] {
	case "lz4":
		options.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	case "zstd":
		options.Compression = &clickhouse.Compression{Method: clickhouse.CompressionZSTD}
	}
	return options
}

// clickHouseNoProxy is the driver's http transport without a proxy. The
// driver's transport takes the proxy from HTTP_PROXY, HTTPS_PROXY and
// NO_PROXY (clickhouse-go conn_http.go, createHTTPRoundTripper). That
// would send the request to the proxy, a host the exporter's dialer
// refuses, while a statement, like every other driver's, goes to the
// target itself.
func clickHouseNoProxy(transport *http.Transport) (http.RoundTripper, error) {
	transport.Proxy = nil
	return transport, nil
}

// clickHouseDial is the driver's dial function: the exporter's dialer, plus
// the TLS handshake over the dialed connection on the native protocol with
// TLS. The driver wraps its connection in TLS only when it dials itself,
// never when given a dial function (clickhouse-go conn.go, dial). Without
// the handshake here the login would go in plaintext. On the http protocol
// net/http makes the handshake itself over the dialed connection.
func clickHouseDial(spec *sqlConnectSpec) func(ctx context.Context, address string) (net.Conn, error) {
	if spec.tls == nil || spec.options["protocol"] == "http" {
		return func(ctx context.Context, address string) (net.Conn, error) {
			return spec.dial(ctx, "tcp", address)
		}
	}
	return func(ctx context.Context, address string) (net.Conn, error) {
		conn, err := spec.dial(ctx, "tcp", address)
		if err != nil {
			return nil, err
		}
		secured := tls.Client(conn, spec.tls)
		if err := secured.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return secured, nil
	}
}

func connectClickHouse(ctx context.Context, spec *sqlConnectSpec) (driver.Conn, error) {
	return clickhouse.Connector(clickHouseOptions(spec)).Connect(ctx)
}
