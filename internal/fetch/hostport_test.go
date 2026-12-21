package fetch

import (
	"strings"
	"testing"
)

// A target is its host and port, the default port when it names none, and
// no port when there is no default.
func TestParseHostPort(t *testing.T) {
	for _, test := range []struct {
		target, defaultPort string
		want                HostPort
		wantErr             string
	}{
		{target: "Example.com", defaultPort: "123", want: HostPort{Host: "example.com", Port: "123"}},
		{target: "example.com:9", defaultPort: "123", want: HostPort{Host: "example.com", Port: "9"}},
		{target: "[2001:db8::1]:9", defaultPort: "123", want: HostPort{Host: "2001:db8::1", Port: "9"}},
		{target: "[2001:db8::1]", defaultPort: "123", want: HostPort{Host: "2001:db8::1", Port: "123"}},
		{target: "2001:db8::1", defaultPort: "123", want: HostPort{Host: "2001:db8::1", Port: "123"}},
		{target: "example.com", want: HostPort{Host: "example.com"}},
		{target: "example.com:", want: HostPort{Host: "example.com"}},
		{target: "example.com:", defaultPort: "123", wantErr: `has the port ""`},
		{target: "example.com:0", wantErr: `has the port "0"`},
		{target: "example.com:09", wantErr: `has the port "09"`},
		{target: "example.com:65536", wantErr: `has the port "65536"`},
		{target: ":9", wantErr: "names no host; a test target is host"},
		{target: "[2001:db8::1:9", wantErr: "2001:db8::1"},
	} {
		got, err := ParseHostPort(test.target, test.target, test.defaultPort, "7", "a test target is host")
		if test.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Errorf("%q with the default port %q: error %v, want one with %q", test.target, test.defaultPort, err, test.wantErr)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Errorf("%q with the default port %q = %+v, %v; want %+v", test.target, test.defaultPort, got, err, test.want)
		}
	}
	if at := (HostPort{Host: "2001:db8::1", Port: "161"}); at.String() != "[2001:db8::1]:161" || at.Number() != 161 {
		t.Errorf("%+v is %q, port %d", at, at.String(), at.Number())
	}
}
