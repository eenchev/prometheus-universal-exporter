# Decoding responses

How a collector reads a target's answer beyond the decoders that
[Configuration](CONFIGURATION.md#collectors) introduces: answers with no
decoder, NDJSON, logfmt, TOML and INI, server-sent events, binary answers, InfluxDB's line
protocol and its queries, protobuf, character encodings, and what to expect
of CSV and of XML namespaces.

## Contents

- [No decoder](#no-decoder)
- [NDJSON, logfmt, TOML and INI](#ndjson-logfmt-toml-and-ini)
- [Server-sent events](#server-sent-events)
- [Binary answers](#binary-answers)
- [InfluxDB line protocol](#influxdb-line-protocol)
- [Querying InfluxDB](#querying-influxdb)
- [Protobuf responses](#protobuf-responses)
- [Character encodings](#character-encodings)
- [Reading CSV: what to expect](#reading-csv-what-to-expect)
- [XML namespaces](#xml-namespaces)
  - [Attribute labels](#attribute-labels)

## No decoder

`decoder.type: none` reads no body. A collector whose rules use only the
status and the headers, such as an uptime check, has nothing to decode, and a
body that is empty, HTML or any other text causes no failure:

```yaml
request:
  type: http
  method: HEAD           # no body is sent back
  accept_status: [any]   # every status from 100 to 599 is the answer
decoder:
  type: none
transform:
  type: jq
metrics:
  - name: site_up
    expression: 'if $status >= 200 and $status < 300 then 1 else 0 end'
  - name: site_status_code
    expression: $status
```

- **jq and yq** rules read `null` as the document, with `$status` and
  `$headers` available as for any decoder ([Accepting other
  statuses](REQUESTS-RETRIES.md#accepting-other-statuses)). A rule that reads the
  document, such as `.x`, reads `null` and is a missing value.
- **Python**: a script's `data` is `None`, and `response.body` and
  `response.text` are the body as the target sent it, unconverted.
  `decoder.charset` is refused together with `none`, because no decoder
  reads the body in it.
- A `regex`, `csv`, `css`, `xpath` or `prometheus` transform reads a body, so
  `none` is refused with it when the configuration loads, like any decoder a
  transform cannot read.
- The body is still read, up to `max_response_bytes`. Use `method: HEAD` to
  keep the target from sending it. The `json` and `xml` decoders fail on the
  empty body of a HEAD answer, so a collector, or a static target, that
  sends `HEAD` for a collector with either is refused when the
  configuration loads.
- A request type whose answer is JSON (`grpc`, `dns` and the others) and a
  paginated collector keep `json` and refuse `none`, like any other decoder.

## NDJSON, logfmt, TOML and INI

These four decoders produce the same kinds of values as the `json` decoder:
mappings, lists, text, numbers, booleans and null. A `jq` or `yq` rule
therefore reads them like JSON, and a [Python script](PYTHON.md#what-data-is)
receives them like JSON. No other transform reads them, and a collector that
names one of them with another transform is refused when the configuration
loads. Each decoder fails the scrape in the `decode` stage on input it cannot
read. The error names the line, and the column where there is one, and quotes
only the start of a value, as every decoder does.

**`ndjson`** reads newline-delimited JSON, also called JSON Lines: one JSON
value per line.

- The document is the list of the values, in line order, so `items: '.[]'`
  makes a series for each record.
- Blank lines are skipped, as is a carriage return before a line feed. A body
  without a value is the empty list.
- Each line is read as the `json` decoder reads a body, with numbers handled
  the same way.
- A line that is not a JSON value, that continues after its value, or that
  ends inside it (as a pretty-printed value does) fails the scrape: `NDJSON
  decode: line 2, column 9: trailing data after the JSON value; NDJSON holds
  one value on each line`.
- The list is the outermost level of the document, so a line's value nests at
  most 9,999 deep.

```yaml
decoder:
  type: ndjson
transform:
  type: jq
metrics:
  - name: queue_depth
    items: '.[]'
    expression: .depth
    labels:
      - name: queue
        expression: .name
```

**`logfmt`** reads the `key=value` lines of Heroku's logs and of the Go
loggers that write them, as `go-logfmt` reads them.

- The document is the list of the records, one for each line that holds a
  pair. Each record maps its keys to their values as text, which a rule reads
  as a number when it is one
  ([What counts as a number](METRICS.md#what-counts-as-a-number)).
- A value is a run of bytes without blanks, `=` and `"`, or a quoted string
  with the escapes of a JSON string (`msg="GET \"/\""`).
- A key written alone (`cached`) is null, so `has("cached")` distinguishes it
  from a key the line does not have. `key=` is the empty string.
- When a key appears twice on one line, the later one is kept, as a JSON
  object keeps its later member. A logger may add a key a caller already
  gave, and refusing the body for that would lose every other record.
- Blank lines are skipped. Anything else fails the scrape, naming the line,
  the column and the byte: `logfmt decode: line 3, column 16: unexpected '='
  in a value; quote a value that holds it`.

**`toml`** reads a TOML document with `github.com/BurntSushi/toml`.

- Tables are mappings, arrays and arrays of tables are lists, and integers
  and floats are numbers (`nan` and `inf` are NaN and +Inf).
- A date or a time, which JSON does not have, is its text, which
  `time_format` reads as written:
  - an offset date-time in RFC 3339, with the fraction it was written with
    (`1979-05-27T00:32:00.5-07:00`);
  - a local date-time as `1979-05-27T07:32:00`, with a `T` where it was
    written with a space;
  - a local date as `1979-05-27`, and a local time as `07:32:00`.
- An error is the library's, after the line it names (`TOML decode: line 2:
  Key 'a' has already been defined.`). Its message is cut after 256 bytes,
  with its length, because a quoted token can make it any length.

The exporter enforces two bounds before the library reads the body, because
the library has none and a few bytes can cost it far more than their size:

- Arrays and inline tables nest at most 10,000 deep, like every decoder's
  document.
- A value may be named by at most 16 parts, counting the parts of its
  `[table]` header, of its dotted key and of the keys of the inline tables
  around it (`[a.b]` then `c.d = { e = 1 }` names `e` by 5: `a.b.c.d.e`).
  The library looks a key up from the root for each of its parts, so a key
  costs the square of its parts: a single key of 10,000 parts kept it busy
  for seconds. Within the bound, a document costs less than ten times what a
  flat one of its size does (a mebibyte of keys of 16 parts each decodes in
  about a second), and a real document names its values by a few parts.
  Past the bound, the scrape fails: `TOML decode: line 1: a value is named
  by more than 16 parts, ...`.

The scan that enforces the bounds skips a byte order mark, as the library
does. Where it cannot follow the body, which is then not TOML, it fails the
scrape itself and names the line (`TOML decode: line 2: expected a key and =
after it`), instead of passing the library a remainder it has not bounded.

**`ini`** reads an INI file with the exporter's own parser, because the INI
dialects agree on little more than what follows. The document maps each
section's name to a mapping of its keys to their values, as text, and each
key written before the first section to its value: `.pool.active` and
`.uptime`.

- `[name]` starts a section and may be followed by a comment. A dotted name
  is one name, not a path: `[db.primary]` is read as `.["db.primary"]`. A
  section written twice is one section, with the keys of both.
- Any other line is a key and its value, split at the first `=` or `:`, each
  without the surrounding blanks. The value may be empty and is taken as
  written, including quotes. It does not continue on the next line.
- A comment is a whole line that starts with `;` or `#`, so a value may
  contain either character, as a URL does. Blank lines are skipped.
- A line ends at a line feed, at a carriage return followed by a line feed,
  and at a carriage return alone.
- When a key appears twice in one section, the later one is kept, because an
  INI file is often a defaults file with lines appended to override it. Keys
  and names keep their letter case.
- A key before the first section and a section of the same name would be one
  member of the document, so the scrape fails and names both lines. It also
  fails on a line that is none of the above: `INI decode: line 2: neither a
  section, a key = value nor a comment`.

## Server-sent events

**`sse`** reads server-sent events, an answer of `Content-Type:
text/event-stream`, for which `auto` chooses it. A `jq` or `yq` rule and a
Python script read its document like JSON: the list of the events, in the
order they came.

| Field | Value |
| --- | --- |
| `event` | The event's type, `message` when the server names none. |
| `id` | The last id the server gave, `""` before any. |
| `data` | The event's data as text, its lines joined with a line feed. |
| `json` | The data read as JSON, null when it is not JSON. |

```yaml
decoder:
  type: sse
transform:
  type: jq
metrics:
  - name: jobs_running
    expression: '[.[] | select(.event == "status")] | last | .json.running'
```

A comment, an event without data and an event the answer ends inside are left
out, as the HTML standard says. An answer without an event is the empty list.
Such an answer rarely ends, so the collector needs `request.stream`, which
says how long to read it
([Answers that never end](REQUESTS.md#answers-that-never-end)).

## Binary answers

`decoder.type: binary` reads the answer of a binary protocol by a layout the
collector writes in `decoder.binary`. Examples are a Modbus TCP read over
[`tcp`](TCP.md#binary-protocols), a game server's UDP query, or a device's
status frame over HTTP. The document maps each field's name to its value, so
a `jq` or `yq` rule reads `.registers[0]` and a [Python
script](PYTHON.md#what-data-is) reads `data["registers"][0]`. No other
transform reads it, and the rules never take bytes apart themselves.

```yaml
decoder:
  type: binary
  binary:
    byte_order: big          # the default, as network protocols write numbers
    fields:
      - {name: transaction, type: u16}
      - {type: skip, length: 4}         # the protocol id and the length
      - {name: unit, type: u8}
      - {name: function, type: u8}
      - {name: bytes, type: u8}
      - {name: registers, type: u16, count: 2}
transform:
  type: jq
metrics:
  - name: inverter_power_watts
    expression: .registers[0]
```

| Key | Default | Notes |
| --- | --- | --- |
| `byte_order` | `big` | The byte order of a field's numbers when the field sets none: `big` or `little`. |
| `fields` | — | **Required** with the decoder, at most 1,000: the fields, read in order. |
| `fields[].name` | — | **Required** but for a `skip`: the field's member of the document, unique. A `skip` has no name. |
| `fields[].type` | — | **Required.** `u8`, `u16`, `u32`, `u64`: unsigned integers of 1, 2, 4 and 8 bytes; `i8` to `i64`: two's complement ones; `f32`, `f64`: IEEE 754 floats; `string`: `length` bytes of text; `cstring`: text up to a NUL byte; `skip`: `length` bytes passed over. |
| `fields[].offset` | after the field before | The byte the field starts at, counted from 0 at the start of the answer. A layout may jump ahead, or back to read bytes again. |
| `fields[].count` | one value | Numbers only: the field is a list of this many values, one after another, as a run of registers is; at most 65,536. |
| `fields[].length` | — | **Required** for `string` and `skip`: how many bytes. For a `cstring`, the most bytes its NUL is looked for in. No number takes it. |
| `fields[].byte_order` | the layout's | The field's own byte order, `big` or `little`. |

- An integer becomes a number of the document, as the `json` decoder makes a
  whole number, and so does a float. A `u64` above 2^63 becomes a float and
  loses its last bits.
- A `cstring` is the text before its NUL; the NUL is read but not kept.
- In a `string` or `cstring`, each byte that is not valid UTF-8 is read as
  U+FFFD, because a document holds text.
- Bytes after the last field are left unread, because an answer is often
  longer than its layout. A field that runs past the end of the answer fails
  the scrape in the `decode` stage, naming the field: `binary decode:
  decoder.binary field "registers" needs 4 bytes from byte 9, and the
  answer is 11 bytes`.
- No charset is applied to a binary answer.
- `decoder.binary` with any other decoder is refused when the configuration
  loads, as are a layout without the decoder and the decoder without a
  layout.

## InfluxDB line protocol

`decoder.type: influx` reads InfluxDB line protocol, the text format InfluxDB
is written with and that Telegraf's `influx` data format produces, one point
per line:

```text
cpu,host=web01,region=eu usage_idle=97.5,cores=8i 1556813561098000000
```

The document is the list of the points, in line order, which `jq`, `yq` and
`python` read like a JSON array of objects:

```json
[{"measurement": "cpu",
  "tags": {"host": "web01", "region": "eu"},
  "fields": {"usage_idle": 97.5, "cores": 8},
  "timestamp": 1556813561098000000}]
```

```yaml
decoder:
  type: influx
transform:
  type: jq
metrics:
  - name: cpu_usage_idle
    items: .[] | select(.measurement == "cpu")
    expression: .fields.usage_idle
    labels:
      - name: host
        expression: .tags.host
```

- `tags` are text. A field has the type that the line writes:
  - a float is a number;
  - an integer (`8i`) and an unsigned integer (`8u`) are whole numbers that
    keep every digit;
  - a boolean (`t`, `T`, `true`, `True`, `TRUE`, and the same forms of
    false) is true or false, and a rule over it reads 1 or 0, as over any
    boolean;
  - text in double quotes is a string.
- `timestamp` is the number as the line writes it, or `null` for a point
  without one. The line does not state its precision, which is nanoseconds
  unless the writer chose another, so a rule that wants seconds divides:
  `.timestamp / 1e9`.
- A point without tags has an empty `tags`. A key written twice in a point's
  tags or fields keeps the later value. Blank lines and lines that start
  with `#` are skipped. `\,` and a backslash before a blank write those
  characters in a name, and so does `\=` in the name of a tag or a field and in
  a tag's value. Any other backslash is part of the name, such as one before
  the `=` in a measurement.
- Anything else fails the scrape, naming the line, the column and what was
  expected there: `influx decode: line 3, column 9: unexpected 's' where
  the timestamp is, a whole number`.
- `auto` never selects this decoder, because no content type or file name
  identifies line protocol. Name it explicitly.

Line protocol is InfluxDB's input format, so read it where it is written: a
file that Telegraf's `file` output writes, with [`localfile`](LOCALFILE.md),
[`sshfile`](SSHFILE.md) or [`s3file`](S3FILE.md); an export of a bucket; or a
service that answers with it. InfluxDB's own query API answers CSV, which an
`http` collector reads with the [`csv` decoder](#reading-csv-what-to-expect).
The exporter accepts no pushed data, so it cannot act as a Telegraf output.

## Querying InfluxDB

An `http` collector can send InfluxDB a query and turn the answer into
metrics. This helps when you move from InfluxDB to Prometheus, or run both
for a while. Each probe asks the query again, and Prometheus stamps what the
query returns with the time of the scrape, not with the time InfluxDB holds.
So ask for the latest value of a recent window, such as `last()` over the
last 5 minutes.

The token below is read from the environment with
[`--config.expand-env`](FLAGS.md). InfluxDB 1.x without a token takes a
username and password: use `basic_auth` in place of the
`Authorization` header (see [Authentication](AUTHENTICATION.md)).

**InfluxQL**, of InfluxDB 1.x and of the 1.x API of later versions:
`/query` answers JSON, which the `jq` transform reads.

```yaml
collectors:
  - name: influxql_cpu
    request:
      type: http
      path: /query
      query:
        db: telegraf
        q: SELECT last("usage_idle") AS "idle" FROM "cpu" WHERE time > now() - 5m GROUP BY "host"
      headers:
        Authorization: Token ${INFLUX_TOKEN}
    transform:
      type: jq
    metrics:
      - name: influx_cpu_idle_ratio
        type: gauge
        scale: 0.01
        items: .results[0].series[]?
        expression: .values[0][1]
        labels:
          - name: host
            expression: .tags.host
```

- The answer has one entry in `results` for each statement. Each entry has
  one `series` for each group of `GROUP BY`, with the group's `tags`, the
  `columns` and the `values`, one row per point:
  `{"name": "cpu", "tags": {"host": "web01"}, "columns": ["time", "idle"],
  "values": [["2026-11-25T10:00:00Z", 97.5]]}`.
- A value is read by its place in the row. `time` is always first, so
  `.values[0][1]` is the first column after it.
- A query that finds nothing has no `series`, and the `?` after `[]` makes
  that no items rather than an error. A query that InfluxDB cannot parse
  answers an error status, which fails the probe. One that it parses but
  cannot run, such as one of a database that does not exist, answers status
  200 with an `error` in its entry of `results`, and has no items either. A
  required rule then reports its value missing.

**Flux**, of InfluxDB 2.x and InfluxDB Cloud: `/api/v2/query` answers
annotated CSV, which the `csv` transform reads when
`decoder.csv.comment` leaves out its annotation lines.

```yaml
collectors:
  - name: flux_cpu
    request:
      type: http
      method: POST
      path: /api/v2/query
      query:
        org: example
      headers:
        Authorization: Token ${INFLUX_TOKEN}
        Accept: application/csv
        Content-Type: application/vnd.flux
      body: |
        from(bucket: "telegraf")
          |> range(start: -5m)
          |> filter(fn: (r) => r._measurement == "cpu" and r._field == "usage_idle")
          |> last()
          |> keep(columns: ["host", "_value"])
    decoder:
      csv:
        comment: "#"
    transform:
      type: csv
    metrics:
      - name: influx_cpu_idle_ratio
        type: gauge
        scale: 0.01
        expression: _value
        labels:
          - name: host
            expression: host
```

The answer looks like this. The lines that begin with `#` are annotations,
and the first column has no name and is empty:

```text
#group,false,false,true,false
#datatype,string,long,string,double
#default,_result,,,
,result,table,host,_value
,,0,web01,97.5
,,1,web02,88
```

- `comment: "#"` leaves out the annotation lines. The first column is
  empty in every row, so it is left out, as any such column is.
- Every row has the columns `result` and `table`. Rules read the columns
  they need and leave those out.
- Tables with the same columns share one header. When the columns change
  from one table to the next, InfluxDB writes an empty line, new annotation
  lines and a new header. A new header that names the first header's
  columns is left out. One that names other columns fails the decode,
  naming its line. So give every table the same columns:
  `keep(columns: [...])` as above, or `pivot()` to make fields columns.

## Protobuf responses

`decoder.type: protobuf` reads a body that is one protobuf message, as an API
that answers `application/x-protobuf` sends, and passes it on as the same
JSON a [`grpc`](GRPC.md) answer is. The message's type comes from the files
that `decoder.protobuf` names, either `.proto` files or a descriptor set:

```yaml
decoder:
  type: protobuf
  protobuf:
    message: metrics.v1.Report
    proto_files: [/etc/exporter/proto/report.proto]
transform:
  type: jq
metrics:
  - name: report_total
    expression: .total | tonumber
```

| Key | Default | Notes |
| --- | --- | --- |
| `message` | — | **Required.** The message the body is, by its full name, package and all. |
| `proto_files` | — | The `.proto` files that define it, compiled when the configuration loads. |
| `proto_import_paths` | each file's directory | The directories their imports are resolved in, as `protoc -I`. |
| `protoset_file` | — | In place of `proto_files`: a descriptor set, written with its imports by `protoc --descriptor_set_out --include_imports` or `buf build -o`. |

- The document names each field as the `.proto` file does, includes the
  fields the message left unset with their zero values, and writes a 64-bit
  integer as text, as protobuf's JSON mapping does. Read such a value with
  `tonumber`, or `int(...)` in a script.
- A `google.protobuf.Any` is written as the message it carries, with its
  `@type`. Its type is found in the same files, or among the well-known types
  built into the exporter. A type in neither fails the decode, naming it, so
  name the file that defines it in `proto_files` too.
- A value the mapping has no form for, such as a `Timestamp` out of its range
  or an unset `google.protobuf.Value`, is written as in a `grpc` answer
  ([The answer](GRPC.md#the-answer)).
- `jq`, `yq` and `python` read the document. `auto` never selects this
  decoder.
- The files are read when the configuration loads. A file that does not
  compile, or a message that is not in it, fails the configuration. A file
  that changes afterwards is read again.
- A body that is not the message fails the decode. Protobuf bodies do not
  identify their type, so a body of another message may decode as this one
  with different values. Name the message the endpoint actually sends.
- The decoder is in every build that has the `grpc` request type, including
  the default build, because it reads descriptors with the same libraries. A
  build without `grpc` refuses it.

## Character encodings

Everything the exporter serves is UTF-8, as Prometheus requires; Prometheus
refuses a whole scrape over one label value that is not. A response in
another encoding is converted before it is decoded. The encoding is taken
from the first of these that gives one:

1. A byte order mark (UTF-8, UTF-16LE or UTF-16BE).
2. The collector's `decoder.charset`.
3. The `charset` of the `Content-Type` header.
4. What the document declares in itself. For XML, that is the encoding of the
   XML declaration. For a document decoded as HTML, it is a `<meta>` in its
   first 1024 bytes or, in a page without a `<meta>` that declares an
   encoding, the encoding of an XML declaration the document starts with, as
   XHTML has one. Where the two disagree, the `<meta>` is used, as in a
   browser. The XML declaration of an HTML document counts only at its very
   first byte; after a blank or an empty line it is ignored.

**Finding a `<meta>`.** A `<meta>` is found the way a browser finds one (the
HTML standard's prescan): as a tag, not as the text `charset=`.

- It is a `<meta>` tag with a `charset` attribute, or with
  `http-equiv="Content-Type"` and a `content` attribute holding `charset=…`,
  in any letter case, quoted or not. The first tag that declares an encoding
  is used.
- These declare nothing:
  - a `<meta>` inside a comment;
  - the `content` of any other `<meta>`, such as a description that mentions
    `charset=windows-1251`, or the address of a refresh;
  - the word in another element's attributes or in a title;
  - a declaration that is not complete within the first 1024 bytes.
- As in a browser, a `<meta>` or an XML declaration of an HTML document that
  names UTF-16 is read as UTF-8, because a page whose declaration could be
  read is not UTF-16, and `x-user-defined` is read as `windows-1252`. A byte
  order mark or a header that names UTF-16 is taken at its word.
- A `<meta>` that names an encoding the exporter does not know declares
  nothing, as in a browser. The next `<meta>` is examined, then the XML
  declaration, and a page that declares nothing is treated as UTF-8. The same
  applies to the XML declaration of an HTML document.
- The name is the whole value of the attribute, so `<meta charset=utf-8/>`
  names `utf-8/`, which is not an encoding. A UTF-8 page is still read
  correctly, but a windows-1251 page whose tag is
  `<meta charset=windows-1251/>` has declared nothing: it is read as UTF-8
  and repaired, with the warning described below. Quote the value or leave a
  blank before `/>`.

**The `Content-Type` header.** Its `charset` is also read from a header that
is not well formed:

- one with a parameter that has no value (`text/html; charset=windows-1251;
  q`);
- two values that a proxy joined with a comma
  (`text/html; charset=windows-1251, text/html`), of which the first is read.

These name nothing: a header without a type and a subtype, a `charset`
without a value, and a `charset` whose value opens a quote that is not
closed (`charset="; q`).

```yaml
  - name: legacy_status
    request:
      type: http
    decoder:
      # The target sends windows-1251 and says nothing, or says the wrong thing.
      charset: windows-1251
```

`decoder.charset` is for a target that does not declare its encoding or
declares the wrong one, and for [local files](LOCALFILE.md), which declare
none.

- Names follow the WHATWG Encoding Standard, as in a browser: `utf-8`,
  `windows-1252`, `iso-8859-2`, `windows-1251`, `koi8-r`, `shift_jis`, `gbk`,
  `euc-kr` and the rest. `iso-8859-1` and `latin1` are read as
  `windows-1252`, as browsers do.
- An unknown name in `decoder.charset` fails the load. An unknown name in
  the `Content-Type` header, or in the XML declaration of a document decoded
  as XML, fails the `decode` stage, which names it.
- Transforms and Python scripts see the converted body, and its
  `Content-Type` says `charset=utf-8`. A [debug report](DEBUGGING.md#debug-probes) shows
  the response as the target sent it, and says what its body was converted
  from.

**Invalid UTF-8.** Bytes that are still not valid UTF-8 after conversion, as
from a target that says UTF-8 and is not, do not fail the scrape.

- The invalid bytes in label values and help text are replaced with `�`
  (U+FFFD) and counted in `http_exporter_invalid_utf8_total`.
- They are logged as a warning that names the first metric
  (`first_metric`). A name longer than 200 bytes is shown by its first 200
  bytes and its length, as an [error](LOGGING.md#repeated-failures) shows
  one.

Setting `decoder.charset` fixes the problem at the source.

Each run of invalid bytes becomes one `�`, however long it is, so names that
differ only in such bytes are repaired into the same text. For example, a
page of Cyrillic names in windows-1251 that declares nothing gives every
one-word name the label `�`. The series are then duplicates of one, and the
scrape fails (`duplicate metric series`) after the warning. The remedy is the
same.

**Prometheus input.** Prometheus input is the text exposition format, version
0.0.4, or OpenMetrics 1.0 text, read by the exporter's own parser. The parser
follows the reference parser's rules: families from HELP and TYPE lines,
`_sum`/`_count`/`_bucket` grouped into summaries and histograms, and quoted
UTF-8 names such as `{"my.metric", key="value"} 1`.

- It accepts three things the reference parser rejected: a body without a
  final newline, CRLF line endings, and trailing blanks on a line.
- It rejects a histogram or summary count, or a bucket's count, that is
  negative, NaN, infinite or a fraction such as `1.5`. A count is a whole
  number of observations, however it is written (`7`, `7.0`, `1e3`).
- A malformed body fails the decode with the offending line number, for
  example `text format parsing error in line 3: expected float as value, got
  "n/a"`.
- A label value that is not valid UTF-8 does not fail the decode. It is
  repaired with `�` and counted, as described above.

**Labels with an empty value.** A label that a target writes with an empty
value is removed from its series: `m{l="",k="v"}` is read as `m{k="v"}`. To
Prometheus the two are one series, and the exporter exports no label with an
empty value, whatever its origin: a target's exposition, a rule's expression,
a script, or a constant written `""`.

- The label is removed before anything reads the series. A `prometheus`
  rule's label that reads `l` finds none, as when the target did not write
  it, and a `required` one is missing. A pre-script and a `python` transform
  receive the series without it. The text format, OpenMetrics and
  [OTLP](OTLP.md) carry no such label, with or without a script in between.
- What was refused about such a label is still refused: its name written
  twice on a sample, and an empty histogram `le` or summary `quantile`,
  which is a bound that is not a number rather than a label. On a series
  without buckets or quantiles, `le` and `quantile` are ordinary labels and
  are removed when empty.
- Two series that a target distinguishes only by such a label are the same
  series twice (`m{l=""}` beside `m`), and the scrape fails for the duplicate
  as it does for `m` written twice (`duplicate metric series "m" without labels`).
- The samples of a histogram or a summary written this way belong to one
  series. A histogram whose buckets carry `l=""` and whose `_sum` and `_count`
  do not is one histogram. Two whole histograms distinguished by `l=""` alone
  fail the decode for the sample they then have twice (`second h_sum sample
  for the histogram h`).

**Histograms and summaries.** A histogram or a summary is passed on as the
target wrote it, with its buckets and quantiles in ascending order. That
includes values the text format allows and OpenMetrics does not, such as a
negative `_sum` or bucket counts that decrease (see [OpenMetrics](RUNNING.md#openmetrics)
for how those are written).

OpenMetrics allows a histogram with buckets alone and a summary with
quantiles alone, and some text format targets leave `_sum` or `_count` out.
Such a series is exported without the line, in either exposition format,
never with a `_sum 0` or a `_count 0` that the target did not write. A
histogram's count is then the count of its `+Inf` bucket, which counts every
observation, and a histogram with a `_count` and no `+Inf` bucket is given
the bucket.

A histogram's `+Inf` bucket and its `_count` are the same number written
twice. A target that updates the two without a lock is occasionally scraped
between the updates: `h_bucket{le="+Inf"} 7` beside `h_count 8`. Such a
histogram does not fail the scrape, which would lose every other family of
the target with it. It is passed on as written: the text format answers
`h_bucket{le="+Inf"} 7` and `h_count 8`, each as it was read. The same
applies to a histogram with neither a `+Inf` bucket nor a `_count`, which is
exported with the buckets and the `_sum` it has, without either line. Neither
is a valid OpenMetrics histogram, so [OpenMetrics](RUNNING.md#openmetrics) writes both
as `unknown` families and [OTLP](OTLP.md#delivery) as gauges, with the same
series and values.

Samples that cannot form one series fail the decode, as two samples of one
plain series fail the scrape. The error names the series and the line it
starts on:

- two buckets with the same bound, however it is written (`le="1"` and
  `le="1.0"`), or two values of one quantile
  (`the histogram h, which starts in line 2, has two buckets with the upper
  bound 1`);
- a second `_sum` or `_count` sample of the series.

**Sample lines that do not belong to their family.** Such a line does not
fail the decode. It is left out, and the rest of the answer is served.

- Under `# TYPE h histogram`, a sample named `h` itself, or an `h_bucket`
  without an `le` label, has a value that no histogram series has a place
  for. The same is true of a sample named after its summary without a
  `quantile` label.
- Client libraries write such lines and Prometheus ingests them. Micrometer's
  older Prometheus registry writes a timer's percentiles as
  `x{quantile="0.95"}` under `# TYPE x histogram`, and VictoriaMetrics'
  metrics library writes its buckets as `x_bucket{vmrange="..."}`.
- The line cannot be passed on as a series of its own, because that would be
  a second family under a name the histogram `x` uses for its own lines. Its
  value is therefore not exported. The histogram is exported with the
  buckets, `_sum` and `_count` it has, and so is every other family.
- The lines left out of the families that a collector passes on are counted
  in [`http_exporter_decoder_lines_skipped_total`](SELF-METRICS.md). They are
  logged at warn level once per scrape, not once per line, with the first of
  them and what was expected in its place (`sample lines left out ... line
  2: expected h_bucket with an le label, h_sum or h_count as a sample of the
  histogram h, got h`). While every scrape leaves out the same line, the
  warning is repeated sparingly, like a failure's.
- A line that cannot be read at all, such as one whose value is not a number,
  still fails the decode. OpenMetrics' `_created` samples are read and left
  out, as before, and are not counted.

**OpenMetrics.** A body is read as OpenMetrics when its `Content-Type` is
`application/openmetrics-text`. When the `Content-Type` does not say
`text/plain; version=0.0.4`, a body whose last line is `# EOF` is read as
OpenMetrics too, so an OpenMetrics file read by a
[`localfile`](LOCALFILE.md) collector qualifies. The exporter sends no
`Accept` header of its own, so a target that negotiates answers in the text
format. Set `Accept: application/openmetrics-text` in `request.headers` to
ask for OpenMetrics. When a body is read as OpenMetrics:

- timestamps are seconds, with a fraction, and are kept as milliseconds;
- an exemplar (`... 1 # {trace_id="abc"} 0.5`) on a counter's sample or a
  histogram's bucket is kept with its labels, value and timestamp. A probe or
  a static target writes it on the same series in OpenMetrics, unless the
  family is written as `unknown` there, and the OTLP export carries it on the
  sum's or the histogram's point: a `trace_id` of 32 hex digits and a
  `span_id` of 16, not all zeros, become the exemplar's trace and span, and
  other labels its filtered attributes. The Prometheus text format has no
  exemplars. A rule with `scale` drops the exemplar of the series it scales.
  An exemplar anywhere else, or one that does not parse, repeats a label or
  has more than 128 characters of label names and values, is skipped, and
  the sample is read without it;
- a counter `foo`'s sample `foo_total` is the counter `foo_total`, with the
  family's help, as Prometheus names it; a family named `foo_total` is read the
  same way;
- `_created` samples of counters, histograms and summaries are dropped,
  because the exporter has no creation time to export;
- `unknown` is `untyped`, `stateset` is a gauge, and `info` is the gauge
  `foo_info`. A probe or a static target writes a `stateset` and an `info`
  family as one again in OpenMetrics, and as gauges in the text format, as
  long as each series still fits the type: an `info` named `foo_info` of the
  value 1, a `stateset` of 0 or 1 with its state's label, the family's name.
  A family a rule renames, scales or relabels so that a series no longer
  fits is a gauge. A `gaugehistogram` becomes the gauges `foo_bucket` (with
  `le` as a plain label), `foo_gcount` and `foo_gsum`, because a histogram's
  buckets may only go up, while a gauge histogram's go up and down;
- a `# UNIT` line gives its family's series their unit. It must name the
  family, which ends in `_` and the unit, as `# UNIT wait_seconds seconds`
  for the counter `wait_seconds` and its sample `wait_seconds_total` does;
  another, a second one for a family, and one of an `info` or a `stateset`
  are ignored. OpenMetrics answers write the unit as the target did, while
  the family's name still ends in it, and the OTLP export gives the series
  that unit ([Metric names](OTLP.md#metric-names)). The text format has no
  units. A rule with `scale` drops the unit of the series it scales;
- nothing but blank lines may follow `# EOF`.

All non-Python transforms use the same collector-level metric declaration.
Each entry has `name`, `description`, `type`, `labels`, and a
transform-specific `expression`. The allowed metric types are `gauge`,
`counter`, `histogram`, `summary` and `untyped`.

- A rule reads one value per series, so it is a `gauge` unless it sets
  another type.
- `histogram` and `summary` are refused at startup for every transform except
  `prometheus`, where a rule passes through a series that has its buckets or
  quantiles. The exception is a `histogram` rule with a
  [`histogram` block](METRICS.md#histograms-from-a-list-of-values), which counts the
  values it reads into a histogram.
- A `prometheus` rule without a `type` keeps each series' own type, so a
  counter stays a counter.

```yaml
collectors:
  - name: app_json
    request:
      type: http
    transform:
      type: jq
      pre_script: |
        data["requests"] = data.get("requests", 0)
    metrics:
      - name: application_requests_total
        description: Total application requests
        type: counter
        error_mode: log
        expression: .requests
        labels:
          - name: environment
            expression: .environment
```

The selected transform interprets the expression and the label values:

- `jq`/`yq`: jq expressions evaluated against the decoded data.
- `regex`: a RE2 expression whose capture groups give the value and the
  labels.
- `csv`: the expression is the name of the numeric column, and labels map to
  column names.
- `css`: the expression selects the HTML element whose text is numeric.
- `xpath`: the expression selects XML or HTML nodes whose text is numeric, and
  labels are XPath expressions evaluated at each node.
- `prometheus`: the expression matches source metric names, and the rule can
  remap the name, description, type and selected labels.

The details for each transform follow.

**`regex`.** The capture group named `value`, as in `(?P<value>\d+)`, is the
numeric value. When no group has that name, the first capture group is the
value. Labels map to capture-group numbers or names.

- A named value can come after the text a label reads, as in
  `(?m)^(?P<host>\S+) load (?P<value>[\d.]+)$`, where the first group belongs
  to the `host` label (`expression: host`, or `"1"`). Groups are numbered by
  their position in the regex, whichever of them is the value. A label may
  also read the value's group, taking its text as written.
- A regex without a capture group, or with two groups named `value`, is
  refused at startup.
- A match whose value group captured nothing (an optional group that did not
  participate, or one that matched only blanks) is a missing value for that
  match.

**`csv`.** The expression is the numeric column's name, and labels map to
column names. With `decoder.csv.header: false` there are no names, and
columns are named by number from 1: `expression: "2"` reads the second
column. A name is then refused at startup.

Header and row shape:

- A header that names one column twice, or leaves a column that holds values
  unnamed, fails the scrape and names the column, so that one column never
  silently hides the other. Rename one, or read the columns by number with
  `header: false`. An unnamed column that is empty in every row, as a
  delimiter at the end of each line leaves, is left out.
- A row with more fields than the header has columns also fails the scrape
  when any extra field holds a value, naming the line and the column: `CSV
  line 5 has a value in column 5, which the header does not name`. The value
  has no name to be read by. This is the one sign that a row's values are in
  the wrong columns, which happens with text that contains a comma and no
  quotes, a delimiter that is not the file's, or a quoted field of
  tab-separated values read without `trim_space`. Extra fields that are all
  empty, as a delimiter at the end of the line leaves, are left out.
- A row with fewer fields than the header has empty values in the columns it
  lacks. With `header: false`, rows may have any length.
- A response with no rows (a header alone, or nothing at all) has no value
  for any rule, so a required rule is
  [missing its value](METRICS.md#when-a-metric-cannot-be-extracted).

Comment lines:

- `decoder.csv.comment: "#"` leaves out every line that begins with `#`,
  such as the annotation lines of InfluxDB's
  [annotated CSV](#querying-influxdb). Only a line that begins with the
  character is a comment. A line that begins with a blank, and a line inside
  a quoted field, are not.
- An empty line followed by comment lines starts a new table, as annotated
  CSV does. The line after the comment lines is that table's header. It is
  left out when it names the same columns as the first header, and fails
  the decode when it names others, since its rows would be read under the
  wrong names. With `header: false` no line is a header.
- An error names a line by its number in the body, comment lines counted.
- The comment character is one character. It cannot be the delimiter, a
  double quote, white space or a control character.

Line ends and quotes:

- A line ends at a line feed, at a carriage return followed by a line feed,
  and at a carriage return alone, even within one file. Inside a quoted
  field, a line feed and a carriage return alone are part of the field's
  text, and a carriage return followed by a line feed is read as the line
  feed alone.
- A quote inside a field that does not start with one, as in `5" disk`, is
  read as written. A quoted field left open, or one with a quote in it that
  is not doubled, still fails the scrape, whatever the other rows hold,
  instead of being read on across the following rows. The error for a field
  left open names the line the file ends on. That is so in a file whose
  lines end with a carriage return alone as in one with line feeds: the
  carriage returns after the unclosed quote end lines too.

Blanks and delimiters:

- `decoder.csv.trim_space: true` trims the blanks on both sides of every
  field, with or without a header row, and lets a quoted field begin after
  blanks and end before them: `a,  "x, y"  ,b` is read as `a`, `x, y` and
  `b`. Without it, blanks after a closing quote fail the scrape as a stray
  quote does.
- With a tab, or another blank that is not a space, as the delimiter, an
  empty field stays where it is, and the fields after it stay in their
  columns. A quoted field written after spaces is still a quoted field, and a
  tab inside it is kept.
- With a space as the delimiter, a run of spaces is one delimiter, which is
  how columns aligned with spaces are read (`web01   72  "two words"` is
  three fields). The spaces after a closing quote are the delimiter too. An
  empty field is then written as a pair of quotes, `web01  ""  72`, because
  no blank can stand for it. This applies under `trim_space`. Without it,
  every space is a delimiter of its own, and aligned columns fail at the
  header, because of the column a run of spaces leaves unnamed.

[Reading CSV: what to expect](#reading-csv-what-to-expect) lists what the
files that tools write do to a rule.

**`css`.** The expression selects the HTML element whose text is numeric.

- Without [`items`](METRICS.md#metrics-per-item) a metric is one value, so the
  expression must match at most one element. For several values, and for
  labels read from the page, use `items`: select the rows with it, and the
  value and the labels as cells of each row.
- A selector reads the text of the element it selects and never an
  attribute. A value or a label that is in an attribute, such as
  `data-value` or the `datetime` of a `<time>`, needs `xpath`.
- A selector is of CSS level 3, with `:has()`, `:contains('text')`,
  `:containsOwn('text')` and `:matches(regex)` besides. `:is()`, `:where()`,
  `:scope` and pseudo-elements such as `::before` are refused at load. A
  pseudo-class of a reader's state, such as `:hover` or `:visited`, loads and
  matches nothing.
- [The text of an HTML element](METRICS.md#the-text-of-an-html-element) defines what
  that text is, and
  [Reading HTML: what to expect](METRICS.md#reading-html-what-to-expect) describes
  what a page does to a selector.

**`xpath`.** The expression selects XML or HTML nodes whose text is numeric.
Labels are XPath expressions evaluated at each node, such as `../@name`, or
`@name` for an attribute of the node itself.

Absolute paths in labels:

- An absolute path in a label starts at the document, as it does in a rule's
  expression, wherever it appears: `/status/@site`, `//status/@site`,
  `concat(/status/@site, '-', @id)` and `../x[@ref=//y/@id]` read what they
  say at every node the rule selects. So `//name` in a label is the first
  `name` of the document, the same for every series. A `name` beneath the
  node is `.//name`, and its child is `name`.
- A label that cannot depend on the node is evaluated once per rule and
  response, and every series gets its value. Such a label is either:
  - one absolute path and nothing else, such as `//status/@site` or
    `//row[v > 1]/name`;
  - or one call of `count`, `sum`, `string`, `number`, `boolean`, `not`,
    `normalize-space`, `string-length`, `name`, `local-name`, `round`,
    `floor` or `ceiling` with one such path as its argument, such as
    `count(//row)`.
- Every other expression that contains an absolute path is evaluated at each
  of those nodes and walks the document from the top each time. Examples are
  `concat(/status/@site, '-', @id)`, and also `count(//row) + 1`,
  `//a | //b` and `(//name)[1]`, which no node changes. Over thousands of
  nodes that costs seconds of a probe. Give the part that is the same
  everywhere a label of its own in one of the two forms above, and reach
  nearby nodes with `..` or `ancestor::`.

Checks at startup:

- An expression is read to its end or refused at startup. The XPath engine
  stops where one complete expression ends and ignores what follows, so
  `sum(//a))` would be read as `sum(//a)` and `//a 'x'` as `//a`. Such an
  expression is refused, with the position: `XPath "sum(//a))": the ")" at
  byte 9 closes nothing`, or `what stands from byte 5 on, "'x'", is no part
  of the expression before it`.
- A predicate after parentheses within a path, as in `//a/(b)[1]`, is
  refused the same way, because the engine reads none there. Write it inside
  the parentheses, after the step it applies to: `//a/(b[1])`. Predicates
  may follow one another after an expression in parentheses, a function call
  or a literal: `(//a)[@x][1]` is the first `a` of those with an `x`.
- An expression longer than a few hundred bytes may be refused without the
  position.
- Also refused are an expression that contains a NUL character, which the
  engine takes for its end, and one whose parentheses, predicates and
  function arguments nest more than 198 deep. That is the deepest level that
  can be verified to be read to its end.

Rules that select attributes:

- A rule may select attributes, as `//job/@size` does. A label is then
  relative to the attribute: `.` is its value, `name()` its name, and
  `../@name` another attribute of its element.
- The label `text()` also gives the attribute's value, as `.` does, so the
  series of such a rule can be distinguished by it. To XPath an attribute
  has no text beneath it, but the value is what this label has always given.
  Only that bare label is the value.
- An attribute has no nodes beneath it, in HTML as in XML. On such a rule,
  `./text()`, `text()[1]`, `node()`, `self::*`, `descendant::text()`,
  `normalize-space(text())`, `string(text())` and
  `substring(text(), 1, 2)` give nothing, `contains(text(), '1')` is false
  and `count(text())` is 0. Write them with `.` instead, as in
  `normalize-space(.)` or `substring(., 1, 2)`.
- This works for HTML as for XML. `//td/@data-value` with the labels
  `../@data-server` and `../../@id` is one series for each cell, named by
  its cell and its row. `//time/@datetime` with a
  [`time_format`](METRICS.md#reading-a-date-or-a-time-as-the-value) and the label
  `../../../td[1]` reads the time of every row of a table.

Rules that select comments:

- A rule or a label that selects a comment, such as `//comment()` or
  `/status/comment()[1]`, reads what the comment says. A comment is still no
  part of the text of the element around it.

HTML and XML differences:

- In HTML, the text of a node is
  [the text of an HTML element](METRICS.md#the-text-of-an-html-element).
- In XML, prefixes in expressions mean what
  [`transform.namespaces`](#xml-namespaces) says.
- HTML has no namespaces. A label that is `@` and one attribute name, on the
  node or after `../` steps, is read by that name as the page writes it,
  including a colon, as in `@xml:lang`, `@og:type`, `@v-on:click` or
  `../@data-id` ([Attribute labels](#attribute-labels)).

Computed values:

- An expression that computes a value instead of selecting nodes gives one
  series with that value. Examples are `count(//job)`, `sum(//job/@size)`,
  `string(/status/@load)` and a comparison such as `/status/@state = 'ok'`,
  which gives `1` or `0`.
- A label may compute its text too, as in `normalize-space(@name)`. A number
  it computes is written like a jq label's: without an exponent from a
  millionth up to 1e21, as described below.
- A computed value that is not a number, such as `number('n/a')`, is the
  rule's missing value. A NaN that an expression computes is the XPath
  engine's way of saying it could not read a number. `NaN` written in a cell
  is different: it is the value the source gives, and it is exported
  ([What counts as a number](METRICS.md#what-counts-as-a-number)).
- `sum()` needs every node it adds up to be a number. Over a cell of `n/a`
  or `1,234` the sum has no value, and the rule is missing its value, with
  an error that names the text
  ([Adding up nodes with `sum()`](METRICS.md#adding-up-nodes-with-sum)).

Nested markup:

- A rule takes each node once, however many ways there are to it. For
  `//div//td`, a cell inside two nested `div`s is one series, and
  `count(//div//td)` and `sum(//div//td)` count it once, in a rule and in a
  label.

Whitespace in labels:

- A label read from an element's text or from an attribute, or computed as a
  string, is trimmed of leading and trailing whitespace, like a `css` label.
  The indentation of pretty-printed XML is therefore not part of it.
- Whitespace inside the text is kept, including line breaks and tabs.
  `normalize-space(.)` reduces it to single spaces, which `css` cannot do.
- An attribute read by its name on the node itself, `@title`, is trimmed
  like one read through a path, `../@title`. An attribute that holds only
  blanks gives no label.

**`prometheus`.** The expression matches source metric names, and the rule
can remap the name, description, type and selected labels. Without `type`, a
series keeps its own type.

- The expression is a regular expression, matched anywhere in the name the
  target gives a metric. A rule without an expression matches the metric
  that its `name` names.
- A rule that matches no metric of the response has no value, so a required
  rule is [missing its value](METRICS.md#when-a-metric-cannot-be-extracted). Give a
  rule for a metric the target may leave out `required: false`.
- An expression that is only blanks, such as `expression: " "`, is refused
  at startup, as [an entry of `transform.include`](METRICS.md#collector-wide-labels)
  is. It matched only names that contain those blanks, so the rule passed
  nothing on and, with `required: false`, reported nothing. The error shows
  how to write a pattern that does mean a blank: `'[ ]'` or `'\x20'` in
  single quotes. An expression written `""` is the same as leaving the key
  out.
- A rule needs a `name` or an `expression`, because they are how it says which
  metrics it is about. A rule with neither (`- {}`, or a rule with only a
  `type`, a `description` or `labels`) is refused at startup. Such a rule has
  no name, so the error names the collector and the rule's position, counted
  from 1, as in `collector "node" metrics rule 2 has neither a name nor an
  expression, …`. It says what to write: an `expression`, a `name`, or
  `expression: '.*'` for a rule about every metric.
- A pattern belongs in `expression`, never in `name`. A rule's `name` is one
  metric's name: it is matched whole when the rule has no expression, and
  beside an expression it is the one name under which the matched series are
  exported. So `name: 'node_.*'`, `name: '^up$'` and `name: 'up|node_load1'`
  are refused as invalid metric names. A name that contains a character with
  a meaning in regular expressions (`. * + ? ^ $ | ( ) [ ] { }` or a
  backslash) is almost certainly a pattern under the wrong key, so the error
  says so: `… is not a valid Prometheus metric name; use letters, digits,
  underscores and colons, not starting with a digit, or set the collector's
  name_escaping to underscores or values to export it escaped; a pattern to
  match the target's metric names by is a prometheus rule's expression, not
  its name, so if this is one, write it as expression, …`.
- That check applies under [`name_escaping`](METRICS.md#utf-8-names) `fail`, the
  default. Under `underscores` and `values` a rule's name may be any name,
  as a target's may. `name: http.server.duration` is then the metric the
  target calls that, matched whole and exported escaped, and nothing
  distinguishes a name from a pattern: `name: 'node_.*'` loads as the metric
  with exactly that name, which no target has.
- A metric is passed on by every rule that matches it, and each rule makes
  its own series. A rule with a `name` and a rule whose expression matches
  that name therefore both pass the metric on. With the same labels they
  would produce every series twice, so they are
  [refused at startup](CONFIGURATION.md#a-name-and-a-pattern-that-matches-it).

CSS is for HTML tables and HTML status pages. It is not used for CSV.

Each label sets one of two keys. `expression` reads the label from the
response, and `value` gives a static label, exported exactly as written:

```yaml
labels:
  - name: server
    expression: server       # CSV column for the current row
  - name: environment
    value: production        # static, on this metric only
```

A label that sets both, or neither, is refused at startup. So is a label
whose `expression` is only blanks, such as `expression: " "`, with or without
a `value`. Blanks are not the same as leaving the key out, as `""` is, and
they read nothing. The error says to write the expression or, for a
constant, to set `value` and leave `expression` out. A `value` of blanks is a
constant like any other and is exported as written. For a static label on
every metric of a collector, use
[`transform.labels`](METRICS.md#collector-wide-labels) instead.

A `value` may contain `{{param_<name>}}` placeholders, which the probe's
parameters fill as they fill the request's: `value: "api-{{param_tenant}}"`
is `api-acme` on the series of a probe with `&param_tenant=acme`. See
[In label values](REQUESTS-PATH-PARAMETERS.md#in-label-values) for the rules.

Label expressions use the same transform-specific language as the metric
expression. For CSV, each row produces a metric, and `expression: server`
selects that row's `server` column.

**How a label's value is written.**

- A jq or yq label is the text of the value its expression gives. A number
  is written as it reads, without an exponent from a millionth up to 1e21,
  so an ID of `1234567` is the label `1234567` and a ratio of `0.5` is
  `0.5`. Booleans are `true` and `false`.
- A label is one value, so an object or an array fails the metric, which its
  [`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted) handles. Select one of
  the object's fields, or join an array into one value with
  `.tags | join(",")`.
- An XPath label that computes a number, instead of selecting a node, writes
  it the same way: `count(//item) * 2000000` is the label `4000000`, as
  `2 * 2000000` is from jq, and `sum(//item/@n)` over `1234567` and `0.5` is
  `1234567.5`.
- A label that selects a node, as every css label does, is the node's text
  as the response writes it.

**Labels without a value.** A label expression that gives a series no value
leaves the label off that series. That covers a selector or path that
matches nothing, a missing attribute or capture group, an empty CSV cell and
a null. An empty value has the same effect, because Prometheus treats it the
same way. A label that a [Python script](PYTHON.md) gives as `None` or as
the empty string is left off too, and so is one that a target's own
exposition writes as `l=""` under a `prometheus` transform.

A `csv` label that names a column the response does not have at all is a
different case. No row could supply it, so the rule fails once for the
response, whether or not the rule or the label is `required`, as its
[`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted) says. The error gives the
label, the column and the columns the response does have
([Reading CSV: what to expect](#reading-csv-what-to-expect)).

When a series is wrong without the label, mark the label `required`:

```yaml
labels:
  - name: server
    expression: td.name
    required: true    # a row without a name is an error, not an unlabelled series
```

A series that lacks a required label is a missing value of its metric,
handled by the metric's [`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted).

- `ignore` and `log` drop that one series and keep the rest; `fail` fails the
  probe with an error that names the label.
- The series is counted in `http_exporter_missing_keys_total` and, under
  `ignore` and `log`, in `http_exporter_rule_failures_total`.
- This applies whatever `required` and `error_handling.allow_missing_keys`
  say about the value.
- `required` applies to `expression` labels, and not to the python
  transform, whose labels come from its script.

## Reading CSV: what to expect

Spreadsheets, databases and scripts each write CSV in their own way. This
table shows what a `csv` rule does with the variants:

| The file | What happens | What to do |
| --- | --- | --- |
| Has a header line, and is read with `header: false` | The first line is a row of data like the others, so every rule fails on it, on every scrape: `value "used" is not a number`. | No setting skips a header line. Read the columns by name, or drop the row in a pre-script: `data = data[1:]`. |
| Lacks a column a rule names | The rule's value: `CSV column "used" is not in the response, whose columns are "Used", "Host"; column names are matched exactly`, a missing value of every row. A label: the rule fails, once, with `metric "used" label "zone": CSV column "zone" is not in the response, …`, and makes no series. | See below. |
| Has an empty cell in a column a rule names | A missing value of that row, `CSV column "used" is empty in row 3`, the rows counted from 1 without the header's line. A label read from it is left off that series. | `required: false` where that is expected. |
| Has rows shorter than the header | The columns a row lacks are empty in it, so missing values. | `required: false` where that is expected. |
| Has blank lines, or a last line without a line end | A blank line is no row, and the last line is read like the others. | Nothing. |
| Has a line of blanks | It is a row, missing every value. | `required: false`, or drop it in a pre-script. |
| Has comment lines, such as `# exported at 10:00`, or the annotation lines of InfluxDB's annotated CSV | Each is a row, or the header when it comes first. | `decoder.csv.comment: "#"`, which leaves them out. For InfluxDB, see [Querying InfluxDB](#querying-influxdb). |
| Ends its lines with a carriage return alone, as a spreadsheet's "CSV (Macintosh)" and some instruments do | Each is a line end, as LF and CRLF are, and a file may end some lines one way and some another. Inside a quoted field a carriage return is the field's text, and one with a line feed after it is read as the line feed alone. | Nothing. |
| Is tab-separated, with a field that starts with `"` | Quoting cannot be turned off: such a field is a quoted field and runs to its closing quote, over tabs and line ends, and one never closed fails the decode. A quote later in a field is text. | Write the quote doubled inside quotes, `"""big"" disk"`, or have the export put the field in quotes. |
| Has columns aligned with spaces | With `delimiter: " "` alone every space is a delimiter and the header fails as an unnamed column. | `trim_space: true`, which makes one delimiter of a run of spaces; an empty field is then written `""`. |
| Writes numbers for people: `1,5`, `85%`, `yes` | Text that is no number fails its rule. | [What counts as a number](METRICS.md#what-counts-as-a-number). |

**A column the response does not have** is one that no row has:

- with a header row, one that the header does not name;
- with `header: false`, a number past the end of the longest row;
- for the rows that a `pre_script` left, a key that none of them has.

A row that lacks a column that other rows have holds an empty cell there.

When the header lacks a column, look at the file, because nothing is wrong
with the rule. The usual causes are:

- the header was split by a delimiter other than `decoder.csv.delimiter`;
- the header is written `host, used` and read without `trim_space`, so the
  column is named ` used`;
- the name is in another letter case (`Used`);
- the file starts with a `sep=;` line, which is then the header;
- the file is in an encoding that nothing declares, so the names are not the
  text the rule has ([Character encodings](#character-encodings)).

The message lists the first twelve columns the response does have, in order
of their names. A name that is the rule's in another letter case or with
blanks around it comes first, so that a table of fifty columns shows it too.
The list shows which cause applies: one column named `host;used`, a name
with a blank before it, `Used`, or `sep=;`.

A missing column for a value is the rule's missing value, so
`required: false` silences it, whatever the cause. A missing column for a
label is not: the rule fails, required or not, because every series would
lack the label.

**Memory.** The rows of a CSV answer cost the memory of the cells their
lines hold. The empty cells of the columns a short row lacks are what a rule
and a script read there; they are not stored in every row. A header of
thousands of columns over lines of one field therefore costs what its bytes
do: a header of 2,000 columns over 2,000 lines of `1`, 15 kB in total,
decodes in under a megabyte. While it is scraped, the rows of a plain file
take several times its size, most for the shortest lines: about 23 times for
lines of one character, and 3.5 times for ten columns of a monitoring
export. This memory is used before `limits.max_metrics` is checked;
`max_response_bytes` is what bounds it.

**Pre-scripts.** A `pre_script` of a `csv` transform receives the rows and
must leave rows. `data` is a list in which each row is a dict keyed by the
header's names or, with `header: false`, a list of the row's fields. The
script may drop rows, change cells and add columns. Anything else left in
`data`, and a row that is neither a dict nor a list, fails the scrape with a
message that says what the script left ([Python](PYTHON.md#what-data-is)),
counted as a script error in `http_exporter_script_errors_total`.

## XML namespaces

In an XPath expression, a name without a prefix, such as `entry` or `@unit`,
matches what the document writes without a prefix. A name with a prefix,
such as `m:size`, is matched against the prefixes as the document writes
them. That works until the target picks another prefix for the same
namespace, and it cannot distinguish an `entry` in one default namespace
from an `entry` in another. It also fails in a document that binds two
prefixes to one namespace, where only one of the two matches.
`transform.namespaces` solves all three.

`transform.namespaces` maps prefixes of your choice to namespace URIs, for all
of the collector's XPath expressions, in metrics and labels alike. A prefixed
name then matches by the URI, whatever prefix the document uses for it, or
none:

```xml
<feed xmlns="http://www.w3.org/2005/Atom" xmlns:m="urn:example:metrics">
  <entry><title>db01</title><m:size m:unit="bytes">5120</m:size></entry>
</feed>
```

```yaml
  - name: feed_sizes
    request:
      type: http
    decoder:
      type: xml
    transform:
      type: xpath
      namespaces:
        a: http://www.w3.org/2005/Atom
        x: urn:example:metrics
    metrics:
      - name: entry_size
        expression: //a:entry/x:size      # a prefixed element
        labels:
          - name: unit
            expression: '@x:unit'         # a prefixed attribute
          - name: entry
            expression: ../a:title
```

```text
entry_size{entry="db01",unit="bytes"} 5120
```

`x` finds what the document writes as `m:`, and `a:entry` finds the `entry`
of the Atom namespace, which the document writes without a prefix, and no
other. Once `transform.namespaces` is set, the prefixes in the collector's
expressions are the map's own. A prefix it does not map, such as the
document's `m` here, is refused when the configuration loads, instead of
matching nothing on every scrape.

XPath has no default namespace, so an empty prefix is refused at load. Give
the document's default namespace a prefix too, as `a` above. Also refused are
a prefix that no expression can write, such as `a:b` or `1a`, and a URI with
blanks around it. A prefix mapped to an empty URI (`n: ""`) matches the names
that are in no namespace.

The prefix `xml` needs no mapping and accepts none. XML reserves it for
`http://www.w3.org/XML/1998/namespace`, which no document declares, so
`@xml:lang`, `../@xml:lang` and `//entry[@xml:lang='en']` work with or
without `transform.namespaces`, whatever the map holds for `xml`.

### Attribute labels

A label that is `@` and the name of one attribute of the node is read
directly from the node, by the name as the document writes it:

- **In XML**, a plain name (`@name`, `@data-id`: letters, digits, `_`, `.` and
  `-`, not starting with a digit, `.` or `-`) is always read this way. A
  prefixed name, `@m:unit`, is read this way too while `transform.namespaces`
  is not set: the prefix is then the document's own. With
  `transform.namespaces` set, a prefixed attribute is XPath: its prefix means
  what the map says (`@x:unit` above), and a prefix the map does not have,
  other than `xml`, is refused when the configuration loads.
- **In HTML**, which has no namespaces, any name works: `@xml:lang`,
  `@og:type`, `@v-on:click`, `@x-on:click.prevent`, `@:href`, `@@click` for
  the attribute `@click`, `@2x`. A colon is a character of the name, and
  `transform.namespaces` plays no part. An attribute of a parent is read the
  same way, `../@og:type`, also where the rule selects text nodes, as
  `//td/text()` does. So is an attribute to which HTML gives a namespace
  inside `svg` or `math`, such as `@xlink:href`. Names are as the HTML
  parser keeps them: in lower case, whatever the page wrote, except inside
  `svg` and `math`, where the parser keeps the capitals those languages
  have, as in `@viewBox`
  ([Reading HTML: what to expect](METRICS.md#reading-html-what-to-expect)). Deeper in
  an expression, XPath cannot express such a name; write
  `@*[name()='og:type']` there.

A name is everything after the `@`, provided it contains nothing XPath
treats as an operator: no `/`, `|`, `[`, `]`, `(`, `)`, `=`, `<`, `>`, `!`,
`+`, `*`, `,`, `$`, quote or blank. Anything else that starts with `@` is
XPath like every other label and is checked when the configuration loads:
`@id | @name` gives the first of two attributes that is present, and
`@state = 'ok'` gives `true` or `false`. A label that is neither a name nor
XPath, such as `@[attr]`, is refused at load.

- With `decoder.type` unset or `auto`, a label is accepted when either kind
  of document could read it. If the answer is then of the kind that cannot
  (XML, for a label like `@2x` or `@:href`, names only HTML can have), the
  label is not left off. The metric fails, as its
  [`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted) says, with a message
  that says which label cannot be read in which kind of document.
- Setting `transform.namespaces` declares that the collector reads XML. Its
  labels are then checked as with `decoder.type: xml`, even while the
  decoder is unset or `auto`. A prefix the map does not have, as in
  `@m:unit` or `../@m:kind`, is refused when the configuration loads, and so
  is a name only HTML can have. The error says to set `decoder.type: html`
  if the target answers HTML, where such a label is an attribute's name as
  written and `transform.namespaces` plays no part.
