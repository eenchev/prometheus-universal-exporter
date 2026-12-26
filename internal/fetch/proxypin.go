package fetch

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"time"

	xproxy "golang.org/x/net/proxy"
)

// A request through a proxy is sent to the address the exporter looked the
// target's name up at and checked against allowed_targets, denied_targets
// and the cloud metadata addresses (request.proxy_resolve: exporter, the
// default). Asked for the name, the proxy would look it up itself, and
// reach whatever its own resolver says, which nothing here checked: a
// metadata service's address on the proxy's own network, or an address
// the name changed to since. So the proxy is asked for a connection to the
// address: a tunnel with CONNECT from an http:// or https:// proxy, or a
// connection from a SOCKS5 one. The request then goes through it as it
// would go to the target directly, an http:// one's with its name in the
// Host header, an https:// one's TLS handshake naming and verifying it.
//
// An http:// target is reached through a tunnel too, as an https:// one is,
// rather than with the request sent to the proxy whole. That request's URL
// would have to carry the address, and a proxy takes the host of that URL
// as the Host it sends on (RFC 9112, section 3.2.2), so a virtual host
// would be asked for under its address.
//
// A proxy that allows targets by name alone, or tunnels to port 443 alone,
// refuses such requests. A collector behind one sets request.proxy_resolve:
// proxy, which asks the proxy for the name, as Go does; the exporter then
// still checks the name, and the addresses it finds for it when it can
// look them up (TargetPolicy.Unresolved).
//
// The guard of the request (PolicyGuard.check) holds the address it checked
// for each name. The transport's proxy function (pinnedProxy) sends such a
// request direct as far as the transport knows, and leaves the guard the
// tunnel to make for the request's host and port, which the transport's
// dialers make when it dials them (pinnedDialer, tlsDialer). It all stays
// in the *http.Transport, so http.Client's timeout and every reader of the
// client's transport see Go's own.

// proxyPin is a tunnel to make in place of a connection to a host and port:
// through proxy, with its credentials, to target, the checked address with
// the URL's port. name is the host's name, for the refusal of the tunnel.
type proxyPin struct {
	proxy  *url.URL
	target string
	name   string
}

// pinKey is the key a guard holds the tunnel to a host and port under, as
// both the proxy function and the dialers can write it.
func pinKey(host, port string) string {
	if canonical, err := CanonicalHost(host); err == nil {
		host = canonical
	}
	return net.JoinHostPort(host, port)
}

// pinOfDial is the tunnel the request whose context ctx is makes in place
// of a connection to address, nil for none.
func pinOfDial(ctx context.Context, address string) *proxyPin {
	guard, ok := ctx.Value(PolicyGuardKey{}).(*PolicyGuard)
	if !ok {
		return nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	return guard.tunnels[pinKey(host, port)]
}

// urlPort is the port of u, its scheme's when it names none.
func urlPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

// wrappingTransport is a client's transport that sends its requests on
// another, a login's tracer's or the count of idle connections'.
type wrappingTransport interface{ wrapped() http.RoundTripper }

// baseTransport is the *http.Transport under a client's transport, nil when
// it has none.
func baseTransport(rt http.RoundTripper) *http.Transport {
	switch t := rt.(type) {
	case wrappingTransport:
		return baseTransport(t.wrapped())
	case *http.Transport:
		return t
	}
	return nil
}

// pinnedProxy is the proxy function of a transport: proxy's answer, but
// for a request whose guard asks the proxy for addresses
// (request.proxy_resolve: exporter). Such a request goes direct as far as
// the transport knows, and its guard holds the tunnel through the proxy to
// the address it checked, which the dialers make. One to a host the guard
// never checked is refused rather than sent to the proxy by name.
func pinnedProxy(proxy func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	if proxy == nil {
		return nil
	}
	return func(req *http.Request) (*url.URL, error) {
		through, err := proxy(req)
		if err != nil || through == nil {
			return through, err
		}
		guard, ok := req.Context().Value(PolicyGuardKey{}).(*PolicyGuard)
		if !ok || !guard.pinning || guard.Policy == nil {
			return through, nil
		}
		addr, pinned := guard.pinOf(req.URL.Hostname())
		if !pinned {
			return nil, &TargetRefusedError{Host: req.URL.Hostname(), Reason: "the request goes through a proxy, and its host was not checked"}
		}
		port := urlPort(req.URL)
		guard.mu.Lock()
		if guard.tunnels == nil {
			guard.tunnels = map[string]*proxyPin{}
		}
		guard.tunnels[pinKey(req.URL.Hostname(), port)] = &proxyPin{proxy: through, target: net.JoinHostPort(addr.String(), port), name: req.URL.Hostname()}
		guard.mu.Unlock()
		return nil, nil
	}
}

// dialFunc is a transport's dialer.
type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// pinnedDialer is the DialContext of a transport: the tunnel to a pinned
// target (proxyPin), and dial's connection for everything else.
func pinnedDialer(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if pin := pinOfDial(ctx, address); pin != nil {
			return dialThroughProxy(ctx, dial, pin)
		}
		return dial(ctx, network, address)
	}
}

