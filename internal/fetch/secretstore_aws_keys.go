package fetch

import "fmt"

// The keys of an aws secret store. Every build knows them, including those
// without the store, so the schema is the same for all of them. A build
// without the store refuses an entry for its type and not for its keys
// (secretstore_aws.go, secretstore_aws_none.go).
var awsStoreKeys = []string{"region", "endpoint"}

// awsVersionIDLeast and awsVersionIDMost are the lengths Secrets Manager's API
// takes a VersionId of.
const (
	awsVersionIDLeast = 32
	awsVersionIDMost  = 64
)

// checkAWSReference refuses a ?version= that can be no version id, which is
// most likely a stage. A stage's label may be as long as an id and of the same
// characters, so nothing but the reference's key tells the two apart.
func checkAWSReference(ref SecretReference) error {
	if n := len(ref.Version); n > 0 && (n < awsVersionIDLeast || n > awsVersionIDMost) {
		return fmt.Errorf("%s names the version %q, and a version id of AWS Secrets Manager has %d to %d characters; pick a stage, such as AWSPREVIOUS, with ?stage=", secretShown(ref), ref.Version, awsVersionIDLeast, awsVersionIDMost)
	}
	return nil
}

func awsStoreKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"region":   {"description": "aws: the region of the secrets; the AWS SDK's own configuration, such as AWS_REGION, says it when left out."},
		"endpoint": {"description": "aws: the URL of the API in place of the public one, such as a VPC endpoint."},
	}
}
