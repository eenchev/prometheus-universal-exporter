// Package jolokiatest is a stand-in Jolokia agent for the jmx request
// type's tests: it answers a bulk POST of version and read requests, a read
// of an ObjectName or of a pattern of them, from the MBeans a test sets, as
// Jolokia's JVM agent does, with basic authentication when a test sets an
// account.
package jolokiatest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
)

// Agent is a stand-in Jolokia agent. A test sets its fields before it is
// asked, or within Edit.
type Agent struct {
	mu sync.Mutex
	// URL is its base URL, http://127.0.0.1:port; it answers on /jolokia/.
	URL string
	// MBeans are its MBeans' attributes, by name, the properties in the
	// order they were registered in.
	MBeans map[string]map[string]any
	// Username and Password, when set, are the account basic
	// authentication asks for.
	Username, Password string
	// Refuse answers a read of the MBean or pattern with that status,
	// such as 403 for one the agent's policy denies.
	Refuse map[string]int
	// Answer replaces the whole answer when set, as a server that is not
	// Jolokia's answers.
	Answer string

	asked [][]map[string]any
}

// Start starts an agent with no MBeans, closed when the test ends.
func Start(t *testing.T) *Agent {
	t.Helper()
	a := &Agent{MBeans: map[string]map[string]any{}, Refuse: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(server.Close)
	a.URL = server.URL
	return a
}

// Edit changes the agent under its lock.
func (a *Agent) Edit(edit func(*Agent)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	edit(a)
}

// Asked is the bulk requests asked so far, each its list of requests.
func (a *Agent) Asked() [][]map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([][]map[string]any{}, a.asked...)
}

func (a *Agent) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.URL.Path != "/jolokia/" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if a.Username != "" {
		if user, password, ok := r.BasicAuth(); !ok || user != a.Username || password != a.Password {
			w.Header().Set("WWW-Authenticate", `Basic realm="jolokia"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if a.Answer != "" {
		_, _ = w.Write([]byte(a.Answer))
		return
	}
	var requests []map[string]any
	if err := json.NewDecoder(r.Body).Decode(&requests); err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 400, "error_type": "java.lang.IllegalArgumentException", "error": "Invalid JSON request"})
		return
	}
	a.asked = append(a.asked, requests)
	answers := make([]map[string]any, 0, len(requests))
	for _, request := range requests {
		answers = append(answers, a.answer(request))
	}
	_ = json.NewEncoder(w).Encode(answers)
}

func (a *Agent) answer(request map[string]any) map[string]any {
	out := map[string]any{"request": request, "timestamp": 1700000000, "status": 200}
	switch request["type"] {
	case "version":
		out["value"] = map[string]any{"agent": "2.1.2", "protocol": "8.0", "config": map[string]any{"agentId": "test"}, "info": map[string]any{"product": "test", "vendor": "test"}}
		return out
	case "read":
	default:
		return map[string]any{"request": request, "status": 400, "error_type": "java.lang.IllegalArgumentException", "error": "unknown type"}
	}
	name, _ := request["mbean"].(string)
	if status := a.Refuse[name]; status != 0 {
		return map[string]any{"request": request, "status": status, "error_type": "java.lang.SecurityException", "error": "java.lang.SecurityException : Reading attribute is forbidden for MBean " + name}
	}
	var only []string
	if list, ok := request["attribute"].([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok {
				only = append(only, s)
			}
		}
	}
	// An attribute the MBean does not have is its error's text, as
	// ignoreErrors has Jolokia answer one.
	pick := func(attributes map[string]any) map[string]any {
		if only == nil {
			return attributes
		}
		picked := map[string]any{}
		for _, attribute := range only {
			if v, ok := attributes[attribute]; ok {
				picked[attribute] = v
			} else {
				picked[attribute] = "ERROR: No such attribute: " + attribute + " (class javax.management.AttributeNotFoundException)"
			}
		}
		return picked
	}
	if !strings.ContainsAny(strings.NewReplacer(`\*`, "", `\?`, "").Replace(name), "*?") {
		attributes, ok := a.MBeans[name]
		if !ok {
			return map[string]any{"request": request, "status": 404, "error_type": "javax.management.InstanceNotFoundException", "error": "javax.management.InstanceNotFoundException : " + name}
		}
		out["value"] = pick(attributes)
		return out
	}
	matched := map[string]any{}
	for mbean, attributes := range a.MBeans {
		if matches(name, mbean) {
			matched[mbean] = pick(attributes)
		}
	}
	if len(matched) == 0 {
		return map[string]any{"request": request, "status": 404, "error_type": "javax.management.InstanceNotFoundException", "error": "javax.management.InstanceNotFoundException : No MBean with pattern " + name + " found for reading attributes"}
	}
	// Jolokia cuts the map of the MBeans, as any other, past
	// maxCollectionSize, and says nothing of it: one more than it is left.
	config, _ := request["config"].(map[string]any)
	if most, _ := config["maxCollectionSize"].(float64); most > 0 {
		for mbean := range matched {
			if len(matched) <= int(most)+1 {
				break
			}
			delete(matched, mbean)
		}
	}
	out["value"] = matched
	return out
}

// matches says whether name is one of pattern's: its domain matched by the
// pattern's, * and ? as in a glob, and its properties those of the
// pattern's list, each value a glob too, the list's last * standing for
// any more.
func matches(pattern, name string) bool {
	patternDomain, patternList, _ := strings.Cut(pattern, ":")
	domain, list, _ := strings.Cut(name, ":")
	if ok, _ := path.Match(patternDomain, domain); !ok {
		return false
	}
	properties := map[string]string{}
	for p := range strings.SplitSeq(list, ",") {
		k, v, _ := strings.Cut(p, "=")
		properties[k] = v
	}
	more := false
	wanted := 0
	for p := range strings.SplitSeq(patternList, ",") {
		if p == "*" {
			more = true
			continue
		}
		k, v, _ := strings.Cut(p, "=")
		got, ok := properties[k]
		if !ok {
			return false
		}
		if ok, _ := path.Match(v, got); !ok {
			return false
		}
		wanted++
	}
	return more || wanted == len(properties)
}