// tlsDialer is the DialTLSContext of a transport whose proxy, the
// collector's or one the environment names, is reached over TLS, at one of
// the addresses proxies. Go's transport makes its first TLS connection with
// this dialer: to the proxy itself, when a request goes through it, or to
// the target, when it does not or when its request's guard holds the
// tunnel to it (proxyPin). The proxy
// is greeted as proxyTLSDialer says. The target is greeted with the
// transport's TLS settings, request.tls, as Go would: the connection is
// handed over before its handshake, which the transport makes, and times
// in the request's trace, bounded by the request's time rather than the
// transport's TLSHandshakeTimeout.
func tlsDialer(dial dialFunc, transport *http.Transport, proxies []string) dialFunc {
	toProxy := proxyTLSDialer(countedDialer(dial), handshakeTimeout())
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		var conn net.Conn
		var err error
		switch pin := pinOfDial(ctx, address); {
		case pin != nil:
			conn, err = dialThroughProxy(ctx, dial, pin)
		case slices.Contains(proxies, address):
			return toProxy(ctx, network, address)
		default:
			conn, err = dial(ctx, network, address)
		}
		if err != nil {
			return nil, err
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			host = address
		}
		cfg := transport.TLSClientConfig.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName = host
		}
		return tls.Client(countedConn(ctx, conn), cfg), nil
	}
}

// proxyAddr is the host and port of a proxy's URL, its scheme's port when
// it names none, as Go's transport dials it.
func proxyAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// dialThroughProxy connects to the pin's target through its proxy: a
// tunnel asked of an http:// or https:// proxy with CONNECT, or a
// connection asked of a SOCKS5 one. The proxy is dialed with dial, so it is
// a connection of the request like any other. A failure to reach the proxy
// is a proxyconnect error, as Go's transport reports it.
func dialThroughProxy(ctx context.Context, dial dialFunc, pin *proxyPin) (net.Conn, error) {
	address := proxyAddr(pin.proxy)
	toProxy := func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
		}
		return conn, nil
	}
	switch pin.proxy.Scheme {
	case "socks5", "socks5h":
		var auth *xproxy.Auth
		if user := pin.proxy.User; user != nil {
			password, _ := user.Password()
			auth = &xproxy.Auth{User: user.Username(), Password: password}
		}
		socks, err := xproxy.SOCKS5("tcp", address, auth, contextDialer(toProxy))
		if err != nil {
			return nil, err
		}
		return socks.(xproxy.ContextDialer).DialContext(ctx, "tcp", pin.target)
	case "https":
		toProxy = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := proxyTLSDialer(dial, handshakeTimeout())(ctx, network, address)
			if err != nil {
				return nil, &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
			}
			return conn, nil
		}
	}
	conn, err := toProxy(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	if err := connectTunnel(ctx, conn, pin); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// contextDialer is a dialFunc as the dialer a SOCKS5 proxy is reached by.
type contextDialer dialFunc

func (d contextDialer) Dial(network, address string) (net.Conn, error) {
	return d(context.Background(), network, address)
}

func (d contextDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d(ctx, network, address)
}

// connectTunnel asks the proxy at the other end of conn for a tunnel to the
// pin's target, as Go's transport asks for one to a name: with the proxy's
// credentials, the answer's headers held to MaxResponseHeaderBytes, and a
// minute at most for the answer whatever the request's time. An answer
// other than 200 is the proxy's refusal.
func connectTunnel(ctx context.Context, conn net.Conn, pin *proxyPin) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	connect := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: pin.target}, Host: pin.target, Header: http.Header{}}
	if user := pin.proxy.User; user != nil {
		password, _ := user.Password()
		connect.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+password)))
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	err := connect.Write(conn)
	var resp *http.Response
	if err == nil {
		// Neither a TLS nor an HTTP server speaks before it is spoken
		// to, so nothing past the answer is read and lost.
		resp, err = http.ReadResponse(bufio.NewReader(&io.LimitedReader{R: conn, N: MaxResponseHeaderBytes}), connect)
	}
	if !stop() {
		return errors.Join(ctx.Err(), err)
	}
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		// Its body is left unread: the connection is closed.
		return &ProxyRefusedError{Target: pin.target, Status: resp.Status, Name: pin.name}
	}
	return resp.Body.Close()
}

// DialThroughProxy connects to target, an address and port that name was
// looked up at and checked, through the proxy, as a pinned request's tunnel
// is made (dialThroughProxy). It is for a type that dials by itself, as
// gRPC's does behind the environment's proxy, and counts the connection
// itself (SocketDial).
func DialThroughProxy(ctx context.Context, proxy *url.URL, target, name string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return dialThroughProxy(ctx, dialer.DialContext, &proxyPin{proxy: proxy, target: target, name: name})
}
