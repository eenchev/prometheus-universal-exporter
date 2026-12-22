//go:build sql_driver_clickhouse

package sql

import (
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/chcol"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The values clickhouse-go gives in forms of its own read as every other
// driver's: an integer of 128 bits or more, a LowCardinality(Nullable(...))
// value, and a Dynamic or a Variant. An array is refused, an Array(UInt8)
// too, which the driver gives as bytes.
func TestClickHouseValuesOfItsOwnFormsAreRead(t *testing.T) {
	huge, _ := new(big.Int).SetString("123456789012345678901234567890", 10)
	text, number, day := "abc", uint8(3), time.Unix(86400, 0)
	for _, tc := range []struct {
		value  any
		dbType string
		want   any
	}{
		{*big.NewInt(-5), "Int128", -5},
		{*huge, "UInt256", huge},
		{huge, "Nullable(UInt256)", huge},
		{(*big.Int)(nil), "Nullable(Int128)", nil},
		{&text, "LowCardinality(Nullable(String))", "abc"},
		{(*string)(nil), "LowCardinality(Nullable(String))", nil},
		{&number, "LowCardinality(Nullable(UInt8))", 3},
		{&day, "LowCardinality(Nullable(DateTime))", 86400.0},
		{(*time.Time)(nil), "LowCardinality(Nullable(DateTime))", nil},
		{float32(0.1), "Float32", 0.1},
		{chcol.NewDynamic(int64(7)), "Dynamic", 7},
		{chcol.NewVariant("x"), "Variant(Int8, String)", "x"},
		{chcol.NewDynamic(nil), "Dynamic", nil},
	} {
		value, present, err := readDriverValue(fetch.SQLDriverClickHouse, tc.value, tc.dbType)
		if err != nil || present != (tc.want != nil) || !reflect.DeepEqual(value, tc.want) {
			t.Errorf("%#v %s: %#v %v %v, want %#v", tc.value, tc.dbType, value, present, err, tc.want)
		}
	}
	for _, v := range []any{[]uint8{1, 2}, []uint16{1, 2}} {
		if _, _, err := readDriverValue(fetch.SQLDriverClickHouse, v, "Array(UInt8)"); err == nil || !strings.Contains(err.Error(), "convert it in the statement to a number or text") {
			t.Errorf("%#v: %v", v, err)
		}
	}
}
