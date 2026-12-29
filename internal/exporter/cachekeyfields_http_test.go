//go:build !select_request_types || request_type_http

package exporter

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// setSomething gives v, a field of a request, a value it is not left out
// with: each number, text and flag in it set, lists and maps of one.
func setSomething(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("7")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Float64:
		v.SetFloat(7)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		setSomething(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		setSomething(t, v.Index(0))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		setSomething(t, key)
		setSomething(t, value)
		v.SetMapIndex(key, value)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Field(i).CanSet() && v.Type().Field(i).Tag.Get("yaml") != "-" {
				setSomething(t, v.Field(i))
			}
		}
	default:
		t.Fatalf("a field of kind %s: teach setSomething to set it", v.Kind())
	}
}

// Every key of a static target's request that changes what is asked, or as
// whom, is part of the key its result is cached, shared and backed off under.
// One added without it would be answered with another account's result.
func TestEveryRequestKeyOfAStaticTargetIsInItsCacheKey(t *testing.T) {
	c := &model.Collector{Name: "c"}
	key := func(r model.TargetRequestConfig) string {
		target := &model.StaticTarget{Name: "t", Collector: "c", Target: "http://h", Request: r}
		headers, err := fetch.TargetHeaders(target)
		if err != nil {
			t.Fatal(err)
		}
		return probeCacheKeyWith("fingerprint", c, target.Target, targetCacheQuery(target), headers, targetOwnRequest(target)...)
	}
	// Those that change when and over which connection the same is asked, and
	// Order, which only errors read.
	unkeyed := []string{"Connections", "RateLimit", "Order"}
	// What a key has to be written with to count.
	set := map[string]string{"Path": "PathSet", "Body": "BodySet"}
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain := key(model.TargetRequestConfig{})
	fields := reflect.TypeFor[model.TargetRequestConfig]()
	for i := range fields.NumField() {
		name := fields.Field(i).Name
		if slices.Contains(unkeyed, name) || name == "PathSet" || name == "BodySet" {
			continue
		}
		var r model.TargetRequestConfig
		v := reflect.ValueOf(&r).Elem()
		if name == "BearerTokenFile" {
			r.BearerTokenFile = token
		} else {
			setSomething(t, v.Field(i))
		}
		if name == "BasicAuth" {
			*r.BasicAuth = model.BasicAuth{Username: "u", Password: "p"}
		}
		if flag := set[name]; flag != "" {
			v.FieldByName(flag).SetBool(true)
		}
		if key(r) == plain {
			t.Errorf("request.%s of a static target is not in its cache key: a target with it is answered with the result of one without", name)
		}
	}
}

// Every override a probe can set is part of its key; the others are a static
// target's or a request type's own, which no probe parameter sets.
func TestEveryOverrideOfAProbeIsInItsCacheKey(t *testing.T) {
	notAProbes := []string{
		"Targets", "Metadata", "Retry", "AcceptStatus", "AcceptCodes", "Username", "BindDN", "PrivateKeyFile", "PassphraseFile", "PasswordFile", "TLS",
		"CommunityFile", "AuthPasswordFile", "PrivPasswordFile", "ResendInterval", "Resends", "Connections", "FormPost", "Login", "RateLimit",
		"Authorization", "TypeHeaders", "StaticTarget", "ReadOnly",
	}
	plain := probeKeyQuery("c", "t", fetch.RequestOverrides{}).Encode()
	fields := reflect.TypeFor[fetch.RequestOverrides]()
	for i := range fields.NumField() {
		field := fields.Field(i)
		if !field.IsExported() || slices.Contains(notAProbes, field.Name) {
			continue
		}
		var o fetch.RequestOverrides
		v := reflect.ValueOf(&o).Elem()
		setSomething(t, v.Field(i))
		o.PathSet = o.PathSet || field.Name == "Path"
		if probeKeyQuery("c", "t", o).Encode() == plain {
			t.Errorf("the override %s is not in a probe's cache key", field.Name)
		}
	}
}
