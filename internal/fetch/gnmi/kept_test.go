package gnmi

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// With keep_connection Gets share a gRPC connection, over TLS too, and a
// changed password is sent from the next Get on.
func TestAKeptGNMIConnection(t *testing.T) {
	for _, secure := range []bool{false, true} {
		d := startDevice(t, secure, answered(notificationOf(1, nil, updateOf(path(t, "/a"), varintField(3, 1)))))
		common := model.RequestConfig{Username: "monitor", PasswordFile: testutil.WriteFile(t, "password", "s3cret"), KeepConnection: true}
		if secure {
			common.TLS.CAFile = d.caFile
		} else {
			common.AllowPlaintext = true
		}
		c := collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, common)
		kept := fetchtest.Kept{Collector: c, Server: d.addr, Target: func(addr string) string { return addr }}
		fetchtest.CheckKept(t, kept)
		fetchtest.CheckKeptLogin(t, kept, func() {
			if err := os.WriteFile(common.PasswordFile, []byte("another"), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		if _, md := d.last(t); len(md.Get("password")) != 1 || md.Get("password")[0] != "another" {
			t.Errorf("the password sent after it changed is %q", md.Get("password"))
		}
		fetchtest.CheckKeptFields(t, *c)
	}
}

// A Get the device refuses is asked once, and leaves the connection good:
// it says nothing against it.
func TestARefusedGetKeepsTheGNMIConnection(t *testing.T) {
	t.Cleanup(fetch.CloseConnections)
	var asked atomic.Int64
	d := startDevice(t, false, func([]byte) ([]byte, error) {
		if asked.Add(1) == 2 {
			return nil, status.Error(codes.NotFound, "no such path")
		}
		return response(notificationOf(1, nil, updateOf(path(t, "/a"), varintField(3, 1)))), nil
	})
	c := collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{KeepConnection: true})
	for i, fails := range []bool{false, true, false} {
		if _, _, err := scrape(t, c, d.addr); (err != nil) != fails {
			t.Errorf("scrape %d: %v", i, err)
		}
	}
	if _, made := fetch.CollectorConnections(fetch.RequestTypeGNMI, c.Name); made != 1 || asked.Load() != 3 {
		t.Errorf("three scrapes made %d connections and %d Gets, want 1 and 3", made, asked.Load())
	}
}

// states is a client that goes through its states one by one, and stays in
// the last until ctx ends.
type states []connectivity.State

func (s *states) GetState() connectivity.State { return (*s)[0] }

func (s *states) WaitForStateChange(ctx context.Context, from connectivity.State) bool {
	if (*s)[0] == from && len(*s) == 1 {
		<-ctx.Done()
		return false
	}
	if (*s)[0] == from {
		*s = (*s)[1:]
	}
	return true
}

// A connection whose client still says it is connecting when the first scrape
// on it is over, as grpc-go's can, is kept: it was ended as one the device
// had closed. One that is ready no more, or never was, is gone.
func TestAConnectionThatIsNotSaidReadyYetIsKept(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		states states
		gone   bool
	}{
		"ready":                    {states: states{connectivity.Ready}},
		"ready in a moment":        {states: states{connectivity.Connecting, connectivity.Ready}},
		"taken before it is ready": {states: states{connectivity.Connecting}},
		"closed":                   {states: states{connectivity.Ready, connectivity.Idle}, gone: true},
		"closed before the watch":  {states: states{connectivity.Idle}, gone: true},
		"failed":                   {states: states{connectivity.Connecting, connectivity.TransientFailure}, gone: true},
	} {
		if err := watch(ended, &tc.states); (err != nil) != tc.gone {
			t.Errorf("%s: %v, want it gone: %v", name, err, tc.gone)
		}
	}
}
