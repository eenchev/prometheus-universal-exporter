### What changed for you

- Several flags are renamed or merged, and the old names are refused:

  | Before | Now |
  | --- | --- |
  | `--config.watch` with `--config.watch-interval=1m` | `--config.watch-interval=1m`; `0`, the default, does not watch |
  | `--web.debug=full` with `--web.debug.dangerous` | `--web.debug=dangerous` |
  | `--static-targets-file` | `--static-targets.file` |
  | `--config.schema` | `--print-schema=config` |
  | `--config.collector-file-schema` | `--print-schema=collector-file` |
  | `--static-targets-file-schema` | `--print-schema=static-targets` |

- Two of `--version`, `--healthcheck`, `--print-schema` and `--dry-run`
  together are refused, where one of them was silently left out.
- Target Allocator: so are several of its flags:

  | Before | Now |
  | --- | --- |
  | `--static-targets-file` | `--static-targets.file` |
  | `--probe-targets-file` | `--probe-targets.file` |
  | `--self-metrics.config-file` | `--self-metrics.file` |
  | `--settle` | `--members.settle` |
  | `--heartbeat.interval` | `--members.heartbeat-interval` |
  | `--static-targets-file-schema` | `--print-schema=static-targets` |
  | `--probe-targets-file-schema` | `--print-schema=probe-targets` |
  | `--self-metrics-file-schema` | `--print-schema=self-metrics` |

- A collector's `response` block is gone. Its `charset`, `csv`, `yaml`,
  `graphite`, `binary` and `protobuf` settings are in `decoder`, beside the
  decoder's `type`, and its `namespaces` are in `transform`
  ([Decoders](docs/DECODERS.md)).
- `request.max_response_bytes` is gone: a collector's own limit is
  `limits.max_response_bytes`, which already said the same.
- `basic_auth_file` is merged into `basic_auth`, which takes `username` or
  `username_file`, and `password` or `password_file`. So a user name may be
  written out beside a password file.
  `proxy_basic_auth_file` is `proxy_basic_auth`, with `username_file` and
  `password_file` ([Authentication](docs/AUTHENTICATION.md)).
- `transform.required_libs` is gone: it was a second name of
  `transform.libraries`.
- Keys that named one thing differently in each request type have one name:

  | Request type | Before | Now |
  | --- | --- | --- |
  | `ldap` | `start_tls: true` | `starttls: required` |
  | `smtp` | `starttls_mode` | `starttls` |
  | `smtp`, `imap`, `pop3` | `grant` of `xoauth2` | `grant_type` |
  | `snmp`, also in a static target | `request_timeout`, `retries` | `resend_interval`, `resends` |
  | `kafka` | `aws_region` | `region` |
  | `sip` | `sip_transport` | `transport` |
  | `whois` | `whois_server` | `server` |
  | `websocket` | `send_text` | `send` |
  | `ipmi` | `reads` | `reports` |
