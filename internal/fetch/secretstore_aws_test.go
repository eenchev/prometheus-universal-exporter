//go:build !select_request_types || request_type_s3file

package fetch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Secrets Manager is asked under the domain of the region's partition, the
// one the SDK's own endpoint rules give S3 in that region.
func TestAnAWSStoreIsAskedInItsRegionsPartition(t *testing.T) {
	for region, want := range map[string]string{
		"eu-west-1": "amazonaws.com", "us-gov-west-1": "amazonaws.com", "cn-north-1": "amazonaws.com.cn", "eusc-de-east-1": "amazonaws.eu",
		"us-iso-east-1": "c2s.ic.gov", "us-isob-east-1": "sc2s.sgov.gov", "us-isof-south-1": "csp.hci.ic.gov", "eu-isoe-west-1": "cloud.adc-e.uk",
	} {
		if got := awsDomain(region); got != want {
			t.Errorf("%s: %s, want %s", region, got, want)
		}
		endpoint, err := s3.NewDefaultEndpointResolverV2().ResolveEndpoint(context.Background(), s3.EndpointParameters{Region: aws.String(region)})
		if err != nil {
			t.Fatal(err)
		}
		if host := endpoint.URI.Host; host != "s3."+region+"."+want {
			t.Errorf("%s: the SDK asks S3 at %s, want the domain %s", region, host, want)
		}
	}
}

// An aws store asks Secrets Manager for a secret's value with a request
// signed for the service and the region with the credentials the SDK's
// chain finds; the SecretString is the credential, or, with a field, a
// member of the JSON object it is, ?stage= names a stage, however long its
// label is, and ?version= a version id.
func TestACredentialIsReadFromAWSSecretsManager(t *testing.T) {
	// As long as a version id, and of the characters of one.
	const longStage = "release-candidate-for-the-reporting-team"
	var mu sync.Mutex
	var asked []map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var ask map[string]string
		_ = json.Unmarshal(body, &ask)
		mu.Lock()
		asked = append(asked, ask)
		mu.Unlock()
		auth := r.Header.Get("Authorization")
		if r.Method != http.MethodPost || r.Header.Get("X-Amz-Target") != "secretsmanager.GetSecretValue" || r.Header.Get("Content-Type") != "application/x-amz-json-1.1" ||
			!strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/eu-west-1/secretsmanager/aws4_request") || r.Header.Get("X-Amz-Security-Token") != "session" {
			http.Error(w, `{"__type":"InvalidSignatureException","message":"not signed"}`, http.StatusBadRequest)
			return
		}
		switch {
		case ask["SecretId"] == "prod/db" && ask["VersionStage"] == "AWSPREVIOUS":
			_, _ = io.WriteString(w, `{"Name":"prod/db","SecretString":"{\"password\":\"before\"}"}`)
		case ask["SecretId"] == "prod/db" && ask["VersionStage"] == "blue":
			_, _ = io.WriteString(w, `{"Name":"prod/db","SecretString":"{\"password\":\"bl\"}"}`)
		case ask["SecretId"] == "prod/db" && ask["VersionStage"] == longStage && ask["VersionId"] == "":
			_, _ = io.WriteString(w, `{"Name":"prod/db","SecretString":"{\"password\":\"long\"}"}`)
		case ask["SecretId"] == "prod/db" && ask["VersionId"] == "a1b2c3d4-5678-90ab-cdef-EXAMPLE11111":
			_, _ = io.WriteString(w, `{"Name":"prod/db","SecretString":"{\"password\":\"by-id\"}"}`)
		case ask["SecretId"] == "prod/db":
			_, _ = io.WriteString(w, `{"Name":"prod/db","SecretString":"{\"username\":\"monitor\",\"password\":\"p4ss\"}"}`)
		case ask["SecretId"] == "prod/token":
			_, _ = io.WriteString(w, `{"Name":"prod/token","SecretBinary":"dG9rLTEyMwo="}`)
		default:
			http.Error(w, `{"__type":"ResourceNotFoundException","Message":"Secrets Manager can't find the specified secret."}`, http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	for name, value := range map[string]string{
		"AWS_ACCESS_KEY_ID": "AKIDEXAMPLE", "AWS_SECRET_ACCESS_KEY": "secret", "AWS_SESSION_TOKEN": "session", "AWS_REGION": "",
		"AWS_EC2_METADATA_DISABLED": "true", "AWS_CONFIG_FILE": "/dev/null", "AWS_SHARED_CREDENTIALS_FILE": "/dev/null", "AWS_PROFILE": "",
	} {
		t.Setenv(name, value)
	}
	storesInForce(t, model.SecretStore{Name: "aws", Type: "aws", Region: "eu-west-1", Endpoint: server.URL})
	for ref, want := range map[string]string{
		"secret://aws/prod/db#password":                                              "p4ss",
		"secret://aws/prod/db?stage=AWSPREVIOUS#password":                            "before",
		"secret://aws/prod/db?stage=blue#password":                                   "bl",
		"secret://aws/prod/db?stage=" + longStage + "#password":                      "long",
		"secret://aws/prod/db?version=a1b2c3d4-5678-90ab-cdef-EXAMPLE11111#password": "by-id",
		"secret://aws/prod/token":                                                    "tok-123",
	} {
		if got, err := ReadCredentialFile(ref); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", ref, got, err, want)
		}
	}
	if _, err := ReadCredentialFile("secret://aws/prod/none"); err == nil || !strings.Contains(err.Error(), "secrets manager answered 400: ResourceNotFoundException Secrets Manager can't find the specified secret.") {
		t.Errorf("err=%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 7 {
		t.Errorf("%d requests, want one for each secret and version: %v", len(asked), asked)
	}
}
