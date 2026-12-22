package fetch

import (
	"encoding/json"
	"maps"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// ValueDocument is the document of a request type that reads named values
// one by one, a modbus collector's reads, a bacnet one's points or an opcua
// one's nodes. A value the device refuses is null under its name and one of
// the document's errors, and the others are kept, so that one faulty sensor
// does not cost a scrape the rest.
type ValueDocument struct {
	values map[string]any
	errors []string
	first  error
	good   int
}

// Set puts value under name.
func (d *ValueDocument) Set(name string, value any) {
	d.put(name, value)
	d.good++
}

// Fail leaves name null and lists err, which names it, among the errors.
func (d *ValueDocument) Fail(name string, err error) {
	d.Null(name)
	d.List(err)
}

// Null leaves name null, as List says why.
func (d *ValueDocument) Null(name string) { d.put(name, nil) }

// List lists err, the failure of values left Null, among the errors.
func (d *ValueDocument) List(err error) {
	d.errors = append(d.errors, err.Error())
	if d.first == nil {
		d.first = err
	}
}

func (d *ValueDocument) put(name string, value any) {
	if d.values == nil {
		d.values = map[string]any{}
	}
	d.values[name] = value
}

// JSON is the document, or the first failure when no value was read: a
// scrape that got nothing fails.
func (d *ValueDocument) JSON() ([]byte, error) {
	if d.good == 0 && d.first != nil {
		return nil, d.first
	}
	doc := map[string]any{}
	maps.Copy(doc, d.values)
	doc[model.DocumentErrors] = append([]string{}, d.errors...)
	return json.Marshal(doc)
}
