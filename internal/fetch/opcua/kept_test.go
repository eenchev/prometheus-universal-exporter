package opcua

import (
	"crypto/x509"
	"os"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// With keep_connection scrapes share a session, anonymous or on a secured
// channel with a login, whose endpoint is asked for only when a connection
// is made. A replaced certificate makes another, and each is closed.
func TestAKeptOPCUASession(t *testing.T) {
	target := func(addr string) string { return addr }
	plain := machine(t, nil)
	c := opcuaCollector(t, OPCUAConfig{Nodes: millNodes}, func(r *model.RequestConfig) { r.KeepConnection = true })
	fetchtest.CheckKept(t, fetchtest.Kept{Collector: c, Server: plain.Addr, Target: target})
	fetchtest.CheckKeptFields(t, *c)

	secured := machine(t, func(s *opcuawire.StandIn) {
		s.Secure, s.NoAnonymous, s.User, s.Password = true, true, "monitor", "s3cret"
	})
	dir := t.TempDir()
	key, cert, err := opcuawire.SelfSigned("urn:exporter:test")
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := writePEM(t, dir, "client.crt", "CERTIFICATE", cert)
	c = opcuaCollector(t, OPCUAConfig{SecurityPolicy: "Basic256Sha256", Nodes: millNodes}, func(r *model.RequestConfig) {
		r.KeepConnection = true
		r.TLS = model.TLSConfig{CertFile: certFile, KeyFile: writePEM(t, dir, "client.key", "PRIVATE KEY", keyDER), CAFile: writePEM(t, dir, "server.crt", "CERTIFICATE", secured.Certificate)}
		r.Username, r.PasswordFile = "monitor", testutil.WriteFile(t, "password", "s3cret")
	})
	kept := fetchtest.Kept{Collector: c, Server: secured.Addr, Target: target, Many: 2, Ended: 1}
	fetchtest.CheckKept(t, kept)
	sessions, closed := secured.Sessions(), secured.Closed()
	fetchtest.CheckKeptLogin(t, kept, func() {
		// The same certificate in a file put in its place.
		if err := os.Rename(writePEM(t, dir, "renewed.crt", "CERTIFICATE", cert), certFile); err != nil {
			t.Fatal(err)
		}
	})
	fetch.CloseConnections()
	testutil.WaitFor(t, "both sessions to be closed", func() bool { return secured.Closed() == closed+2 })
	if got := secured.Sessions() - sessions; got != 2 {
		t.Errorf("four scrapes with two certificates made %d sessions, want 2", got)
	}
}

// An idle session is kept from timing out, and a channel whose lifetime is
// nearly over is replaced.
func TestAKeptOPCUASessionIsKeptAlive(t *testing.T) {
	for name, tc := range map[string]struct {
		configure func(*opcuawire.StandIn)
		made      uint64
	}{
		"a session's timeout":  {func(s *opcuawire.StandIn) { s.SessionTimeout = 400 * time.Millisecond }, 1},
		"a channel's lifetime": {func(s *opcuawire.StandIn) { s.ChannelLifetime = 400 * time.Millisecond }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := machine(t, tc.configure)
			c := opcuaCollector(t, OPCUAConfig{Nodes: millNodes}, func(r *model.RequestConfig) { r.KeepConnection = true })
			c.Name = name
			for range 2 {
				if _, err := scrape(t, c, s.Addr); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
			}
			if _, made := fetch.CollectorConnections(fetch.RequestTypeOPCUA, c.Name); made != tc.made {
				t.Errorf("two scrapes a second apart made %d connections, want %d", made, tc.made)
			}
		})
	}
}
