package decode

import (
	"encoding/json"
	"testing"
)

// The events of a stream, whatever ends its lines, without its comments, the
// events of no data and the one the body ends inside.
func TestDecodeSSE(t *testing.T) {
	for body, want := range map[string]string{
		"": `[]`,
		"\ufeff: hello\n\nevent: add\r\nid: 7\r\ndata: {\"n\":1}\r\n\r\ndata: two\ndata:lines\n\nretry: 5\n\ndata: cut": `[{"data":"{\"n\":1}","event":"add","id":"7","json":{"n":1}},{"data":"two\nlines","event":"message","id":"7","json":null}]`,
		"event: x\rdata\r\r": `[{"data":"","event":"x","id":"","json":null}]`,
	} {
		events, err := decodeSSE([]byte(body), 0)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(events); string(got) != want {
			t.Errorf("%q\ngave %s\nwant %s", body, got, want)
		}
	}
	if _, err := decodeSSE([]byte("data: [1,2,3,4]\n\n"), 3); err == nil {
		t.Error("data past limits.max_document_nodes was read")
	}
}
