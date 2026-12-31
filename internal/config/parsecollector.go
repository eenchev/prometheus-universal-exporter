package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The Collectors page (exporter/debugpage.go) runs a collector written in a
// browser against a response, without putting it in force. The collector is
// read here the way the loader reads one of the collectors list. So the
// Collectors page and the configuration accept the same collectors, and a mistake
// is reported in the words, and at the line, that a load would use.
// Four things a load does are not done:
//
//   - ${NAME} references are never expanded, whatever --config.expand-env
//     says: the Collectors page's answer would show the exporter's environment;
//   - no file the collector names is opened, as in a load WithoutNamedFiles;
//   - the files of the request's credentials, such as an sshfile
//     collector's known_hosts_file, are not required: the collector's
//     request block is never made (model.Collector.RequestNotMade), and the
//     Collectors page refuses a key that names a file. With WithRequestMade, for
//     a request that is made, both are as in a load;
//   - the expression caches are not sized for it (expr.ReserveExpressions).
//     That is for the configuration in force to do: a Collectors page's collector
//     sizing them to its own few expressions would have the configuration's
//     compiled again and again.

// ParseOption changes how ParseCollector reads a collector.
type ParseOption func(*parseOptions)

type parseOptions struct {
	requestMade bool
	denied      []string
}

// WithDeniedTargets holds the collector to the denied_targets of the
// configuration in force, as a collector of it is held.
func WithDeniedTargets(denied []string) ParseOption {
	return func(o *parseOptions) { o.denied = denied }
}

// WithRequestMade reads a collector whose request block is made, as the
// Collectors page's playground does with web.ui.debug: dangerous when it fetches a
// target itself. The files its request needs are required, and a grpc
// collector's descriptor files are read, as in a load. ${NAME} references
// are still left as written.
func WithRequestMade() ParseOption {
	return func(o *parseOptions) { o.requestMade = true }
}

// ParseCollector reads document, one collector as it is written under
// collectors: (a mapping that starts with its name), and checks it as Load
// checks a collector of the configuration. refuse, when not nil, is given the
// collector as written, before it is checked, and may refuse it: the Collectors
// page refuses what it does not run. The returned configuration holds only
// the collector, with its defaults filled in, and the warnings a load would
// give for it.
func ParseCollector(document []byte, refuse func(*model.Collector) error, opts ...ParseOption) (*model.Config, error) {
	var options parseOptions
	for _, opt := range opts {
		opt(&options)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(document, &doc); err != nil {
		return nil, yamlError(model.YAMLSyntaxError(document, err))
	}
	if err := refuseNotScalarKeys.Get()(&doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind == yaml.ScalarNode && doc.Content[0].Tag == "!!null" {
		return nil, errors.New("the collector is empty; write one collector as it is written under collectors:, a mapping that starts with its name")
	}
	root := doc.Content[0]
	switch root.Kind {
	case yaml.SequenceNode:
		return nil, fmt.Errorf("line %d: write one collector as a mapping, without the dash that starts an entry of the collectors list", root.Line)
	case yaml.MappingNode:
		for _, entry := range model.MappingEntries(root) {
			if key := model.KeyName(entry.Key); key == collectorFileKey || key == defaultsKey || key == "collector_files" {
				return nil, fmt.Errorf("line %d: %q is a key of the configuration, not of a collector; write one collector as it is written under collectors:, a mapping that starts with its name", entry.Key.Line, key)
			}
		}
	}
	var x model.Collector
	dec := yaml.NewDecoder(bytes.NewReader(document))
	dec.KnownFields(true)
	if err := withValueProblems(dec.Decode(&x), &doc, &x); err != nil && !errors.Is(err, io.EOF) {
		return nil, yamlError(err)
	}
	if err := oneDocument(dec, document); err != nil {
		return nil, err
	}
	if refuse != nil {
		if err := refuse(&x); err != nil {
			return nil, err
		}
	}
	c := &model.Config{Collectors: []model.Collector{x}}
	collector := &c.Collectors[0]
	if err := checkCollectorName(collector); err != nil {
		return nil, err
	}
	// Its request block is never made, unless it is said to be, so what
	// only a request needs, the files of its credentials, is not asked of
	// it.
	collector.DescriptorFilesUnread = !options.requestMade
	collector.RequestNotMade = !options.requestMade
	fetch.MergeDeniedTargets(collector, options.denied)
	if err := validateCollector(c, collector); err != nil {
		return nil, err
	}
	return c, nil
}
