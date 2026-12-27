//go:build request_type_kafka

package repository

import (
	"slices"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The keys of a kafka collector get one verdict from the schema and the
// exporter, left out, written "", written well and written badly. An
// AWS_MSK_IAM login signs with the AWS SDK that comes with s3file, so a
// build without s3file refuses the login whose region region is, and
// its row is left out there.
func TestSchemaAndExporterAgreeOnKafkaKeysWrittenEmpty(t *testing.T) {
	keys := kafkaSchemaKeys()
	if fetch.RequestTypes[fetch.RequestTypeS3File] == nil {
		keys = slices.DeleteFunc(keys, func(key schemaKey) bool { return key.key == "collectors[].request.region" })
	}
	checkSchemaKeys(t, keys)
}
