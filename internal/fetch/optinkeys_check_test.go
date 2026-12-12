//go:build request_type_amqp || request_type_bacnet || request_type_ftp || request_type_gcpmonitoring || request_type_imap || request_type_ipmi || request_type_jmx || request_type_kafka || request_type_modbus || request_type_modbusrtu || request_type_mongodb || request_type_mqtt || request_type_nats || request_type_opcua || request_type_pop3 || request_type_radius || request_type_sip || request_type_smtp || request_type_websocket || request_type_whois

// The constraint names every opt-in type of the tree, so the file is built
// with any of them; with none, it is ignore, built by no build (make
// new-request-type OPT_IN=1 writes the new type's tag in its place).

package fetch

import (
	"slices"
	"testing"
)

// checkOptInRequestKeys checks optInRequestKeys and optInTargetKeys of the
// opt-in type name in a build with it: each key listed is the type's and
// of no built type of the default build, and, in a build with every type of
// the default build, each key of the type's that none of those accepts is
// listed. Another opt-in type may take the key too.
func checkOptInRequestKeys(t *testing.T, name string) {
	t.Helper()
	checkOptInKeys(t, name, "optInRequestKeys", optInRequestKeys[name], func(rt *RequestType) []string { return rt.Fields })
	checkOptInKeys(t, name, "optInTargetKeys", optInTargetKeys[name], func(rt *RequestType) []string { return rt.TargetFields })
}

// checkOptInKeys checks listed, the list called list, against the keys of
// name's that keys picks of every built type.
func checkOptInKeys(t *testing.T, name, list string, listed []string, keys func(*RequestType) []string) {
	t.Helper()
	own := RequestTypes[name]
	everyDefault := true
	for _, other := range KnownRequestTypes {
		if !slices.Contains(optInRequestTypes, other) && RequestTypes[other] == nil {
			everyDefault = false
		}
	}
	for _, key := range keys(own) {
		var others []string
		for other, rt := range RequestTypes {
			if other != name && !slices.Contains(optInRequestTypes, other) && slices.Contains(keys(rt), key) {
				others = append(others, other)
			}
		}
		switch {
		case slices.Contains(listed, key) && len(others) > 0:
			t.Errorf("%s lists %s of %s, which %v accept too", list, key, name, others)
		case !slices.Contains(listed, key) && len(others) == 0 && everyDefault:
			t.Errorf("%s accepts %s, which no other type does, and %s does not list it", name, key, list)
		}
	}
	for _, key := range listed {
		if !slices.Contains(keys(own), key) {
			t.Errorf("%s lists %s, which %s does not accept", list, key, name)
		}
	}
}

// The keys each opt-in type of the build takes that no type of a default
// build does are listed (optInRequestKeys, optInTargetKeys).
func TestTheOptInTypesKeysAreListed(t *testing.T) {
	for _, name := range optInRequestTypes {
		if RequestTypes[name] != nil {
			t.Run(name, func(t *testing.T) { checkOptInRequestKeys(t, name) })
		}
	}
}
