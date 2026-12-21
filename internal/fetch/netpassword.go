package fetch

import "github.com/eenchev/prometheus-universal-exporter/internal/model"

// NetPassword reads request.password_file, "" when the collector names
// none; an empty file is a failure, since a login with no password is not
// what a collector that names a file means.
func NetPassword(c *model.Collector) (string, error) {
	if c.Request.PasswordFile == "" {
		return "", nil
	}
	return RequiredCredential("request.password_file", c.Request.PasswordFile)
}

// NetToken reads request.bearer_token_file as NetPassword reads
// request.password_file.
func NetToken(c *model.Collector) (string, error) {
	if c.Request.BearerTokenFile == "" {
		return "", nil
	}
	return RequiredCredential("request.bearer_token_file", c.Request.BearerTokenFile)
}
