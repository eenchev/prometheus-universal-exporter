package discovery

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An observer is a source whose answer is endpoints, which discovery rules
// read (docs/DISCOVERY-RULES.md), in the exporter's static target file and
// in the allocator's input files alike. What it found travels as a source's
// answer does: each endpoint a target whose address is its key and whose
// one label, EndpointLabel, is its document. The label's name holds the
// document's format version, so an allocator that takes a snapshot of
// another version keeps what it holds.

// EndpointLabel carries an endpoint's document in an observer's answer.
var EndpointLabel = "__pue_endpoint_v" + strconv.Itoa(EndpointVersion)

// Observe asks d, an observer, once: its endpoints, as an answer
// (EndpointLabel). refresh is how often it is asked, timeout bounds the ask,
// and an answer of more than limit endpoints is a failure, as a panic is
// (failOnPanic). logger takes what is logged on the way.
func Observe(ctx context.Context, d *model.DiscoverySource, files *Files, refresh, timeout time.Duration, limit int, logger *slog.Logger) (answer []Target, err error) {
	defer failOnPanic(&err)
	if Rules == nil {
		return nil, RulesNotBuilt("an observer")
	}
	var endpoints []Endpoint
	if k := d.Kubernetes; k != nil {
		addressType := cmp.Or(k.AddressType, DefaultAddressType)
		if addressType == "any" {
			addressType = ""
		}
		endpoints, err = Rules.ListKubernetes(ctx, KubernetesQuery{
			Observer: d.Name, Role: cmp.Or(d.Role, "endpointslice"), Namespaces: k.Namespaces, AllNamespaces: k.AllNamespaces,
			LabelSelector: k.LabelSelector, IncludeNotReady: k.IncludeNotReady, AddressType: addressType,
			Timeout: timeout, Limit: limit, ServiceAccountDir: ServiceAccountDir.Get(),
			PageSize: KubernetesPageSize, MaxPageBytes: MaxAnswerBytes,
			Smaller: func(path string, size int) {
				logger.Debug("a page of a kubernetes observer's listing was larger than a discovery answer may be; the listing asked for smaller pages", "observer", d.Name, "path", path, "bytes", MaxAnswerBytes, "page_size", size)
			},
		})
		if err != nil {
			return nil, err
		}
	} else {
		// Its own targets, without the labels mapping an observer has none
		// of, are its endpoints.
		plain := *d
		plain.Labels = nil
		found, err := Refresh(ctx, &plain, files, refresh, timeout, limit, logger)
		if err != nil {
			return nil, err
		}
		endpoints = Rules.Endpoints(d.Name, Kind(d), found)
	}
	out := make([]Target, len(endpoints))
	for i := range endpoints {
		doc, _ := json.Marshal(&endpoints[i])
		out[i] = Target{Address: endpoints[i].Key, Labels: map[string]string{EndpointLabel: string(doc)}}
	}
	return out, nil
}

// EndpointsOf reads an observer's answer back into endpoints. ok is false
// when an endpoint is not of this build's format version, or not one at
// all.
func EndpointsOf(found []Target) ([]Endpoint, bool) {
	out := make([]Endpoint, 0, len(found))
	for _, d := range found {
		doc, has := d.Labels[EndpointLabel]
		if !has {
			return nil, false
		}
		var e Endpoint
		if json.Unmarshal([]byte(doc), &e) != nil || e.Key != d.Address {
			return nil, false
		}
		out = append(out, e)
	}
	return out, true
}
