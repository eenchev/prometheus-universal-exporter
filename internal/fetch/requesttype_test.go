//go:build !select_request_types

package fetch

import (
	"reflect"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Every request key must belong to at least one type. A field added to
// RequestConfig without deciding which types accept it would be rejected for
// all of them; this makes that decision impossible to forget. The keys of an
// opt-in type the build left out are claimed by it all the same
// (optInRequestKeys, optInTargetKeys).
func TestEveryRequestKeyBelongsToAType(t *testing.T) {
	claimed := map[string]bool{"type": true}
	targetClaimed := map[string]bool{}
	for _, keys := range optInRequestKeys {
		for _, key := range keys {
			claimed[key] = true
		}
	}
	for _, keys := range optInTargetKeys {
		for _, key := range keys {
			targetClaimed[key] = true
		}
	}
	for _, rt := range RequestTypes {
		for _, key := range rt.Fields {
			claimed[key] = true
		}
		for _, key := range rt.TargetFields {
			targetClaimed[key] = true
		}
		if rt.Requester == nil {
			t.Errorf("request type %q has no Requester", rt.Name)
		}
	}
	for _, key := range yamlKeys(reflect.TypeFor[model.RequestConfig]()) {
		if !claimed[key] {
			t.Errorf("request.%s is accepted by no request type", key)
		}
	}
	for _, key := range yamlKeys(reflect.TypeFor[model.TargetRequestConfig]()) {
		if !targetClaimed[key] {
			t.Errorf("a static target's request.%s is accepted by no request type", key)
		}
	}
}

func yamlKeys(t reflect.Type) []string {
	var keys []string
	for field := range t.Fields() {
		key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if key != "" && key != "-" {
			keys = append(keys, key)
		}
	}
	return keys
}
