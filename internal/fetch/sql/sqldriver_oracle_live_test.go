//go:build sql_driver_oracle

package sql

import (
	"os"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

func init() {
	liveDatabases = append(liveDatabases, liveSQL{
		driver: fetch.SQLDriverOracle, prefix: "PUE_TEST_ORACLE", serviceName: os.Getenv("PUE_TEST_ORACLE_SERVICE"),
		types: `SELECT 1 AS "i", 1.5d AS "f", 2.25 AS "d", SYSTIMESTAMP AS "t", 'x' AS "s", CAST(NULL AS VARCHAR2(1)) AS "n" FROM dual`,
		want:  map[string]any{"i": 1, "f": 1.5, "d": 2.25, "s": "x"},
		// No sleep an account may run without a grant: rows that take
		// longer than the scrape has to count.
		sleep: "SELECT COUNT(*) AS n FROM (SELECT 1 FROM dual CONNECT BY LEVEL <= 100000) a, (SELECT 1 FROM dual CONNECT BY LEVEL <= 100000) b",
	})
}
