package fetch

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// HostPort is a server as a target or a setting names it: its host as
// CanonicalHost writes it, and its port, "" for none.
type HostPort struct {
	Host, Port string
}

// String is the address dialed, host:port.
func (h HostPort) String() string { return net.JoinHostPort(h.Host, h.Port) }

// Number is the port as a number, 0 for none.
func (h HostPort) Number() int {
	n, _ := strconv.Atoi(h.Port)
	return n
}

// ParseHostPort reads target, what is left of the target raw without its
// scheme: host, host:port or [v6]:port. It has the port defaultPort when
// target names none, and no port when defaultPort is "" too. A refusal
// shows examplePort as the port of an IPv6 address in brackets, and forms,
// such as "an ntp target is host or host:port", as what a target may be.
func ParseHostPort(raw, target, defaultPort, examplePort, forms string) (HostPort, error) {
	host, port := target, defaultPort
	if h, p, err := net.SplitHostPort(target); err == nil {
		host, port = h, p
	} else if strings.HasPrefix(target, "[") && strings.HasSuffix(target, "]") {
		host = target[1 : len(target)-1]
	} else if strings.Count(target, ":") == 1 {
		return HostPort{}, fmt.Errorf("target %q is not host or host:port; write an IPv6 address in brackets, as [2001:db8::1]:%s", raw, examplePort)
	}
	if host == "" {
		return HostPort{}, fmt.Errorf("target %q names no host; %s", raw, forms)
	}
	if port != "" || defaultPort != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return HostPort{}, fmt.Errorf("target %q has the port %q; want a number from 1 to 65535", raw, port)
		}
	}
	canonical, err := CanonicalHost(host)
	if err != nil {
		return HostPort{}, err
	}
	return HostPort{Host: canonical, Port: port}, nil
}
