### Fixed

- A secret store that accepts a request and does not answer it no longer holds
  up scrapes that have a previously read secret. They wait at most 1 second,
  then use that secret for as long as `max_stale` allows. Before, each waited
  for the store's whole `timeout`, 5 seconds, and could fail
  ([Secret stores](docs/AUTHENTICATION.md#secret-stores)).
- Reading a deleted or destroyed version of a Vault secret now says so. The
  error said that Vault has no secret at the path
  ([HashiCorp Vault](docs/AUTHENTICATION.md#hashicorp-vault)).
- An `aws` secret store in the AWS European Sovereign Cloud (`eusc-de-east-1`)
  is now asked at `amazonaws.eu`, and one in an AWS isolated region at that
  region's domain, without an `endpoint`
  ([AWS Secrets Manager](docs/AUTHENTICATION.md#aws-secrets-manager)).
