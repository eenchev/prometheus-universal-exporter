//go:build (linux || darwin) && (!select_request_types || (request_type_http && request_type_sshexec))

package exporter

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/sshtest"
	"golang.org/x/crypto/ssh"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		dir := t.TempDir()
		keyFile, key := sshtest.WriteClientKey(t, dir, "id_ed25519", "")
		host := sshtest.Start(t, sshtest.Options{AuthorizedKeys: []ssh.PublicKey{key}, Exec: func(_ context.Context, _ string, stdout, _ io.Writer) int {
			_, _ = io.WriteString(stdout, "v=4\n")
			return 0
		}})
		known := filepath.Join(dir, "known_hosts")
		return []*budgetKind{{
			name: "sshexec", few: 2, held: newHeldAnswers(), byRelay: true,
			request: "type: sshexec\n      command: [show]\n      username: metrics\n      private_key_file: " + keyFile + "\n      known_hosts_file: " + known + "\n      denied_targets: [192.0.2.REV]",
			metric:  `expression: 'v=(\d+)'`, series: "sshexec_value 4", server: host.Addr,
			reached: func(addrs []string) {
				var lines strings.Builder
				for _, addr := range addrs {
					lines.WriteString((&sshtest.Server{Addr: addr, HostKeys: host.HostKeys}).KnownHostsLine())
				}
				if err := os.WriteFile(known, []byte(lines.String()), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		}}
	})
}
