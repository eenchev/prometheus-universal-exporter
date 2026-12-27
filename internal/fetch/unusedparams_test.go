package fetch

import (
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// The refusal of a probe parameter nothing uses names the places a
// placeholder of the collector can stand in (CheckPathParams).

// unusedRefusals are the refusal of param_tenat by a collector named
// "places" of each request type, whose request.path, where its type has
// one, is /p/{{param_path:x}}.
var unusedRefusals = map[string]string{
	RequestTypeHTTP:          `probe parameters param_tenat are not used by collector "places": no placeholder in its request.path ("/p/{{param_path:x}}"), body, header or query values or its label values names them`,
	RequestTypeGraphite:      `probe parameters param_tenat are not used by collector "places": no placeholder in its request.targets, its request.path ("/p/{{param_path:x}}"), its header or query values or its label values names them`,
	RequestTypeGRPC:          `probe parameters param_tenat are not used by collector "places": no placeholder in its request.message, its metadata values or its label values names them`,
	RequestTypeLocalFile:     `probe parameters param_tenat are not used by collector "places": no placeholder in its request.path ("/p/{{param_path:x}}") or its label values names them`,
	RequestTypeSSHFile:       `probe parameters param_tenat are not used by collector "places": no placeholder in its request.path ("/p/{{param_path:x}}") or its label values names them`,
	RequestTypeSQL:           `probe parameters param_tenat are not used by collector "places": no placeholder in its request.database, its args or its label values names them`,
	RequestTypeDNS:           `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeTLSCert:       `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeKubernetes:    `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeS3File:        `probe parameters param_tenat are not used by collector "places": no placeholder in its request.path ("/p/{{param_path:x}}") or its label values names them`,
	RequestTypeRedis:         `probe parameters param_tenat are not used by collector "places": no placeholder in the arguments of its request.commands or its label values names them`,
	RequestTypeTCP:           `probe parameters param_tenat are not used by collector "places": no placeholder in its request.send or its label values names them`,
	RequestTypeLDAP:          `probe parameters param_tenat are not used by collector "places": no placeholder in the base or filter of its request.searches or its label values names them`,
	RequestTypeSSHExec:       `probe parameters param_tenat are not used by collector "places": no placeholder in the arguments of its request.command or its label values names them`,
	RequestTypeNTP:           `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeICMP:          `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeSNMP:          `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeSMTP:          `probe parameters param_tenat are not used by collector "places": no placeholder in its request.mail_from, request.rcpt_to or label values names them`,
	RequestTypeModbus:        `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeMQTT:          `probe parameters param_tenat are not used by collector "places": no placeholder in its request.topics or label values names them`,
	RequestTypeWebSocket:     `probe parameters param_tenat are not used by collector "places": no placeholder in its request.send, header values or label values names them`,
	RequestTypeFTP:           `probe parameters param_tenat are not used by collector "places": no placeholder in its request.path ("/p/{{param_path:x}}") or its label values names them`,
	RequestTypeIMAP:          `probe parameters param_tenat are not used by collector "places": no placeholder in its request.mailboxes, request.counts or label values names them`,
	RequestTypePOP3:          `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeRADIUS:        `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeWhois:         `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeSIP:           `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeAMQP:          `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeNATS:          `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeKafka:         `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeIPMI:          `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeMongoDB:       `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeJMX:           `probe parameters param_tenat are not used by collector "places": no placeholder in its request.path ("/p/{{param_path:x}}"), its header values or its label values names them`,
	RequestTypeGCPMonitoring: `probe parameters param_tenat are not used by collector "places": no placeholder in its request.metrics' prefix, type and filter, its request.promql's queries, its user_project and lookback, or its label values names them`,
	RequestTypeModbusRTU:     `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeBACnet:        `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeOPCUA:         `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeSolarmanV5:    `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeChrony:        `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
	RequestTypeGNMI:          `probe parameters param_tenat are not used by collector "places": no placeholder in its label values names them`,
}

// ownPlaceholders are, by request type, keys of the type's own with a
// placeholder in each that is filled, as a request block writes them.
var ownPlaceholders = map[string]string{
	RequestTypeHTTP:          `body: "{{param_body:x}}"`,
	RequestTypeGraphite:      `targets: ["app.{{param_target:x}}.cpu"]`,
	RequestTypeGRPC:          `{message: '{"a": {{param_message:x|json}}}', metadata: {x-set: "{{param_metadata:x}}"}}`,
	RequestTypeSQL:           `{database: "{{param_database:x}}", args: ["{{param_arg:x}}"]}`,
	RequestTypeRedis:         `commands: [{name: n, command: [LLEN, "{{param_key:x}}"]}]`,
	RequestTypeTCP:           `send: "get {{param_key:x}}\r\n"`,
	RequestTypeLDAP:          `searches: [{name: n, base: "ou={{param_ou:x}},dc=org", filter: "(uid={{param_uid:x}})"}]`,
	RequestTypeSSHExec:       `command: [systemctl, is-active, "{{param_unit:x}}"]`,
	RequestTypeSMTP:          `{mail_from: "{{param_from:a}}@example.com", rcpt_to: ["{{param_to:b}}@example.com"]}`,
	RequestTypeMQTT:          `topics: ["sites/{{param_site:x}}/status"]`,
	RequestTypeWebSocket:     `send: '{"channel":{{param_channel:x|json}}}'`,
	RequestTypeIMAP:          `{username: me, password_file: /password, mailboxes: ["Archive/{{param_year:2026}}"]}`,
	RequestTypeGCPMonitoring: `{metrics: [{prefix: "{{param_prefix:compute.googleapis.com/}}", filter: 'resource.labels.zone = "{{param_zone:z}}"'}], lookback: "{{param_lookback:5m}}", user_project: "{{param_user:central}}"}`,
}

// withOwnPlaceholders gives c the keys ownPlaceholders has for its type,
// decoded as a request block of the type.
func withOwnPlaceholders(t *testing.T, c *model.Collector) {
	t.Helper()
	own, ok := ownPlaceholders[c.Request.Type]
	if !ok {
		return
	}
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(own), &n); err != nil {
		t.Fatal(err)
	}
	m := n.Content[0]
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "type"}, &yaml.Node{Kind: yaml.ScalarNode, Value: c.Request.Type})
	var r model.RequestConfig
	if err := m.Decode(&r); err != nil {
		t.Fatal(err)
	}
	c.Request.Own = r.Own
	if r.Username != "" {
		c.Request.Username, c.Request.PasswordFile = r.Username, r.PasswordFile
	}
}

// placeWords are the words the refusal has for each place a placeholder is
// filled in, by the start of the place's name (TemplatedFields).
var placeWords = []struct{ field, word string }{
	{"request.path", "request.path"},
	{"request.body", "body"},
	{"request.headers.", "header"},
	{"request.query.", "query values"},
	{"request.message", "request.message"},
	{"request.metadata.", "metadata values"},
	{"request.targets[", "request.targets"},
	{"request.database", "request.database"},
	{"request.args[", "args"},
	{"request.commands[", "request.commands"},
	{"request.send", "request.send"},
	{"request.searches[", "request.searches"},
	// With the blank after it, which redis's request.commands has not.
	{"request.command[", "request.command "},
	{"request.metrics[", "request.metrics"},
	{"request.lookback", "lookback"},
	{"request.user_project", "user_project"},
	{"transform.labels.", "label values"},
}

// For every request type of the build, the refusal of a parameter nothing
// uses names every place a placeholder of such a collector is filled in,
// and no place its type does not have: a graphite collector's expressions,
// and no body; a grpc collector's message and metadata values; a localfile,
// sshfile or s3file collector's path and nothing else of the request; a sql
// collector's database and args; a redis collector's command arguments; a
// tcp collector's send; an ldap collector's searches' base and filter; an
// sshexec collector's command's arguments. The
// collector has a placeholder in each request key its type takes of those
// that are filled, so a type that starts filling another place fails here
// until the refusal names it.
func TestTheRefusalOfAnUnusedParameterNamesThePlacesOfTheRequestType(t *testing.T) {
	types := BuiltRequestTypes()
	if len(types) == 0 {
		t.Skip("the build has no request type")
	}
	for _, name := range types {
		want, ok := unusedRefusals[name]
		if !ok {
			t.Errorf("request type %s has no refusal to compare with", name)
			continue
		}
		fields := RequestTypes[name].Keys()
		c := labelCollector(map[string]string{"tenant": "{{param_tenant:t}}"})
		c.Name = "places"
		c.Request.Type = name
		if slices.Contains(fields, "path") {
			c.Request.Path = "/p/{{param_path:x}}"
		}
		if slices.Contains(fields, "headers") {
			c.Request.Headers = map[string]string{"X-Set": "{{param_header:x}}"}
		}
		if slices.Contains(fields, "query") {
			c.Request.Query = map[string]string{"set": "{{param_query:x}}"}
		}
		withOwnPlaceholders(t, &c)
		if err := readLabels(&c); err != nil {
			t.Fatal(err)
		}
		err := CheckPathParams(&c, RequestOverrides{Params: map[string]string{"param_tenat": "acme"}})
		if err == nil || err.Error() != want {
			t.Errorf("%s: %v\nwant %s", name, err, want)
			continue
		}
		filled := TemplatedFields(&c)
		// A collector of a type with neither a path nor a placeholder in a
		// key of its own, as a dns, tlscert or kubernetes collector, has no
		// placeholder in its request, and fills its label values alone.
		least := 2
		if !slices.Contains(fields, "path") && ownPlaceholders[name] == "" {
			least = 1
		}
		if len(filled) < least {
			t.Errorf("%s: the places filled are %v", name, filled)
		}
		for _, place := range placeWords {
			has := slices.ContainsFunc(filled, func(field string) bool { return strings.HasPrefix(field, place.field) })
			// The words after the collector's name are the places.
			_, places, _ := strings.Cut(err.Error(), ": no placeholder in ")
			if named := strings.Contains(places, place.word); named != has {
				t.Errorf("%s: a placeholder in %s is filled: %t, and the refusal names %q: %t\n%s", name, place.field, has, place.word, named, err)
			}
		}
		// Each of the collector's own parameters is used.
		for _, param := range RequestParams(&c) {
			if err := CheckPathParams(&c, RequestOverrides{Params: map[string]string{param.Name: "v"}}); err != nil {
				t.Errorf("%s, %s: %v", name, param.Name, err)
			}
		}
	}
}
