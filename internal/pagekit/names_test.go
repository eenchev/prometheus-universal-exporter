package pagekit

import (
	"slices"
	"strings"
	"testing"
)

func TestNamePartsEndWhereALineMayBreak(t *testing.T) {
	for in, want := range map[string][]string{
		"":               {""},
		"node":           {"node"},
		"404: NOT_FOUND": {"404: NOT_FOUND"},
		"logging.googleapis.com/user/checkout_errors":           {"logging.googleapis.com/", "user/", "checkout_", "errors"},
		"http://127.0.0.1:8190/shop":                            {"http://127.0.0.1:8190/", "shop"},
		"pubsub.googleapis.com/subscription/":                   {"pubsub.googleapis.com/", "subscription/"},
		"reading kubernetes.io/container/: \"a/\" é/ü answered": {"reading kubernetes.io/", "container/", ": \"a/\" é/", "ü answered"},
	} {
		got := NameParts(in)
		if !slices.Equal(got, want) || strings.Join(got, "") != in {
			t.Errorf("NameParts(%q) = %q, want %q", in, got, want)
		}
	}
}
