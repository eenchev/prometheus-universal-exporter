# Objects in S3

The `s3file` request type is [`localfile`](LOCALFILE.md) for an object
store. It reads an object, or every matching object under a prefix, from a
bucket of Amazon S3 or of a store that speaks its API (MinIO, Ceph's RADOS
Gateway, Cloudflare R2, Google Cloud Storage). It decodes, transforms and
checks the object exactly as `localfile` does with a file of the exporter's
own. Use it where whatever writes the metrics, or a status, leaves them in a
bucket:

- the `.prom` files a batch job, a Lambda function or a CI pipeline uploads
  in place of node_exporter's textfile collector directory;
- the JSON report a backup tool or a data pipeline writes after each run;
- an export a SaaS product drops into a bucket you own.

It needs the AWS SDK's S3 client, which no other type links: a build
without `s3file` ([Choosing request types at build
time](CONFIGURATION.md#choosing-request-types-at-build-time)) leaves it out.

## A collector

```yaml
collectors:
  - name: backups
    request:
      type: s3file
      root: /reports/backup
      path: last-run.json
      region: eu-west-1
      max_age: 26h
    transform:
      type: jq
    metrics:
      - name: backup_last_success_timestamp_seconds
        type: gauge
        expression: .finished_at
      - name: backup_bytes
        type: gauge
        expression: .bytes
```

```text
/probe?collector=backups&target=acme-backups
```

The object read is `reports/backup/last-run.json` in the bucket
`acme-backups`.

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `s3file`. |
| `root` | — | **Required.** The key prefix the collector may read under, written as an absolute directory: `/reports/backup` for the keys that start with `reports/backup/`, `/` for every key of the bucket. Nothing outside it can be read. |
| `path` | — | The object, relative to `root`: its key is `root`'s prefix and `path` joined. May use [path parameters](REQUESTS-PATH-PARAMETERS.md#path-parameters). |
| `files` | — | Read every matching object under `root` instead of one: the [name patterns](#reading-a-prefix) to read. Not with `path`. |
| `max_files` | `100` | With `files`: the most objects one scrape reads. |
| `max_total_bytes` | `64MiB` | With `files`: the most one scrape reads across every object. |
| `max_age` | off | Refuse an object last modified longer ago than this. |
| `limits.max_response_bytes` | `10MiB` | The most that is read of one object; a larger one fails the scrape. |
| `region` | the SDK's | The region requests are signed for, as the store names it: `eu-west-1`, `auto` for R2. Left out, the AWS SDK's (`AWS_REGION`, the shared config), else `us-east-1`. |
| `endpoint` | AWS | The scheme, host and port of a store other than AWS, such as `https://minio.example.com:9000`; nothing after them. See [Other stores](#other-stores). |
| `path_style` | `false` | Name the bucket in the URL's path, `endpoint/bucket/key`, rather than in its host, `bucket.endpoint/key`. A bucket whose name has a dot needs it over HTTPS, since the store's certificate does not cover the dotted host. |
| `access_key_id_file`, `secret_access_key_file` | — | The files of a static access key, both or neither. Left out, the SDK's default chain finds the credentials. See [Credentials](#credentials). |
| `session_token_file` | — | The file of a temporary access key's session token; only with the two above. |
| `checksums` | `when_present` | How the checksum the store keeps of an object is checked as it is read: `when_present`, `required` or `off`. See [Checksums](#checksums). |
| `allowed_targets`, `denied_targets` | — | The buckets the collector may and may not read, by name or glob, such as `metrics-*`. See [Which object is read](#which-object-is-read). |

No other request key applies, and setting one (`method`, `headers`, a
`bearer_token`, `retry`) is a startup error.

- The credential files name files on the exporter's own filesystem, such as
  a mounted Secret, and take no placeholders. Each is refused when written
  with only blanks (`""` is the same as leaving the key out).
- They are read at every request, not when the configuration loads. A file
  that is missing, unreadable or empty fails the scrape, naming it, and a
  key rotated on disk is used by the next scrape.
- [`--dry-run`](DEBUGGING.md#dry-run) does read them, as a request
  would, and warns, without failing the check, about each one that a scrape
  would fail on now.

## Which object is read

The probe's `target` is the bucket, `acme-backups` or `s3://acme-backups`.
It is required, and a probe without one is answered `400`. So is a target
that is not a bucket name (3 to 63 lower-case letters, digits, dots and
hyphens, starting and ending with a letter or a digit), or that holds a key,
a query or a user (`s3://acme-backups/reports/x.json`). The object is `root`
and `path`, and a probe cannot move it outside `root`.

| Probe | Object read |
| --- | --- |
| `/probe?collector=backups&target=acme-backups` | `reports/backup/last-run.json` |
| `/probe?collector=backups&target=acme-backups&path=previous.json` | `reports/backup/previous.json` |

The `/probe` parameters that apply are `path`, `timeout` and
`param_<name>`, held to `localfile`'s rules: a `path` relative to `root`,
without `..` above it, and a path parameter a single name, without `/`:

```yaml
  - name: tenant_usage
    request:
      type: s3file
      root: /usage
      path: "{{param_tenant}}.json"
      region: eu-west-1
    transform:
      type: jq
    metrics:
      - name: tenant_storage_bytes
        type: gauge
        expression: .storage_bytes
```

```text
/probe?collector=tenant_usage&target=acme-billing&param_tenant=initech
```

The bucket comes from whoever can reach `/probe`, while the store that the
request is sent to (AWS's endpoint for the region, or `endpoint`) comes from
the configuration. `allowed_targets` and `denied_targets` therefore name
buckets, just as for [any type](REQUESTS-CONNECTIONS.md#restricting-targets) they name
what a target is.

- A bucket matching `denied_targets` is refused with `403` before anything
  is sent, and so is one matching none of `allowed_targets`, when it is set.
- An address or a network names no bucket, and is refused when the
  configuration loads.

What a probe can read is still what the credentials can read: give them
`s3:GetObject` on the prefixes that the collectors read, and `s3:ListBucket`
where they read a prefix, and no more.

## Credentials

Without credential files, the AWS SDK's default chain finds the credentials,
in this order:

1. the environment: `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and
   `AWS_SESSION_TOKEN`;
2. a web identity token, `AWS_WEB_IDENTITY_TOKEN_FILE` with `AWS_ROLE_ARN`,
   which EKS sets for a pod whose service account names an IAM role (IRSA),
   exchanged with STS for the role's credentials;
3. the shared files, `~/.aws/credentials` and `~/.aws/config`, or those
   `AWS_SHARED_CREDENTIALS_FILE` and `AWS_CONFIG_FILE` name, under
   `AWS_PROFILE`;
4. the container's role, by ECS's or EKS Pod Identity's endpoint;
5. the instance's role, by the EC2 instance metadata service.

The credentials it finds are kept, and refreshed before they expire, by a
client shared by every scrape of collectors with the same `region`,
`endpoint`, `path_style` and credential files.

**On Kubernetes,** the role of the pod's service account is the way to give
an exporter on EKS its credentials, with nothing to rotate. Annotate the
service account with the role, `eks.amazonaws.com/role-arn`, through the
chart's `serviceAccount.annotations` (see the
[chart README](../charts/prometheus-universal-exporter/README.md#s3-object-collectors)),
or, for an existing account that the chart runs the pods as, on that account
itself.

Elsewhere, put a key's two halves in a Secret and hand them in as the
environment variables above, through `env` or `envFrom`, or mount the Secret
and name its files with the credential keys.

**Static credentials** are `access_key_id_file` and
`secret_access_key_file`, with `session_token_file` for a temporary key. Each
file holds the value alone; the whitespace around it, a trailing newline
among it, is left out, as for the other types' credential files. They take
the place of the default chain for the collector, and are read at every
request, so a rotated key is used at once.

## Other stores

A store that speaks the S3 API is reached with `endpoint`, the scheme, host
and port alone, and most need `path_style: true`, since a bucket's name is
not a host name of theirs:

| Store | `endpoint` | `path_style` | `region` | Credentials |
| --- | --- | --- | --- | --- |
| MinIO | `https://minio.example.com:9000` | `true` | `us-east-1`, or the server's `MINIO_SITE_REGION` | An access key of the server's |
| Ceph RADOS Gateway | `https://rgw.example.com` | `true` | the zone group's name, often `default` | An S3 key of a gateway user |
| Cloudflare R2 | `https://<account>.r2.cloudflarestorage.com` | `false` | `auto` | An R2 API token's access key |
| Google Cloud Storage | `https://storage.googleapis.com` | `false` | `auto` | An HMAC key of a service account |

```yaml
  - name: minio_textfiles
    request:
      type: s3file
      root: /textfiles
      files: ["*.prom"]
      endpoint: https://minio.example.com:9000
      path_style: true
      region: us-east-1
      access_key_id_file: /etc/exporter/minio/access_key_id
      secret_access_key_file: /etc/exporter/minio/secret_access_key
    transform:
      type: prometheus
```

A store whose certificate is signed by a private authority is trusted with
the SDK's own `AWS_CA_BUNDLE`, a file with the authority's certificate in
PEM. A proxy is taken from `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`, as for
every request that the exporter makes.

## Reading a prefix

With `files`, the collector reads every object directly under `root` whose
name (its key after `root`'s prefix) matches one of the patterns, as a
[`localfile` collector reads a directory](LOCALFILE.md#reading-a-directory).
Each object is decoded and checked on its own and labelled `file`, with
`localfile_mtime_seconds`, `localfile_scrape_error` and
`localfile_files_skipped` beside them. These have the same names as
`localfile`'s, so one alert covers both:

```yaml
  - name: textfiles
    request:
      type: s3file
      root: /textfiles/prod
      files: ["*.prom"]
      max_age: 1h
      region: eu-west-1
    transform:
      type: prometheus
```

```text
/probe?collector=textfiles&target=acme-metrics
```

A bucket has no directories, only keys, so the prefix is read as a
directory.

- A key below a further `/`, such as `textfiles/prod/old/a.prom`, is in a
  subdirectory and is not read.
- The key of the prefix itself, `textfiles/prod/`, the marker that a console
  leaves for a folder, is not a file.
- A prefix that nothing is under is an empty directory, whose read answers
  no object instead of failing.
- The limits are `localfile`'s: `max_files`, the response limit for each
  object, `max_total_bytes`, objects read four at a time, what was read by
  the deadline answered, and the listing stopped after ten times
  `max_files` entries, at least 1000.
- The objects are listed with ListObjectsV2, 256 at a time, and the next
  page is asked for only when the one before has been looked at, so a
  prefix of a million keys costs a scrape what its first thousands do.
- A store that says more objects follow but gives no token to ask for them
  with, as one without ListObjectsV2 does, fails the scrape: the objects
  after the first page would otherwise be missing without a word.
- A listing describes each object that it lists, its size and when it was
  last modified, so the objects are not asked about again before they are
  read. A store that lists the time with a fraction of a second, as MinIO
  does, is read by its whole seconds, which is all that an object's own
  answers give.
- Such a collector refuses the `path` and `param_<name>` probe parameters,
  because it has no single object to name.

## What a read asks of the store

One object is read with a HeadObject, which gives its size and when it was
last modified, and a GetObject.

- An object whose size or modification time the GetObject finds changed
  since then (replaced between the two requests) is read once more. If it
  changes again, it is refused, saying that it changed while it was read.
- A missing object is answered `404` to the HeadObject, and the bucket is
  then asked about with a HeadBucket, so that a missing bucket can be told
  apart.
- Every request is signed with Signature Version 4 and sent once. The
  signature leaves `Accept-Encoding` out, since Google Cloud Storage
  rewrites that header before it checks the signature. The SDK's
  retries are switched off, as a file read retries nothing, and the next
  scrape tries again.
- Every request is made within the probe's deadline: its `timeout`
  parameter or Prometheus's scrape timeout (see
  [Probe deadlines](RUNNING.md#probe-deadlines)). A store that stops
  answering is given up at the deadline.

An object stored with the `Content-Encoding` `gzip`, as `aws s3 cp
--content-encoding gzip` uploads one, is decompressed as it is read, as an
`http` answer is. The response limit applies to what it holds,
`max_total_bytes` picks a prefix's objects by their stored size, and a
checksum is checked against the object as stored. An object without that
header, such as a `.gz` file uploaded as it is, is not decompressed.

Transforms see an object as `localfile`'s file: no status (`$status` is
`null`, Python's `response.status_code` `None`), and `Content-Type` from the
name's extension, `Content-Length` and `Last-Modified`, with `ETag`, the
object's entity tag, besides. As for `localfile`, an object whose name's
extension picks a decoder the transform cannot read, `meters.csv` with `jq`,
is refused when the configuration loads ([Formats](LOCALFILE.md#formats)).

## Checksums

S3 keeps a checksum of an object uploaded with one — CRC32, CRC32C,
CRC64NVME, SHA-1 or SHA-256, which current SDKs and the console add by
default — and sends it with the object when asked. `checksums` says what
the exporter does with it:

- `when_present`, the default, asks for the checksum and checks it as the
  object is read. A body that does not match fails the read, saying
  `checksum did not match`, as a body cut or changed on the way would. An
  object that the store keeps no checksum of, because it was uploaded
  without one or in parts (whose checksum is of the parts, `COMPOSITE` or
  ending in `-` and their number, and is not checked), is read unchecked.
- `required` fails the read of such an object too: `the store sent no
  checksum of the whole object`. Use it where every object is uploaded
  with one, and an unchecked read should not pass for a checked one.
- `off` checks nothing, for a store that sends checksums it computes some
  other way, or a large object read often where the CPU counts more.

A store other than AWS that keeps no checksums reads every object
unchecked under `when_present`, and fails every read under `required`.
The setting is the collector's, whatever `AWS_RESPONSE_CHECKSUM_VALIDATION`
or the shared config says. A read stopped at `max_response_bytes` fails
before its checksum is checked.

## Static targets

A [static target](STATIC-TARGETS.md) of an `s3file` collector names the
bucket as its `target`, which it requires, and may set under its `request`
`path` and `timeout`. `root`, the region, the endpoint and the credentials
are the collector's, and `params` fills its placeholders:

```yaml
interval: 5m
targets:
  - name: backups_prod
    collector: backups
    target: acme-backups
  - name: backups_staging
    collector: backups
    target: s3://acme-backups-staging
    request:
      path: staging-run.json
```

## Errors and self-metrics

A failed read is reported in the `s3` stage and follows
`error_handling.on_fetch_error`, as a failed `localfile` read does, naming
the key as a file under `root` and the bucket: `file
/reports/backup/last-run.json does not exist (in s3://acme-backups)`. An
object over the size limit counts in
`http_exporter_series_limit_exceeded_total`, a bucket the target lists
refuse in `http_exporter_targets_refused_total`, answered `403`.

What the store answered is the operator's: S3's `AccessDenied` names the
principal the request was made as, and with it the account, and the SDK's
credential chain says which sources it tried. The exporter's log, a debug
probe's report and, with `web.ui.debug: full`, the status page show it; the
caller of `/probe` is told the operation, the status and the store's code:

```text
collector backups s3 failed: reading /reports/backup/last-run.json: access denied (403): the credentials need s3:GetObject on the object, and s3:ListBucket on the bucket for a missing object to be told apart and for a directory to be listed: operation error S3: HeadObject, the store answered 403 Forbidden; its message is in the exporter's log (in s3://acme-backups)
```

and, without credentials, `operation error S3: HeadObject, the AWS SDK found
no credentials it could use; which it tried is in the exporter's log`. See
[What a failed probe's caller is told](FAILURES.md#what-a-failed-probes-caller-is-told).

A [debug probe](DEBUGGING.md#debug-probes) shows the read in its
request section by the object's `s3://` URL, and never a credential:

```text
Requests
  1. READ s3://acme-backups/reports/backup/last-run.json -> read in 38ms
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a read is labelled with that `s3://` URL, path parameters kept as their
placeholders, or the prefix's ending in `/`, and `http_method="READ"`.

## Limitations

- **No limit on connections of its own.** The SDK's client keeps its
  connections to the store, shared by the collectors with the same settings.
  How many scrapes of a collector read at once is set by its
  [`max_concurrent_probes`](RUNNING.md#limiting-concurrent-probes),
  and a prefix's objects are read four at a time.
- **No anonymous access.** A public bucket is read with credentials too, any
  the store takes.
- **One object store per collector.** `endpoint` and `region` are the
  collector's; a probe chooses the bucket alone.

## Troubleshooting

| The scrape says | Do |
| --- | --- |
| `file ... does not exist (in s3://...)` | The key: `root`'s prefix and `path` joined, without the leading `/`. A store that answers `403` for a missing object to credentials without `s3:ListBucket` says `access denied` instead. |
| `the bucket does not exist` | The target's bucket, or the `endpoint` and `region` it is in. |
| `access denied (403): the credentials need s3:GetObject ...` | The policy of the credentials, or of the bucket; for a prefix, `s3:ListBucket` too. |
| `... get credentials: failed to refresh cached credentials, no EC2 IMDS role found ...` | The default chain found no credentials: set the environment, the role of the pod's service account, or the credential files. |
| `the bucket is in the region ... and the request was signed for ...`, `... PermanentRedirect ...` or `... AuthorizationHeaderMalformed ... the region '...' is wrong` | `region` is not the bucket's: set it to the one named. |
| `the object is archived, in a storage class such as GLACIER ...` | Restore the object, or keep what the exporter reads in a storage class that is read at once. |
| `reading request.access_key_id_file: ...`, `request.access_key_id_file ... is empty` | The file, or the Secret it is mounted from. |
| `... was last modified ... ago, longer than request.max_age ...` | Whatever uploads the object has stopped. |
| `... changed while it was read, 2 times ...` | The object is replaced faster than it is read. |

## Specification

This is the `s3file` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `s3file` collector reads an object, or every matching object under a
prefix, from a bucket of Amazon S3 or of a store that speaks the S3 API, the
probe's `target` naming the bucket, and MUST present what it read exactly as
`localfile` presents a file: the same path rules, the same reading of one
file and of a directory (§ 5.1a), the same response. Its keys:

| Key | Default | Rule |
| --- | --- | --- |
| `root` | none | **Required.** As `localfile`'s, an absolute directory, read as the key prefix of the objects under it: `/a/b` is the keys that start with `a/b/`. `/`, every key of the bucket, MUST be taken. |
| `path`, `files`, `max_files`, `max_total_bytes`, `max_age` | as `localfile` | With `localfile`'s rules; an object's key is `root`'s prefix and the file's path under it joined. |
| `region` | the AWS SDK's, else `us-east-1` | Letters, digits, `-` and `_`. |
| `endpoint` | AWS's | An `http://` or `https://` URL of a host, with a port or not, and no user, path, query or fragment. |
| `path_style` | `false` | The bucket in the URL's path rather than its host. |
| `access_key_id_file`, `secret_access_key_file` | none | Both or neither. |
| `session_token_file` | none | Only with the two above. |
| `checksums` | `when_present` | `when_present`, `required` or `off`; any other MUST be refused at load. Unless `off`, the GetObject MUST ask for the object's checksum and a checksum of the whole object the store sends MUST be checked as the body is read, a mismatch failing the read; with `required`, an object sent without one, or with a composite one, MUST fail before its body is read; with `off` none MUST be checked. The SDK's own environment and shared config MUST NOT change it, and the SDK MUST NOT log by itself of an object sent without one. |
| `allowed_targets`, `denied_targets` | none | Bucket names and globs of them; an address or a network MUST be refused at load. |

- The credential files MUST be read at every request, not at load, as every
  credential file is, their surrounding whitespace taken off; a file that is
  missing, unreadable or empty MUST fail the scrape naming the key and the
  file, never its content. A placeholder in one, or one written with blanks
  alone, MUST be refused at load: `""` is the key left out. `--dry-run`
  MUST read them as a request would and list what a scrape would fail on as
  warnings of the `config` check, without failing it; startup and reloads
  MUST NOT read them. Without them, the credentials MUST be the AWS SDK's
  default chain: the environment, a web identity token, the shared files,
  the container's and the instance's role. A client of the S3 API, and the
  credentials its chain found, MUST be shared by the scrapes of collectors
  with the same region, endpoint, path style and credential files, and
  dropped when no collector in force has those settings.
- The target MUST be a bucket name, written as it is or after `s3://`, with
  a `/` after it or not: 3 to 63 lower-case letters, digits, dots and
  hyphens, starting and ending with a letter or a digit, without `..`. It is
  required: a probe without one MUST be answered `400`, a static target
  without one refused at load. A target with a key, a query, a user or
  another scheme, or that is no bucket name, MUST be answered `400` before
  anything is sent. A bucket `denied_targets` matches, or, with
  `allowed_targets` set, that it does not, MUST be refused with `403`
  before anything is sent and counted in
  `http_exporter_targets_refused_total`.
- One object MUST be read with a HeadObject and then a GetObject, and read
  again, once, when the GetObject finds its size or modification time, in
  whole seconds, other than the HeadObject said, as `localfile` reads a file that changes under
  the read. An object missing to the HeadObject MUST be followed by a
  HeadBucket, so that a missing bucket fails the scrape saying the bucket
  does not exist; `Accept-Encoding` MUST NOT be among the headers a request
  signs; an answer of `403` MUST fail it saying access was denied
  and which permissions the credentials need, or, when its code is
  `InvalidObjectState`, that the object is archived. An answer of `301`,
  `307` or `400` whose `x-amz-bucket-region` is another region than the
  request was signed for MUST fail it naming both. Every request MUST be sent
  once, without the SDK's retries, within the probe's deadline. A failed
  read MUST be reported in the `s3` stage, naming the key as the file under
  `root` and the bucket as `s3://<bucket>`. What the store answered MUST be
  the operator's alone (§ 19.4): a probe's caller MUST be told, in place of
  the SDK's error, `operation error S3: <operation>, the store answered
  <status> <code>; its message is in the exporter's log`, the store's
  message, which names the principal and the account, withheld; a request
  the SDK found no credentials for MUST be told `..., the AWS SDK found no
  credentials it could use; which it tried is in the exporter's log`. A
  failure of the network MUST be told as it is.
- A collector with `files` MUST list the objects directly under `root`'s
  prefix with ListObjectsV2 and the delimiter `/`, in pages of at most 256
  asked for one at a time as `localfile` lists a directory in batches, and
  read the objects whose name, the key after the prefix, matches, as
  `localfile` reads a directory's files: a key below a further `/` and the
  key of the prefix itself MUST NOT be read. A listing's description of an
  object MUST stand in for its HeadObject until a GetObject finds the object
  changed since. A prefix no key has MUST be read as an empty directory. A
  store that answers 16 pages in a row with no entry while saying more
  follow MUST fail the read saying so, and so MUST one that says more follow
  without a new continuation token.
- An object whose `Content-Encoding` is `gzip`, `aws-chunked` beside it
  aside, and that begins as gzip does MUST be read decompressed, the response
  limit applied to what it holds. Any other MUST be read as it is stored.
- An object's response MUST be `localfile`'s, with `ETag`, the object's
  entity tag, among its headers. A debug probe's request section MUST show
  `READ` and the object's `s3://bucket/key` URL, the key escaped as a URL's
  path is, as `localfile`'s file is, or the prefix's ending in
  `/`, and never a credential; the per-request `url` label MUST be that URL,
  path parameters as their placeholders, and `http_method` MUST be `READ`.
- A static target MAY set `path` and `timeout`, the path held to the rules
  of a file's.
- Only the type's files, behind its tag alone, MAY import the AWS SDK.
