//go:build !select_request_types && !request_type_amqp && !request_type_bacnet && !request_type_chrony && !request_type_ftp && !request_type_gcpmonitoring && !request_type_gnmi && !request_type_imap && !request_type_ipmi && !request_type_jmx && !request_type_kafka && !request_type_modbus && !request_type_modbusrtu && !request_type_mongodb && !request_type_mqtt && !request_type_nats && !request_type_opcua && !request_type_pop3 && !request_type_radius && !request_type_sip && !request_type_smtp && !request_type_solarmanv5 && !request_type_websocket && !request_type_whois && !sql_driver_clickhouse && !sql_driver_oracle && !sql_driver_snowflake && !sql_driver_vertica && !discovery_rules

package repository

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocator"
	"github.com/eenchev/prometheus-universal-exporter/internal/config"
)

// configs/collector-file.schema.json is committed, current (its flag printing it is
// checked in cli_test.go), and
// describes collectors exactly as the configuration schema does.
func TestCommittedCollectorFileSchemaIsCurrent(t *testing.T) {
	committed, err := os.ReadFile(collectorFileSchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := config.CollectorFileSchemaJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, generated) {
		t.Fatalf("%s is out of date; regenerate the schemas with: make schemas", collectorFileSchemaFile)
	}
	var parsed map[string]any
	if err := json.Unmarshal(generated, &parsed); err != nil {
		t.Fatal(err)
	}
	configSchema := parsedSchema(t, config.SchemaJSON)
	fileItems := parsed["properties"].(map[string]any)["collectors"].(map[string]any)["items"]
	configItems := configSchema["properties"].(map[string]any)["collectors"].(map[string]any)["items"]
	if !reflect.DeepEqual(fileItems, configItems) {
		t.Fatal("the collector file schema describes collectors differently from the configuration schema")
	}
}

// The committed schema is exactly what the code generates, so it cannot drift
// from the configuration it describes. Regenerate it, with the others, with:
//
//	make schemas
//
// The committed schemas are those of the default build, which make schemas
// runs: the file's build constraint keeps these comparisons out of a build
// with an opt-in request type or sql driver, whose schema names that type
// or driver too, as its loader takes it (TestTheCommittedSchemaComparisonsRunInTheDefaultBuild).
func TestCommittedConfigSchemaIsCurrent(t *testing.T) {
	committed, err := os.ReadFile(configSchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := config.SchemaJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, generated) {
		t.Fatalf("%s is out of date; regenerate the schemas with: make schemas", configSchemaFile)
	}
}

// configs/static-targets.schema.json is the JSON Schema of the static target
// file, generated from the StaticTargetFile struct and printed by
// --print-schema=static-targets. The committed file is exactly what the code
// generates, and the shipped example matches it.
func TestCommittedStaticTargetsSchemaIsCurrent(t *testing.T) {
	committed, err := os.ReadFile(staticTargetsSchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := config.StaticTargetsSchemaJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, generated) {
		t.Fatalf("%s is out of date; regenerate the schemas with: make schemas", staticTargetsSchemaFile)
	}
	if errs := validateAgainstSchema(loadSchemaFile(t, staticTargetsSchemaFile), readYAMLDocument(t, "configs/static-targets.example.yaml")); len(errs) > 0 {
		t.Fatalf("configs/static-targets.example.yaml does not match the schema:\n%s", strings.Join(errs, "\n"))
	}
}

// The committed schemas are exactly what the allocator generates, and each
// says where it is published.
func TestCommittedAllocatorSchemasAreCurrent(t *testing.T) {
	for file, render := range map[string]func() ([]byte, error){
		allocatorStaticTargetsSchemaFile: allocator.StaticTargetsSchemaJSON,
		probeTargetsSchemaFile:           allocator.ProbeTargetsSchemaJSON,
		allocatorSelfMetricsSchemaFile:   allocator.SelfMetricsSchemaJSON,
	} {
		committed, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		generated, err := render()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(committed, generated) {
			t.Errorf("%s is out of date; regenerate the schemas with: make schemas", file)
		}
		if id := parsedSchema(t, render)["$id"]; id != "https://raw.githubusercontent.com/eenchev/prometheus-universal-exporter/main/"+file {
			t.Errorf("%s says it is published at %v", file, id)
		}
	}
}
