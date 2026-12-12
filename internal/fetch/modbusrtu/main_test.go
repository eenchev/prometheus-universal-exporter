package modbusrtu

import (
	"os"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
)

// TestMain runs the tests as internal/fetch's run (fetchtest.Main).
func TestMain(m *testing.M) {
	os.Exit(fetchtest.Main(m))
}
