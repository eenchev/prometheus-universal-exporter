package fetch

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// ownKeyValue is a value of a key read into a field of Go type goType, as
// the catalogue names it, that is set, and one that is the key left out.
func ownKeyValue(goType string) (set, unset string) {
	switch goType {
	case "string":
		return "x", `""`
	case "bool":
		return "true", "false"
	case "int", "model.ByteSize":
		return "3", "0"
	case "model.Duration", "*model.Duration":
		return "5s", "~"
	case "*int":
		return "3", "~"
	case "map[string]string":
		return "{a: b}", "~"
	case "[]string":
		return "[x]", "~"
	case "[]int":
		return "[3]", "~"
	}
	if strings.HasPrefix(goType, "*") {
		// A block, such as sql's connections or http's pagination.
		return "{}", "~"
	}
	// A list of the type's own entries, such as redis's commands.
	return "[{}]", "~"
}

// A request block that sets a key of another request type's own is
// refused as setting a key of another type, whether the build has that
// type, whose struct the key is read into, or left it out, the key being
// known from the catalogue (requestkeys.json): the message is the one of a
// key of the common part the type does not take. The key written as left
// out is not refused.
func TestAKeyOfAnotherTypesOwnIsRefusedWhetherTheBuildHasTheTypeOrNot(t *testing.T) {
	built := BuiltRequestTypes()
	if len(built) == 0 {
		t.Skip("the build has no request type")
	}
	checked := 0
	for _, entry := range RequestKeyCatalogue() {
		// Under a type that has no key of the name itself, as several
		// types may.
		at := slices.IndexFunc(built, func(name string) bool {
			return name != entry.Type && !slices.Contains(RequestTypes[name].OwnKeys(), entry.Key)
		})
		if at < 0 {
			continue
		}
		owner := built[at]
		set, unset := ownKeyValue(entry.GoType)
		for value, refused := range map[string]bool{set: true, unset: false} {
			var c model.Collector
			if err := yaml.Unmarshal(fmt.Appendf(nil, "name: c\nrequest:\n  type: %s\n  %s: %s\n", owner, entry.Key, value), &c); err != nil {
				t.Fatalf("%s: %s: %v", entry.Key, value, err)
			}
			err := ValidateRequest(&c)
			want := fmt.Sprintf(`collector "c" sets request.%s, which does not apply to request.type %q`, entry.Key, owner)
			if got := err != nil && err.Error() == want; got != refused {
				t.Errorf("%s of %s written %s under %s: %v, want refused %t", entry.Key, entry.Type, value, owner, err, refused)
			}
		}
		checked++
	}
	if checked == 0 && len(UnbuiltRequestKeys()) > 0 {
		t.Fatal("no key was checked")
	}
}

// A key of no request type's own, and of no common part, is refused as
// the decoder refuses an unknown key, and a value of the wrong kind for a
// key of a type the build left out as for one it has, a type of the
// request type's own named as that build names it.
func TestARequestBlockRefusesAnUnknownKeyAndAWrongKind(t *testing.T) {
	var c model.Collector
	err := yaml.Unmarshal([]byte("name: c\nrequest:\n  type: http\n  sned: x\n"), &c)
	if err == nil || !strings.Contains(err.Error(), "line 4: field sned not found in type model.RequestConfig") {
		t.Errorf("an unknown key: %v", err)
	}
	for _, entry := range RequestKeyCatalogue() {
		var document, want string
		switch {
		case entry.GoType == "string":
			document, want = "[x]", "line 4: cannot unmarshal !!seq into string"
		case strings.HasPrefix(entry.GoType, "[]"+entry.Type+"."):
			// An entry of a list of the type's own, of its package, such
			// as redis's commands, named as a build with the type names
			// it. http's then is of model's, which every build names.
			document, want = "[x]", "line 4: cannot unmarshal !!str `x` into "+strings.TrimPrefix(entry.GoType, "[]")
		case strings.HasPrefix(entry.GoType, "[]"):
			document, want = "[[x]]", "line 4: cannot unmarshal !!seq into "
		default:
			continue
		}
		err := yaml.Unmarshal(fmt.Appendf(nil, "name: c\nrequest:\n  type: %s\n  %s: %s\n", entry.Type, entry.Key, document), &c)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s of %s written %s: %v, want %q", entry.Key, entry.Type, document, err, want)
		}
	}
}

// No own key of a type is the common part's too, and types that have an own
// key by one name have it of one Go type, since they share its field of the
// request block (RegisterRequestType). The catalogue names the keys of every
// built type's struct as the struct has them.
func TestAnOwnKeyIsNoCommonKeyAndOfOneGoType(t *testing.T) {
	common := map[string]bool{}
	for _, field := range yamlKeysOf(reflect.TypeFor[model.RequestConfig]()) {
		common[field.key] = true
	}
	goTypes, catalogued := map[string]string{}, map[string]bool{}
	for _, entry := range RequestKeyCatalogue() {
		if common[entry.Key] {
			t.Errorf("request.%s of %s is the common part's too", entry.Key, entry.Type)
		}
		if was, ok := goTypes[entry.Key]; ok && was != entry.GoType {
			t.Errorf("request.%s is of %s and of %s", entry.Key, was, entry.GoType)
		}
		goTypes[entry.Key] = entry.GoType
		catalogued[entry.Type+"."+entry.Key] = true
	}
	for _, rt := range OwnKeyTypes() {
		for _, key := range rt.OwnKeys() {
			if !catalogued[rt.Name+"."+key] {
				t.Errorf("request.%s of %s is not in the catalogue", key, rt.Name)
			}
		}
	}
}
