package decode

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// decodedCSV decodes a body with the csv decoder under the settings given.
func decodedCSV(t *testing.T, body string, cfg model.CSVConfig) (any, error) {
	t.Helper()
	c := model.Collector{Name: "lines", Decoder: model.DecoderConfig{Type: "csv"}, Response: model.ResponseConfig{CSV: cfg}}
	d, err := Decode(&fetch.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body), Headers: make(http.Header)}, &c)
	if err != nil {
		return nil, err
	}
	return csvDocument(d.Data), nil
}

// A carriage return alone ends a record, as a line feed does and a carriage
// return with a line feed after it: a body written with one after each line,
// which was read as a header and no rows, has its rows, with a header row
// and without one, whatever the delimiter, and with a carriage return at its
// end or without. A body may end some lines with it and others with a line
// feed, an empty line is no row whichever way it ends, and of two carriage
// returns before a line feed the first ends the row and the second belongs
// to the line feed. Inside a quoted field a carriage return is the field's
// text, as it was, and so is one in a field read under trim_space that
// starts with a quote after blanks. Under trim_space a carriage return ends
// the record before the blanks a field starts with are skipped, so it is
// never one of them: the field before it is empty, and a quoted field after
// it starts its own row.
func TestCSVCarriageReturnAloneEndsARecord(t *testing.T) {
	web := map[string]any{"host": "web01", "used": "72"}
	db := map[string]any{"host": "db1", "used": "5"}
	for _, tc := range []struct {
		name, body string
		cfg        model.CSVConfig
		want       []any
	}{
		{name: "after every line", body: "host,used\rweb01,72\rdb1,5\r", want: []any{web, db}},
		{name: "and none after the last", body: "host,used\rweb01,72\rdb1,5", want: []any{web, db}},
		{name: "without a header row", body: "web01,72\rdb1,5\r", cfg: model.CSVConfig{Header: new(false)},
			want: []any{[]any{"web01", "72"}, []any{"db1", "5"}}},
		{name: "with tabs", body: "host\tused\rweb01\t72\rdb1\t5\r", cfg: model.CSVConfig{Delimiter: "\t"}, want: []any{web, db}},
		{name: "with semicolons", body: "host;used\rweb01;72\rdb1;5\r", cfg: model.CSVConfig{Delimiter: ";"}, want: []any{web, db}},
		{name: "with a delimiter beyond ASCII", body: "host used\rweb01 72\rdb1 5\r", cfg: model.CSVConfig{Delimiter: " "}, want: []any{web, db}},
		{name: "beside line feeds and CRLF", body: "host,used\rweb01,72\r\ndb1,5\nmail,9\r",
			want: []any{web, db, map[string]any{"host": "mail", "used": "9"}}},
		{name: "an empty line is no row", body: "host,used\r\rweb01,72\r\n\r\rdb1,5\r\r", want: []any{web, db}},
		{name: "of two before a line feed the first ends the row", body: "host,used\r\r\nweb01,72\r\r\ndb1,5\r\r\n", want: []any{web, db}},
		{name: "inside a quoted field it is text", body: "host,used\r\"web\r01\",72\r\"db\r\n1\",5\r",
			want: []any{map[string]any{"host": "web\r01", "used": "72"}, map[string]any{"host": "db\n1", "used": "5"}}},
		{name: "and beside a doubled quote", body: "host,used\r\"a \"\"b\"\"\rc\",72\r",
			want: []any{map[string]any{"host": "a \"b\"\rc", "used": "72"}}},
		{name: "a quote inside a field opens nothing", body: "host,used\r5\" disk,72\rdb1,5\r",
			want: []any{map[string]any{"host": `5" disk`, "used": "72"}, db}},
		{name: "under trim_space", body: "host , used\r web01 , 72 \rdb1,5\r", cfg: model.CSVConfig{TrimSpace: true}, want: []any{web, db}},
		{name: "under trim_space, around quoted fields", body: "host,used\r  \"web01\"  , \"72\" \r\"db1\"\t,5\r", cfg: model.CSVConfig{TrimSpace: true}, want: []any{web, db}},
		{name: "under trim_space, inside a quoted field after blanks", body: "host,used\r  \"web\r01\" ,72\r", cfg: model.CSVConfig{TrimSpace: true},
			want: []any{map[string]any{"host": "web\r01", "used": "72"}}},
		{name: "under trim_space it is no blank before a quoted field", body: "host,used\rweb01,\r\"db1\",5\r", cfg: model.CSVConfig{TrimSpace: true},
			want: []any{map[string]any{"host": "web01", "used": ""}, db}},
		{name: "under trim_space, with tabs", body: "host\tused\r web01\t\r  \"db\t1\" \t5\r", cfg: model.CSVConfig{Delimiter: "\t", TrimSpace: true},
			want: []any{map[string]any{"host": "web01", "used": ""}, map[string]any{"host": "db\t1", "used": "5"}}},
		{name: "under trim_space, with spaces", body: "host  used\rweb01   72\r\"db 1\"  5\r", cfg: model.CSVConfig{Delimiter: " ", TrimSpace: true},
			want: []any{web, map[string]any{"host": "db 1", "used": "5"}}},
		{name: "without trim_space the blanks are kept", body: "host,used\r web01 , 72\r", want: []any{map[string]any{"host": " web01 ", "used": " 72"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodedCSV(t, tc.body, tc.cfg)
			if err != nil || !reflect.DeepEqual(got, any(tc.want)) {
				t.Errorf("%q decoded into %v, %v; want %v", tc.body, got, err, tc.want)
			}
		})
	}
}

// The lines an error names are the lines such a body has: a line that ends
// with a carriage return alone is counted like one that ends with a line
// feed, in what the reader refuses and in the row with a value past the
// header's last column, under trim_space too. A carriage return inside a
// quoted field is no line of its own, where a line feed there is one.
func TestCSVErrorsCountTheLinesACarriageReturnEnds(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		cfg        model.CSVConfig
		want       string
	}{
		{name: "a stray quote", body: "host,used\rweb01,72\r\"db\"1,5\r",
			want: `CSV decode: parse error on line 3, column 4: extraneous or missing " in quoted-field`},
		{name: "a quoted field left open", body: "host,used\rweb01,72\rdb1,\"5\r",
			want: `CSV decode: parse error on line 3, column 8: extraneous or missing " in quoted-field`},
		{name: "a stray quote beside a bare one", body: "host,used\r5\" disk,72\r\"db\"1,5\r",
			want: `CSV decode: parse error on line 3, column 4: extraneous or missing " in quoted-field`},
		{name: "blanks after a closing quote, without trim_space", body: "host;used\r\"web01\" ;72\r", cfg: model.CSVConfig{Delimiter: ";"},
			want: `CSV decode: parse error on line 2, column 7: extraneous or missing " in quoted-field`},
		{name: "a stray quote after blanks taken out", body: "host\tused\r \"web01\" \t72\r  \"db\"1\t5\r", cfg: model.CSVConfig{Delimiter: "\t", TrimSpace: true},
			want: `CSV decode: parse error on line 3, column 6: extraneous or missing " in quoted-field`},
		{name: "a value past the header's last column", body: "host,used\rweb01,72\rdb, 1,5\rmail,9\r",
			want: "CSV line 3 has a value in column 3, which the header does not name"},
		{name: "past it under trim_space, after a quoted field", body: "host,used\r \"web01\" ,72\r\n\"db\" , 1 ,5\r", cfg: model.CSVConfig{TrimSpace: true},
			want: "CSV line 3 has a value in column 3, which the header does not name"},
		{name: "after a carriage return inside a quoted field", body: "host,used\r\"web\r01\",72\rdb,1,5\r",
			want: "CSV line 3 has a value in column 3, which the header does not name"},
		{name: "after a line feed inside a quoted field", body: "host,used\r\"web\n01\",72\rdb,1,5\r",
			want: "CSV line 4 has a value in column 3, which the header does not name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodedCSV(t, tc.body, tc.cfg); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Errorf("%q failed with %v, want %q", tc.body, err, tc.want)
			}
		})
	}
}
