# Exporter Specification — Decoders

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 6. Response format / decoder model

Supported decoder types MUST include:

```text
json
yaml
xml
csv
html
prometheus
text
graphite
ndjson
sse
logfmt
toml
ini
influx
none
auto
```

`auto` is optional but strongly recommended.

`none` MUST read no body: the document MUST be null — jq and yq rules read
`null`, with `$status` and `$headers` as for any decoder, and a Python
script's `data` MUST be `None` while `response.body` and `response.text`
are the body — and the decode MUST NOT fail, whatever the body holds, empty,
HTML, broken JSON or in an encoding the exporter does not know. The body
MUST NOT be converted to UTF-8 (§ 6.1a), so a debug report MUST name no
encoding it was converted from, and `decoder.charset` beside `none` MUST be
refused at load, naming the collector, the key and the decoder. `auto` MUST
never choose `none`.

Python is a transform, not a decoder. Supported transform types MUST include
`jq`, `yq`, `xpath`, `css`, `csv`, `regex`, `prometheus`, and `python`.
`transform.type` MUST be set on every collector: a collector without it, or
with any other value, MUST be rejected at startup naming the accepted types.
The decoder and transform types MUST each be listed once in the code, the list
validation and the JSON Schema both read.

`transform.labels`, `transform.remove_labels` and `transform.rename_labels`
MUST apply to every metric a collector produces, whatever its transform, after
its metric rules and in that order: add, remove, rename. The renames MUST be
made at once from the labels as they were before any of them, so they never
chain and the result does not depend on the order they are listed or walked in.
A `transform.labels` value MUST replace a label of the same name the series
has from a rule, a script or the target. A value written `""` MUST be the
label left out, as a key written `""` is the key left out (§ 24.3): it MUST
add no label — no `site=""` in an answer, in the OTLP export or in the count
`limits.max_labels_per_metric` is held to — and MUST NOT take away or change
a label of that name the series has. A value MAY hold `{{param_<name>}}`
placeholders, filled from the probe (§ 42.10c); one filled to nothing is a
value written `""`.
`transform.include`, `transform.exclude` and `transform.rename` pick and rename
the metrics a `prometheus` transform passes through, and apply only to one
without `metrics` rules. An entry of `include` or `exclude` is a regular
expression matched anywhere in the name the target gives a metric, before
`rename` and `metrics_prefix`. An entry that is the empty string, which
matches every name, and one that is nothing but blanks — text that
`strings.TrimSpace` leaves nothing of — which matches only the names that
hold them, MUST be refused at load, by the exporter and by the schemas
(§ 24.3): an entry of a list is not an optional key, so `""` there is not
the key left out. The error MUST name the collector and the key, quote an
entry of blanks, and say what an entry is and what to write: `'.*'` to match
every name, the key left out to filter nothing, and `'[ ]'` or `'\x20'`, in
single quotes, for a pattern that does mean a blank. Every other entry, and
every other transform setting, MUST get from the load what it got before
this rule.

The decoder MUST be chosen by `decoder.type`, the one key for it, and every
setting of a decoder MUST be beside it in the `decoder` block. `decoder.type` is optional and defaults to `auto`. When
it is omitted, the implementation MUST infer a deterministic response decoder from the transform
where possible: `regex` to text, `csv` to CSV, `css` to HTML, and `prometheus`
to Prometheus exposition, and a `graphite` collector to the `graphite`
decoder. jq/yq, XPath, and Python MAY use content detection
because they can operate on more than one response representation. If the
decoded response cannot be mapped to the selected transform, the exporter MUST
return a clear transform error. An explicit decoder remains available for
ambiguous or incorrectly labeled endpoints.

Which decoder's document each transform reads MUST be held in one table, read
by the scrape and by the load alike: `jq` and `yq` read `json`, `yaml`,
`graphite`, `ndjson`, `sse`, `logfmt`, `toml`, `ini`, `influx`, `binary`, `protobuf` and `none`; `regex` reads `text`; `csv` reads `csv`; `css` reads `html`;
`xpath` reads `xml` and `html`; `prometheus` reads `prometheus`; `python`
reads every decoder. An explicit `decoder.type` the collector's transform
does not read MUST be refused when the configuration loads, with a message
naming the collector, the decoder, the transform, the decoders that transform
reads and the transforms that read that decoder, since every scrape would
fail whatever the target answered. A `jq` or `yq` transform with a
`pre_script` MUST be exempt: its rules read the mapping or list the script
leaves, whatever was decoded (§ 16); for any other transform a `pre_script`
MUST NOT lift the check. A decoder left to each response (`auto`) MUST be
checked against the same table on the scrape. For a request type that reads
files (`localfile`, `sshfile`, `s3file`, `ftp`), a decoder left to each file
MUST also be checked at load, with the same exemption, against the decoder
the extension of the file the configuration names picks: the collector's
`request.path`, each of its `request.files` patterns, and a static target's
`request.path`, each on its own. The message MUST be the one an explicit
`decoder.type` gets, saying the decoder was chosen by the extension of that
key and naming its value. A name whose extension a placeholder or, in a
pattern, a glob character can change, and an extension that picks no decoder,
MUST be left to the scrape, as MUST a file a probe's `path` parameter names.
A collector whose answer is Prometheus text the exporter makes (jmx's
`format: jmx_exporter`, gcpmonitoring's `stackdriver_exporter` and
`prometheus`) MUST likewise, with `decoder.type` auto, be checked at load as
decoding with `prometheus`, the message naming the format and not advising
another `decoder.type`, which such a collector refuses. An `http` collector
sending `HEAD`, or a static target setting `request.method` HEAD, whose
`decoder.type` is `json` or `xml`, MUST be refused at load, since those
decoders fail on the empty body a HEAD answer has; a chain's and a FastCGI
collector's answer MUST NOT be so refused.

A setting that belongs to a decoder or a transform the collector does not
have MUST be refused at load rather than ignored, naming the setting and the
decoder or transform the collector has: `transform.script` without a `python`
transform; `transform.libraries` on a collector with neither a `python` transform nor a `pre_script`; `decoder.csv` on a
collector whose decoder is neither `csv` nor `auto`; `transform.namespaces`
without an `xpath` transform; and `decoder.graphite` as § 15a says.

Where the transform implies no decoder and `decoder.type` is left unset, each
response MUST be decoded by its `Content-Type` header for `http`, by its file
extension for `localfile`, and by its content when those do not say, where an
HTML doctype or `<html>` root element, in any case, within the first KiB after
whitespace, comments and an XML declaration, MUST be recognised as HTML before
other markup is taken for XML, and a body whose every line other than blank and `#`
lines is `<path> <number> <number>`, with some path holding a dot or a `;`
and none a brace or quote, MUST be recognised as carbon lines, after JSON,
HTML and XML and before text. A body that starts with `{` or `[` MUST be
taken for JSON when it is one JSON value none of whose numbers lies beyond a
64-bit float (`1e400`), and for what else it may be otherwise; a body so
taken for JSON MUST be read once, the decoder returning what the detection
made of it rather than reading the body a second time. A local file ending
in `.graphite` or `.carbon` MUST be given the Content-Type `text/x-graphite`,
which MUST select the `graphite` decoder; one ending in `.ndjson` or `.jsonl`
MUST be given `application/x-ndjson`, and one ending in `.toml`
`application/toml`. `application/x-ndjson` and `application/jsonl` MUST
select the `ndjson` decoder and `application/toml` the `toml` decoder. No
content MUST be taken for NDJSON, logfmt, TOML, INI or InfluxDB line
protocol, and no Content-Type or extension for logfmt, INI or InfluxDB line
protocol: those three MUST be read only by an explicit `decoder.type`. Such a
collector MUST be reported as a configuration warning, naming it and how it
decodes, at startup, on every reload and in the `--dry-run` report; it MUST NOT
fail the load. An explicit `decoder.type`, `auto` included, MUST NOT be
warned about.

The `decoder` block is optional. CSV decoding MUST use a header row by
default when `decoder.csv.header` is omitted. The `decoder.csv` block is only
needed for non-default CSV options such as a custom delimiter, trimming, or a
headerless response. Omitting it MUST NOT weaken validation:
decode failures and transform/input incompatibilities remain collector-level
errors controlled by `error_handling`; `metric.error_mode` applies after a
response has been decoded and an individual metric is being extracted.

### 6.0b The binary decoder

`decoder.type: binary` MUST read a body by `decoder.binary`, its fields in
order, into a mapping of each field's name to its value, for `jq`, `yq` and
`python` alone; `auto` MUST never choose it, and no charset MUST be applied
to the body it reads.

- A field MUST start at its `offset`, from 0 at the start of the body, or
  else at the byte after the field before it. `u8` to `u64` and `i8` to
  `i64` MUST be read as unsigned and two's complement integers of their
  size, `f32` and `f64` as IEEE 754 floats, in the field's `byte_order`, or
  the layout's, `big` when neither is written; an integer MUST be an int of
  the document, but a `u64` past what an int holds, which MUST be a float.
  With `count` the field MUST be a list of that many values read one after
  another. `string` MUST be `length` bytes and `cstring` the bytes up to a
  NUL, within `length` bytes when it is written, the NUL read and not kept,
  each byte that is no UTF-8 read as U+FFFD; `skip` MUST pass `length`
  bytes over and be in no document. Bytes after the last field MUST be left
  unread.
- A field that runs past the end of the body, and a `cstring` whose NUL does
  not come within the body or its `length`, MUST fail the decode naming the
  field, quoted, the byte it starts at and the bytes the body has.
- At load MUST be refused: `decoder.binary` beside another decoder, or with
  the decoder left to the response; the decoder with no field, with more than
  1,000, or with a transform other than `jq`, `yq` and `python`; a
  `byte_order` other than `big` and `little`; a field of another type, of no
  name but a `skip`, a `skip` with a name, a name another field has, a
  negative `offset`, `count` or `length`, a `count` above 65,536 or on a
  `string`, `cstring` or `skip`, a `string` or `skip` without `length`, and a
  number with one.

### 6.0c The protobuf decoder

`decoder.type: protobuf` MUST read a body as one message of the type
`decoder.protobuf.message` names, described by `proto_files`, with
`proto_import_paths`, or by `protoset_file`, each read as a `grpc` request's
are, and MUST hand on the JSON a `grpc` answer is written as: fields by
their names in the `.proto` file, unset fields with their zero values. It
is for `jq`, `yq` and `python` alone; `auto` MUST never choose it, and no
charset MUST be applied to the body it reads.

- A body that is not the message MUST fail the decode, naming the message.
- A `google.protobuf.Any` MUST be written as the message it carries, with its
  `@type`, its type looked up in the files the collector names and then among
  the types built into the exporter; a type in neither MUST fail the decode,
  naming it. A value the JSON mapping has no form for MUST be written as a
  `grpc` answer's is ([§ 9a](GRPC.md#9a-grpc-answers-as-json)).
- At load MUST be refused: `decoder.protobuf` beside another decoder, or
  with the decoder left to the response; the decoder without `message`,
  without a file, with both `protoset_file` and `proto_files` or
  `proto_import_paths`, with an empty entry of either list, or with a
  transform other than `jq`, `yq` and `python`; files that cannot be read
  or compiled; and a `message` that is not a message of them. The files
  MUST NOT be read by a load that reads no descriptor file.
- The files MUST be watched as a `grpc` collector's descriptor files are,
  and read again when one changed.
- A build without the `grpc` request type MUST NOT link the libraries that
  read descriptors, and MUST refuse the decoder at load, saying it comes
  with that type.
- A collector written on the Collectors page that names the decoder's files MUST
  be refused before it is checked, as one that names a file in its request
  is (§ 42.17).

### 6.0a NDJSON, logfmt, TOML and INI

The `ndjson`, `logfmt`, `toml` and `ini` decoders MUST make the values the
`json` decoder makes — mappings with text keys, lists, text, whole numbers,
floats, booleans and null — so that `jq` and `yq` read them as JSON, and a
Python script is handed them as it is handed JSON (§ 16). Each MUST fail the
decode over what it cannot read, naming the line, as a position that is no
part of what the failure is recognised by, and MUST quote no more of a value
of the body than its first 64 bytes and its length, as every decoder's error
does (§ 6.1a).

- `ndjson`: the document MUST be the list of the values of the body's lines,
  in their order, a line being what lies between two line feeds. A line of
  nothing but JSON whitespace MUST be passed over, and a body of no value
  MUST be the empty list. Each other line MUST be one value read as the
  `json` decoder reads a body, its numbers made alike, with nothing but
  whitespace after it on the line; a line that is no value, that goes on
  after its value, or that ends inside it MUST fail the decode naming the
  line, and the column where there is one, counted in the whole body. The
  list MUST count as the outermost level, so a line's value nests
  `MaxDepth - 1` deep at most.
- `logfmt`: the document MUST be the list of the records, one for each line
  that holds a pair, in their order. A line MUST be read as
  `github.com/go-logfmt/logfmt` reads one: pairs separated by bytes up to and
  including the space; a key a run of bytes above the space other than `=`
  and `"`; a value a run of the same bytes, or a double-quoted string with the
  escapes of a JSON string and no raw control character. A record MUST map
  each key to its value as text, a key written without `=` to null and a key
  written with `=` and nothing after it to the empty string. Of a key written
  twice on one line the later MUST be kept. A line of nothing but blanks and
  control characters MUST be passed over; any other mistake MUST fail the
  decode naming the line, the column and the byte, and no more of the body.
  The exporter MUST NOT depend on a logfmt module for this.
- `toml`: the document MUST be read with `github.com/BurntSushi/toml`:
  tables as mappings, arrays and arrays of tables as lists, integers as whole
  numbers, floats as floats, `nan` and `inf` included, and a date or time as
  its text — an offset date-time in RFC 3339 with the fraction it was written
  with, a local date-time as `YYYY-MM-DDTHH:MM:SS` with its fraction, a local
  date as `YYYY-MM-DD`, a local time as `HH:MM:SS` with its fraction. Before
  the library reads the body, a body whose arrays and inline tables nest
  deeper than `MaxDepth`, or one with a value named by more than 16 parts,
  counting those of its table header, of its dotted key and of the keys of
  the inline tables around it, MUST be refused naming the line: the library
  parses nested brackets by recursion and costs the square of a key's parts
  for each key. The scan that keeps these bounds MUST pass over the byte
  order mark the library passes over itself (UTF-8, UTF-16LE or UTF-16BE),
  after the one taken off the response, and where it cannot follow the body
  it MUST refuse it naming the line, and MUST NOT hand the library a body it
  has not scanned to its end. A document whose tables and arrays together
  nest deeper than `MaxDepth` MUST be refused too. An error of the library MUST be its message
  after the line it names, without the last key it read, and a message past
  256 bytes MUST be cut there with its length.
- `ini`: the document MUST be a mapping of each section's name to the mapping
  of its keys to their values, as text, and of each key written before the
  first section to its value. A line MUST end at a line feed, at carriage
  returns before one and at a carriage return alone, and MUST be read without
  the spaces and tabs around it; an empty line and one starting with `;` or
  `#` MUST be passed over, a comment being only a whole line. `[name]` MUST
  start a section, may be followed by a comment and nothing else, and MUST
  name it by the text between the brackets without the blanks around it,
  which MUST NOT be empty; a dotted name MUST be one name. A section written
  twice MUST be one section. Any other line MUST be a key and its value split
  at the first `=` or `:`, each without the blanks around it; the key MUST NOT
  be empty, and the value MUST be taken as written, quotes included. Of a key
  written twice in one section the later MUST be kept. A key before the first
  section and a section of the same name MUST fail the decode naming both
  lines, and so MUST any line that is none of these.

### 6.0b Server-sent events

The `sse` decoder MUST read a body as the HTML standard reads an event
stream: lines ended by CRLF, LF or CR, a leading byte order mark passed over.
Its document MUST be the list of the events, in their order, each a mapping of
`event` (`message` when none is named), `id` (the last one given, `""` for
none), `data` (the data lines joined with a line feed) and `json` (the data
read as the `json` decoder reads a body, null when it is not JSON). A comment,
an event without data and one the body ends inside MUST be left out, and a
body without an event MUST be the empty list. `auto` MUST select it for
`text/event-stream` and for no content.

### 6.0d The influx decoder

The `influx` decoder MUST read InfluxDB line protocol, a point a line, as
InfluxDB's own parser reads it, and MUST NOT depend on a module of
InfluxDB's for it. It MUST be chosen by `decoder.type` alone, never by
`auto`.

- The document MUST be the list of the points in the order of their lines,
  each a mapping of `measurement`, text; `tags`, a mapping of text to text,
  empty for a point without tags; `fields`, a mapping of each field's key to
  its value; and `timestamp`.
- A line of nothing but blanks and a line that starts with `#` MUST be
  passed over. A line MUST end at a line feed, a carriage return before it
  dropped, but for a line feed inside a quoted field value, which is part of
  the value.
- In a measurement `\,` and a backslash before a blank, and in a tag's key,
  a tag's value and a field's key those and `\=`, MUST be read as the
  character after the backslash; any other backslash is itself.
- A field's value MUST be read by how it is written: a number as a float,
  which MUST be finite and MUST NOT be written as a name such as `NaN`; a
  whole number and `i` as a 64-bit integer; a whole number and `u` as an
  unsigned 64-bit integer; `t`, `T`, `true`, `True`, `TRUE`, `f`, `F`,
  `false`, `False` and `FALSE` as a boolean; and text in double quotes as
  text, `\"` and `\\` in it a quote and a backslash. An integer MUST keep
  every digit, as a whole number of the `json` decoder does.
- The timestamp MUST be the whole number the line writes, within 64 bits,
  as it is written, with no precision assumed, and `null` for a point
  without one.
- A key written twice in a point's tags or in its fields MUST keep the
  later value.
- Any other line MUST fail the decode naming the line, the column and what
  was expected there, and no more of the body.

### 6.1 Auto detection

When `format: auto` is used, determine format using, in order:

1. Explicit configuration where present.
2. HTTP `Content-Type`.
3. Content inspection for ambiguous `text/plain` responses.

Examples:

```text
application/json          -> json
application/yaml          -> yaml
text/yaml                 -> yaml
application/xml           -> xml
text/xml                  -> xml
text/csv                  -> csv
text/html                 -> html
text/plain                -> text
text/plain; version=0.0.4 -> potentially prometheus
application/openmetrics-text -> prometheus, read as OpenMetrics (§ 14.1)
application/x-ndjson      -> ndjson
application/jsonl         -> ndjson
text/event-stream         -> sse
application/toml          -> toml
```

The type MUST be compared without its parameters and in any case; a type
ending in `+json` is JSON, and one ending in `+yaml`, `application/x-yaml`
and `text/x-yaml` are YAML. Only `text/csv`
names CSV: a body of any other type — `application/csv` and
`text/tab-separated-values` among them — or of none MUST be read by its
content, and no content is taken for CSV, since nothing in a CSV body tells
it from text. Such a body is text to a transform that reads what the decoder
gives it, and CSV to a `csv` transform, which names its decoder itself. The
documentation MUST tabulate the types, and the extensions of a `localfile`
file (§ 5.1), that name each decoder.

Ambiguous formats SHOULD be rejected or require explicit configuration rather than guessed incorrectly.

### 6.1a Character encodings

A response MUST be converted to UTF-8 before its format is detected or it is
decoded, from the first of: a byte order mark (UTF-8, UTF-16LE, UTF-16BE),
which MUST be removed; the collector's `decoder.charset`; the `charset`
parameter of `Content-Type`; and, only when none of those named one, what the
document declares in itself: for a document decoded as XML, the encoding of
its XML declaration; for a document decoded as HTML, a `<meta>` in its first
1024 bytes and, when no `<meta>` there declares an encoding, the encoding of
an XML declaration the document starts with, as the WHATWG HTML standard
orders them. An XML declaration and a `<meta>` of one HTML document that
disagree MUST be read as the `<meta>` says. The XML declaration of a document
decoded as HTML MUST stand at the first byte of the document: after
whitespace or anything else it MUST declare nothing. A document decoded by
any other decoder declares nothing.

A `<meta>` MUST be found as the WHATWG HTML standard's prescan ("prescan a
byte stream to determine its encoding") finds it: a comment MUST be passed
over; only a `<meta` tag counts, with a `charset` attribute, or with a
`content` attribute from which the standard's "extracting a character
encoding from a meta element" yields a name together with an `http-equiv`
attribute whose value is `content-type`; attribute names and that value MUST
be matched in any case, values MAY be quoted either way or bare, with
whitespace around `=`, and the first attribute of a name is the one that
counts; a `charset` attribute MUST be taken over a `content`; a `content`
without `http-equiv="content-type"` MUST declare nothing; every other tag
MUST be passed over with its attributes; and the first `<meta>` that
declares an encoding MUST be the one read. A declaration that is not whole
within the first 1024 bytes MUST declare nothing. As in the prescan, a
`<meta>` naming what is no encoding's name — the name is the whole value of
the attribute, so the `utf-8/` of `<meta charset=utf-8/>` is none — MUST be
passed over, the next `<meta>` being looked at, and the XML declaration of a
document decoded as HTML naming no encoding MUST declare nothing: neither
MUST fail the scrape. The documentation MUST say what this makes of a page
in a legacy encoding whose `<meta>` is written that way.

The `charset` parameter of a `Content-Type` that is not well formed MUST
still be read: the first `charset` parameter, its name in any case and its
value quoted or a bare token, among the `;`-separated parameters of the first
of the header's comma-separated values. A header that does not start with a
type and a subtype, and a `charset` whose value is empty, is no token or
opens a quote that nothing closes, MUST name nothing, without an error.

Encoding names MUST be looked up as the WHATWG Encoding Standard defines
them. As the WHATWG HTML prescan does, a `<meta>`, and likewise the XML
declaration of a document decoded as HTML, naming UTF-16 (`utf-16`,
`utf-16le`, `utf-16be`) MUST be read as UTF-8 and one naming `x-user-defined`
as `windows-1252`; a byte order mark, `decoder.charset` and the
`Content-Type` header MUST be taken as they say. An unknown
`decoder.charset` MUST fail to load; an unknown name in the `Content-Type`
header, or in the XML declaration of a document decoded as XML, MUST fail the
`decode` stage naming it. The converted body MUST be what decoders, transforms
and Python scripts see, with `charset=utf-8` in its `Content-Type` — in one
that is not well formed, in the place of the `charset` value that was read,
the rest of the header kept — and an XML declaration naming another encoding
MUST be rewritten to UTF-8 so the XML parser does not convert it again.
Converting MUST NOT change the bytes of the body that was fetched: a debug
report (§ 42.17) shows them.

After every transform, label values and help texts that are not valid UTF-8
MUST have their invalid bytes replaced with U+FFFD rather than failing the
scrape, since Prometheus refuses a whole scrape over one of them. Each value
repaired MUST be counted in `http_exporter_invalid_utf8_total` for the
collector, and a probe that repaired any MUST log a warning with the count and
the first metric (`first_metric`, a name past 200 bytes by its first 200 and
its length, as below), suggesting `decoder.charset`. A label map a transform
shares among metrics MUST NOT be changed in place.

A decoder names what it could not read with that part of the body — a token
that is no number, a name written twice, an element that was not closed, a
line that is no carbon line — which is the target's to make as long as the
body, and the error is logged as one line, answered to the scraper and shown
in a debug report. So an error in the exporter's own words MUST show no more
of a value of the body than its first 64 bytes, the cut between two
characters, followed by the value's length, as a value is quoted in any
error (§ 18.1), and MUST then say what it said after the value, which is
what is wrong and what to change: `expected float as value, got
"aaaa..."... (1000000 bytes)`, `label value "aaaa..."... (1000000 bytes)
contains unescaped new-line`, `"a b c d aaaa..."... (1000008 bytes) has 5
fields; want <path> <value> <timestamp>`. A value of 64 bytes or fewer MUST
read exactly as it did: quoted as Go quotes a text, or as it is where the
message writes a name without quotes, and a name written so is cut alike,
its length after its start. This holds for every such error that shows a
value (a JSON error names one character, and a YAML error, worded as the
YAML library words it, holds a part of the document by the rules of § 10):

- of the Prometheus and OpenMetrics parser (§ 14.1), a metric's name, a
  label's name and value, a sample's value and timestamp, what follows a
  timestamp, a metric's type and a help text; where an error names a
  histogram or summary series by its labels (`the histogram
  name{label="value"}`), the family's name and each label's name and value
  are cut by themselves;
- of the Graphite decoder (§ 15a), a carbon line, its value and its
  timestamp, a series' name and a tag, and a point of the render API that is
  no `[value, timestamp]`, which is shown as it was, `[x 1]`, by the first 64
  bytes of that;
- of the CSV decoder (§ 13), a column the header names twice;
- the name of an encoding that is none, from `decoder.charset`, a
  `Content-Type` or an XML declaration;
- the report of the first line a decoder left out of a body it decoded: a
  carbon line that is skipped, and the sample and its family of a sample
  line of an exposition that is left out, which is logged as a warning and
  remembered as a failure is.

The names the XML parser writes into its errors MUST be cut alike, each to
its first 64 bytes and its length, in the library's words and with what the
library says after the name: an element's (`unexpected end element </name>`,
`element <name> closed by </name>`, `invalid characters between </name and
>`), a name space prefix's (`element <name> in space prefix closed by
</name> in space prefix`, `xmlquery: invalid XML document, namespace prefix
is missing`), an entity's (`invalid character entity &name;`, with ` (no
semicolon)`), a name that is none (`invalid XML name: name`), and the
version and the encoding of the XML declaration (`xml: unsupported version
"1.1"; only version 1.0 is supported`, `xml: opening charset "name":
unsupported charset: "name"`). The names are read from the library's text in
the forms the library writes them in and nowhere else, a text of a form to
its last byte and of the first form it reads as; an error in none of the
forms, and one whose names are all within 64 bytes, MUST be the library's
own, untouched. The error with a name cut MUST be a new one that holds
neither the long text nor the library's error.

No text of the size of the value MUST be made to refuse it: the value is
neither quoted nor formatted whole and then cut, and the error MUST hold
nothing of the body but the bytes it shows. Decoding a body that decodes MUST
cost what it cost. The failure MUST be recognised (§ 25.1) by the error's
text with the mark in place of each such length, so the same mistake with a
longer or a shorter value that starts the same is the same failure, and one
whose value starts otherwise another; a value of 64 bytes or fewer is part of
what the failure is, as it was.

As the last resort, the error of a body that cannot be decoded MUST be no
longer than 2,000 bytes, whichever decoder read the body and whatever it
holds; no error of the exporter's own decoders may reach that bound for one
long value, and what does is an error long by many values, as a series named
by a hundred labels, or a library's text of a form that is not known. A
longer error MUST be cut to its start and end with the length it had (`...
(6400 bytes)`), 2,000 bytes together, the cut between two characters; one
within the bound MUST be the decoder's own error, untouched. The text the
failure is
recognised by (§ 25.1) MUST be bounded alike, cut where it is itself over
2,000 bytes whatever the error's length, with the mark in place of the
length. The cut error MUST NOT hold the text it was cut from, nor the error
that held it, so that whoever keeps the error, as the failure log keeps what
it is recognised by, keeps no more than that; that the error is a limit that
was exceeded (§ 20) MUST be kept, and what else it was to `errors.As` MAY be
lost. The error a decoder reports of the first line it left out of a body it
decoded MUST be bounded alike.

The bound is that of every failure, not of a decode's alone. The error of
every stage a probe or a static target's scrape can fail at — the fetch,
whatever its request type, and the status it found; the target policy's
refusal; the transform, each of its rules and its scripts; the validation;
each stage a file of a directory is left out at; and the stages of a static
target's scrape before its trip — MUST be no longer than 2,000 bytes where
the trip reports it: in the answer to the scraper, which is that error after
what the answer always wrote around it (the collector and the stage, or the
JSON object of a rule under `error_mode: fail`); in the `error` of every log
line; in a debug report, in each line that names the failure and in how each
request ended; in the first failure a rule is reported with (§ 25); and in
the text the failure log remembers the failure by (§ 25.1), which MUST be no
longer whoever reports the failure. It MUST be bounded as a decode error is:
one within the bound MUST be the stage's own error, untouched, made at no
cost but the reading of its text and of what it is recognised by; a longer
one MUST be cut to its start and its length, recognised by the start of what
it was recognised by and the mark, and MUST NOT hold the error it was cut
from, of which it keeps what kind of failure it was (§ 20: a limit exceeded,
a value missing, a script that failed). What an error is to the trip — a
refusal, a credential refused, a rule's failure under `fail`, a deadline —
MUST be read before it is cut. A trip that ran out of its budget MUST still
say so, after the bounded error. The text of a panic a probe or a scrape
recovered from MUST be bounded alike in a debug report and in the log; its
stack is logged as it was. A probe that panicked MUST be answered `500` with
the fixed text `probe failed: the scrape panicked; the exporter's log has the
panic`, never the panic's text (a collector with `report_failures` MUST answer
it `200` with success `0` and the stage `panic`, § 19.5): its caller keeps the answer as the scrape's
error, out of the exporter's hands, and a panic says whatever its code had at
hand, a target's URL with its password as much as anything.

A panic MUST be the failure of its trip alone wherever in the trip it is
raised, and MUST NOT end the exporter. A fetch that runs part of its work on
goroutines of its own — the servers of an `ntp` scrape, the addresses of an
`icmp` scrape and the reader of its socket, the ports of a `tcp` check, the
requests of a `kubernetes` scrape, the read of a file or a directory and
the run of a command over SSH, which a deadline may leave behind, a login
and a gRPC reflection question shared by
the requests waiting for them — MUST recover a panic of each, log it once with
the stack of the goroutine it was raised on, and raise it on the trip's own
goroutine, where it is answered and counted as any panic of the trip is. A
panic of a login or of a reflection question MUST be the error of every
request that waited for it.

That bound loses what an error says after a long part, so where an error of
those stages says why after a part the target, the scraper or a script can
make as long as a response, the part MUST be shown by its start and its
length, as a decoder shows a value, and the error MUST go on as it did:

- a URL the error of an HTTP request quotes (`Get "<URL>": <reason>`), and
  the same URL where the refusal of a redirect writes it again, by its first
  512 bytes, the cut between two characters, with its credentials withheld
  as they were;
- the name of a metric or of a label the validation quotes, by its first 200
  bytes, the default `limits.max_metric_name_length` and
  `limits.max_label_name_length`, quoted, with its length after the quotes;
- a script's error and what its interpreter wrote to stderr, as § 16.7 says
  of them;
- the metrics of a directory's file that clash in type with another file's,
  named while their clashes are within 1,200 bytes together, the rest
  counted (`...; and 4983 more: a metric has one type across the
  directory's files`).

Each such length and count MUST be the mark in what the failure is
recognised by, and an error none of whose parts is over its bound MUST be
the error it was, to the letter, at the cost it had.

The name of a metric has one rule wherever it is shown. A log line that names
a metric in an attribute whose name the target or a script chose — the
`first_metric` of the warning of repaired UTF-8, which is logged before the
set is validated, when the name is as long as the response; the `metric` and
the `clashes_with` of a static target's metric left out of the static targets
endpoint and the `metric` of its return (§ 42.14a); the `metric` of a name an
OTLP export had as two kinds, and the `metric`, `prometheus_name` and
`left_out_prometheus_name` of one it had for two Prometheus names (§ 42.1),
whose names are as long as a raised
`limits.max_metric_name_length` lets them be — MUST show a name longer than
200 bytes by its first 200 bytes, the cut between two characters, followed by
`... (N bytes)` with the length of the whole name, as the error shows it
without the error's quotes, and MUST NOT hold the name it was cut from; a name
of 200 bytes or fewer MUST be the attribute's value as it was, the line the
same to the byte. What such a failure is remembered by (§ 25.1) MUST NOT
change with the cut: the warning of repaired UTF-8 is its collector's, its
address's and its file's whatever its first metric, so another first metric is
the same failure again, and a metric left out of the endpoint or exported as
one kind of two is remembered under its whole name, so two names that are the
same for 200 bytes are two failures.

---

## 7. Common internal data model

All decoders MUST ultimately produce a common representation.

Recommended Go types:

```go
type MetricType string

const (
    GaugeMetricType     MetricType = "gauge"
    CounterMetricType   MetricType = "counter"
    HistogramMetricType MetricType = "histogram"
    SummaryMetricType   MetricType = "summary"
    UntypedMetricType   MetricType = "untyped"
)

type Metric struct {
    Name      string
    Help      string
    Type      MetricType
    Value     float64
    Labels    map[string]string
    Timestamp *int64
}

type MetricSet struct {
    Metrics []Metric
}
```

The exact internal representation may be improved during implementation, but the following properties are mandatory:

- Metric name
- Metric type
- Numeric value
- Labels
- Optional help text
- Optional timestamp

For native Prometheus input, preserve supported metric metadata where possible.

These types, and the configuration types, MUST live in one package that
imports no other package of the exporter (`internal/model`), so every stage can
share them.

## 7.1 Source layout

The root package MUST hold only the command line and the `--dry-run` report,
with their own tests. The tests that check the repository as a whole — the
documentation, the chart, the workflows, the Dockerfile, the committed schemas
and the examples — MUST live in `test/repository`, a package of tests only. The
rest MUST live under
`internal/`, in packages layered so that each imports only packages before it in
this order, without cycles:

1. `hook`: the package variables that tests set, a clock or a file system
   call, read and set atomically (`hook.Var`), since work that outlives a
   test may read one while another test sets it. It imports no other
   package of the exporter.
2. `allocapi`: what the target allocator and an exporter in allocator mode
   say to each other (§ 42.14d).
3. `model`: the shared data types.
4. `redact`: what withholds the credentials of a URL, a header, an error or
   a text wherever one is shown. It imports no other package of the
   exporter.
5. `schemarule`: the building blocks of the configuration schema's rules,
   which the request types and `config` share. It imports no other package
   of the exporter.
6. `pagekit`: what the HTML pages of the exporter and of the target
   allocator share: the stylesheet, the theme, the icon, the refresh
   controls and how a duration, a rate and a share are written. It imports
   no other package of the exporter, so the request types' own pages may use
   it.
7. `statusviews`: what the pages of the chained collectors and of the
   request types share, which the exporter shows for itself and the target
   allocator for every exporter: the chain's diagram, the tables, and how a
   long text is folded.
8. `webguard`: where a browser's request comes from, which the exporter
   and the target allocator both check: a page of another site
   (`Sec-Fetch-Site`, or `Origin` over plain HTTP), and a `Host` that DNS
   rebinding could have pointed at them (§ 42.5). It imports no other
   package of the exporter.
9. `kubeapi`: listing objects from a Kubernetes API server, which the
   `kubernetes` request type and the target allocator share.
10. `expr`: expression compilation and its caches.
11. `fetch`: the registry of the request types, the `http` type, probe
    parameters and transports, and, in packages within it, the other request
    types (`internal/fetch/<name>`, which import `fetch`) and what only some
    of them share (`mailauth`, `ber`, `filesource`, `sshclient`), and the
    FastCGI client `fetch` itself imports (`fastcgi`).
12. `requesttypes`: the request types of a build, one file a type under its
    build constraint, each importing the type's package (§ 5.1).
13. `discovery`: what the target allocator and the exporter's static target
    file share of discovering targets: every kind of source, and the names,
    targets and labels a `discovered_targets` entry makes of what a source
    found; and, in `discovery/rules`, the opt-in discovery rules, which
    `config` imports under the `discovery_rules` build tag alone (§ 42.14f).
14. `decode`: response decoding and charset conversion.
15. `transform`: transforms, metric rules and the Python worker pool.
16. `config`: loading, validating and reloading the configuration and target
    files, and their schemas.
17. `allocclient`: the exporter's client of the target allocator (§ 42.14e).
18. `exporter`: the HTTP server, the probe pipeline, self-metrics, static
    targets and OTLP export.
19. `allocator`: the target allocator (§ 42.14d).
20. `healthcheck`: `--healthcheck`, which the exporter's command line and
    the target allocator's share (§ 30). It imports `hook` alone.
21. `oneshot`: what the same two command lines share for the flags that do
    one thing and exit, such as `--print-schema` (§ 30). It imports no other
    package of the exporter.

The target allocator's command line MUST live in `cmd/pue-allocator`, and
nothing else of it there.

`internal/grpctest` and `internal/sshtest`, the stand-in gRPC and SSH
servers of the `grpc` and `sshfile` tests, MUST NOT be imported outside tests;
since only tests import them, no build links them, and they carry no build
constraint, as the type packages whose tests use them carry none.
`internal/fetch/fetchtest`, what the tests of the request types share of
`fetch`, MUST NOT be imported outside tests either. `internal/sqltest`, the
stand-in database of the `sql` tests, `internal/kubetest`, the stand-in
Kubernetes API server of the `kubernetes` and `internal/kubeapi` tests,
`internal/redistest`, the stand-in Redis server of the `redis` tests, and
`internal/ldaptest`, the stand-in LDAP server of the `ldap` tests, MUST
NOT be imported outside tests and MUST import nothing but the standard
library. `internal/testutil` MAY hold
helpers shared by the tests of several packages, the stand-in server of the
`tcp` tests among them, which MUST import nothing but the standard library,
and MUST NOT be imported outside tests; nor may the package within it,
`internal/testutil/alloctest`, the tests' measure of allocations (§ 34), which
MUST NOT import a package of the module, so that the tests of every package,
`model` included, can use it.

A probe and a static target's scrape MUST make their trip to the target —
fetch, decode, transform, validate, with the collector's `error_handling` —
through one shared function, so the two cannot drift apart; only what
surrounds the trip differs (waiting for or refusing a concurrency slot, the
probe's time budget, and where the result goes). Its failures are logged
under each caller's own messages and failure-log key (§ 25.1).

The binary MUST still be built from the
repository root (`go build .`), and `-X main.version` MUST still set the version
it reports.

---

## 8. Decoder interface

Use an interface similar to:

```go
type Decoder interface {
    Decode(ctx context.Context, response *HTTPResponse) (*MetricSet, error)
}
```

Or, if transformation is intentionally separated internally:

```go
type Decoder interface {
    Decode(ctx context.Context, response *HTTPResponse) (any, error)
}

type Transformer interface {
    Transform(ctx context.Context, input any) (*MetricSet, error)
}
```

The preferred architecture is composable:

```text
HTTP Response
    -> Decoder
    -> Optional Transformer
    -> MetricSet
```

Do not hardcode decoder-specific logic in the Prometheus emitter.

---

# 9. JSON decoder

The JSON decoder MUST:

- Parse JSON safely.
- Detect malformed JSON, and say where it is malformed: what is wrong, and
  the line and column of the byte that cannot be there.
- Refuse anything but whitespace after the value, such as NDJSON's second
  record, saying NDJSON is not supported, rather than dropping it.
- Read arrays and objects nested 10,000 deep, and refuse a document nested
  deeper, saying so with the line and column where it is. That depth is the
  one limit on how deep the lists and mappings of a decoded value nest,
  whichever decoder made it: a response of any format MUST decode into a
  value nested no deeper, and one that would nest deeper MUST be refused when
  it is decoded, saying so (§ 10 for YAML; the other formats decode into
  values a few levels deep, or into text). The limit MUST be stated once,
  with the decoders; what depends on how deep a decoded value nests (§ 16.7)
  MUST take it from there, and MUST NOT state a limit of its own beside it.
- Read a whole number of more than 4,096 digits, sign included, as its text,
  every digit kept, rather than as a number: reading that many digits as an
  integer takes time growing with the square of their count, which a body
  within the size limit could spend seconds on with no deadline to stop it. A
  pre-script's result MUST be read by the same rule.
- Provide decoded data to the transformation layer.
- Support jq transformations.
- Support simple metric extraction without jq if practical.

When a jq metric expression emits multiple values, each value becomes one
metric sample. An expression label that emits the same number of values is
paired with those samples by array index. A scalar expression label is reused
for every sample. Missing or null metric values are handled according to the
metric's `error_mode` and the collector's missing-key policy.

Example:

```yaml
- name: application_json
  decoder:
    type: json

  transform:
    type: jq
  metrics:
    - name: application_requests_total
      description: Total application requests
      type: counter
      error_mode: log
      expression: '.requests'
      labels:
        - name: environment
          expression: '.environment'
```

---

# 9a. gRPC answers as JSON

In the `grpc` request type's specification,
[GRPC.md](GRPC.md#9a-grpc-answers-as-json).

---

# 10. YAML decoder

The YAML decoder MUST:

- Parse YAML safely.
- Support YAML documents commonly returned by HTTP APIs.
- Refuse a stream of more than one document, naming the setting that reads
  one, rather than dropping all but the first; a leading `---`, and
  an empty document after the first, as a trailing `---` makes, are not a
  second document.
- With `decoder.yaml.documents: list`, decode the body into the list of its
  documents, in their order, whether it holds several, one or none: a
  document that holds nothing is none of them, one written `null` is a null
  among them, and each MUST be decoded, bounded and refused as the one
  document of a body is. `documents` MUST be `one`, the default, or `list`,
  and MUST be refused at load for a collector whose decoder is neither
  `yaml` nor chosen per response.
- Keep a scalar YAML reads as a timestamp, such as `2024-06-01`, as the text
  it was written as, and an integer beyond int64 as an integer, so jq and
  labels can use both. A whole number written as digits alone, with a sign
  or none, MUST decode into what the JSON decoder makes of the same digits,
  whatever their count: beyond 64 bits it MUST NOT become a float, which
  keeps 17 of them. A quoted scalar is text, one tagged `!!float` a float,
  and a mapping's key the text of its digits, so that two keys that differ in
  any digit are two keys; any other key is the text of its value (below).
- Support yq transformations.
- Handle missing keys according to collector error policy.
- Name no more than the first ten problems of a document it refuses with a
  list of them, as a key written k times is a problem for each two of them,
  and count the others (`... and 719390 more problems`): the error's text
  MUST NOT grow with the square of the document, and the text of the whole
  list MUST NOT be made. A list of ten problems or fewer MUST read as the
  YAML library wrote it, but for a key that is cut (next).
- Quote no more than the start of a part of the document in an error,
  however long the part is, and say how long it was. The YAML library writes
  into its errors, whole, a key written twice (or the name of the anchor an
  alias key stands for), the Go syntax of a key that is a sequence or a
  mapping with all it holds (`invalid map key: []interface {}{1, 2, 3}`,
  which the exporter refuses in words of its own that hold nothing of the
  key, below), a
  scalar that does not fit its tag (``cannot decode !!str `...` as a
  !!int``), and the name of an anchor that is not known or that holds itself;
  a key of 200,000 numbers is an error of 1.4 MB. Of a key written twice the
  problem MUST show the first 64 bytes, quoted, and then the key's length, as
  a value is cut in any error (§ 18.1): `line 5: mapping key "aaaa..."...
  (100000 bytes) already defined at line 1`, so that ten problems of long
  keys are all ten read, in under 1,500 bytes where the keys are plain text;
  a key of 64 bytes or fewer MUST read as the library wrote it. Of the part
  another error holds, the error MUST show the first 256 bytes as the library
  wrote them, what closes the part, the part's length, and then what the
  library says after it (``cannot decode !!str `aaaa...`... (1000000 bytes)
  as a !!int``, `unknown anchor 'aaaa...'... (1000000 bytes) referenced`); a
  part of 256 bytes or fewer MUST read as the library wrote it. The words of
  a panic (below) MUST be cut alike, to 256 bytes, the exporter's own still
  ending with what it says of the defect.
  Every cut MUST fall between two characters. This holds on every way a
  document is refused: by the library, by the refusal of keys written twice
  made without it, which MUST NOT quote a whole key to cut it, by the walk
  in the library's words, and by a panic; an error in none of these forms is
  bounded as every decoder's is (§ 6). The part is read from the library's
  text in the one form the library writes it in and nowhere else: a key
  between `mapping key ` and the last ` already defined at line `, a scalar
  between the first backquote and the last `` ` as a ``, an anchor's name
  between its quotes; the scanner's and the parser's errors (`yaml: line N:
  ...`) quote nothing of the document, and `cannot unmarshal` holds seven
  bytes of a scalar. The error returned MUST NOT hold the long text or the
  library's error: it is a new error of the short text, still a list of
  problems to `errors.As` where the library's was. The failure MUST be
  recognised (§ 25.1) by the same text with the mark in place of each length,
  so a key or a part that starts the same and is longer or shorter is the
  same failure, and one that starts otherwise another; two keys written twice
  that start with the same 64 bytes, both cut, are one problem to the log,
  which is accepted: the error tells them apart by their lines.
- Decode a document, and refuse one, in time and memory linear in its size,
  whatever it holds: a mapping of any number of keys MUST NOT cost time that
  grows with the square of that number, as comparing every two of its keys
  does, and a key written many times MUST NOT cost memory for each two of
  them. The limits on a response's size (§ 20) thereby bound what decoding
  it costs. A mapping of many keys MUST NOT make the rest of its document
  cost a call of the YAML library for each item of a sequence beside it:
  the items are handed to the library together, no more than 128 at a time.
  A mapping merged into another (`<<`) MUST NOT cost a call of the library
  for each of its keys and values either: the keys of a run of its pairs
  are handed to the library together, and then the values of those the
  merge gives the mapping, no more than 128 at a time, so that decoding a
  mapping and a merge of it allocates no more than twice what decoding the
  mapping does.
  A pair MAY be handed alone where its key is no scalar, where the walk
  decodes its value itself or the library could refuse the value for its
  aliases in a part made for it, and where a key of its run is not decoded
  without a word, as a null among text keys. What a merge decodes into, the
  order its problems are listed in, and where a document is refused for its
  aliases MUST be what they are with every pair handed alone.
  And looking through a document before it is decoded MUST NOT take a stack
  deeper than the document is nested, however its aliases follow one
  another: anchors that each hold an alias of the one before MUST NOT be a
  call each. Decoding a document MAY take the stack the library's own
  decoding takes, which follows an alias into what it stands for; that stack
  is as deep as the document is nested plus the length of its alias chains,
  which the library bounds by neither its limit on nesting nor its limit on
  how much the aliases may expand to, so it is bounded here instead (below).
- Refuse a document nested deeper than 10,000, the one limit of every
  decoded value (§ 9), before anything decodes it, on every way a document is
  decoded, the library's own included, and whether or not it has an alias,
  with one message for every such document: `yaml: the document is nested
  more than 10000 deep, counting what its aliases stand for; a response may
  nest 10000 deep at most`. What is counted is what § 9 counts, the
  sequences and mappings one inside another: a scalar is no level, a sequence
  or a mapping is 1 more than the deepest of the nodes it holds, and an alias
  is as deep as what it stands for, itself no level. The nodes a mapping
  holds are its keys, its values and the value of a merge key, which counts
  as it is written, one level in, though its keys become the mapping's own.
  A document that decodes therefore decodes into a value nested no deeper
  than 10,000, and exactly as deep as it is counted wherever the value is
  nested as the document is written, which a mapping merged is not. The
  library MUST NOT be relied on for the limit: its parser bounds nesting by
  indentation and nesting in brackets apart, at 10,000 each (`max_indents`,
  `max_flow_level`), and refuses a document past either in its own words
  (`yaml: exceeded max depth of 10000`, or `yaml: line N: exceeded max depth
  of 10000` where the line it names is not the document's first); brackets
  inside indentation therefore parse nested 20,000 deep, and 30,000 where
  sequences stand under mappings' keys without being indented, a level of
  indentation being two collections there. The parser's refusal is of a
  document nested deeper than the limit as well, each of its levels being a
  sequence or a mapping, and its words do not say what the 10000 bounds: it
  MUST read as the exporter's own, the one message above, so that a document
  nested too deep is refused in the same words whichever of the two refuses
  it. Where the parser names a line the message MUST keep it, in the
  library's place for one (`yaml: line 3: the document is nested more than
  10000 deep, ...`): the line the level too many opens on, or, of levels of
  indentation, the line of the last key or value written before them. The
  failure MUST be recognised (§ 25.1) by the message without the line, with
  or without one and whichever of the two refused the document. Only the
  whole of the library's text for that refusal MUST be read as it — `exceeded
  max depth of ` and the depth that is the limit, after `line N: ` or after
  nothing, N a number from 1 — and any other text MUST be left as the
  library wrote it. The
  depth of a document without an alias MUST be found in the one look through
  the document already taken, with no second pass over it and no allocation;
  through aliases it MUST be found memoised and in a stack no deeper than the
  document is nested, so that an alias chain is no stack of its own, and MUST
  terminate on an anchor that holds itself, which keeps the refusal it has
  (`anchor 'a' value contains itself`). The same count bounds the stack of
  the decoding, where the library calls itself for each sequence and mapping
  and, on the way to one, for no more than one alias and one merge: a
  document within the limit MUST be decoded in a stack of no more than 16 MB.
  This refuses a chain of anchors that each hold an alias of the one before
  (`a0: &a0 [x]`, `a1: &a1 [*a0]`, ...) more than 10,000 links deep, which the
  library decodes today, a stack of one level a link that a chain within
  `max_response_bytes` could grow past Go's own limit and fail the process
  fatally, and a document without an alias that the parser's two bounds let
  through nested deeper than 10,000, which the library decodes too; that the
  exporter refuses such documents where the library decodes them is the
  accepted cost, a further way it MAY treat a document otherwise than the
  library does (below).
- Refuse a key written twice in one mapping, in the YAML library's words
  (`line 3: mapping key "a" already defined at line 1`, a problem for each
  two of them, named and counted as above), and decode every other document
  into the values, of the types, that the YAML library decodes it into,
  failing in the library's words where it fails. A document whose mappings
  have no more than 128 keys each, and whose keys written twice, if any, are
  problems of no more than 64 kB of text, counted as 64 bytes and the key
  for each — a key of one or two bytes written 45 times, one of three bytes
  written 44 times — MUST be decoded, and refused, by the library itself,
  unless it is nested past the bound above, which refuses any document
  whatever its mappings. Only a document past one of these MAY be
  treated otherwise than the library treats it, and only in this:
  - Nested past the bound above, it is refused for its depth before it is
    decoded, where the library, which bounds neither the whole of a
    document's nesting nor the stack of its own decoding through aliases,
    would decode it.
  - With keys written twice, its error is of the keys written twice alone,
    each mapping's listed once, where it is written. The library reported
    another error instead where it met one that ends the decoding, listed a
    problem of another kind among them, listed a mapping's problems again
    for each alias of it and after its other keys' when it is merged, and
    did not read a value that a merge leaves out, so that a document with a
    key written twice nowhere else was decoded: that document is refused.
  - A merge into a mapping one of whose keys, or of a merged mapping's, is
    a sequence or a mapping MUST be refused, as the library refuses it: the
    library reads such a key once more for the merge, and fails on what is
    wrong in it (`invalid map key`, `cannot decode ... as a !!int`, `anchor
    ... value contains itself`) or outright. The error MAY be another than
    the library's: that of the key (the next rule), of a later value, or of
    the merge (`map merge requires map or sequence of maps as the value`),
    whichever is met first.
  - A document is refused for what its aliases expand to (`document
    contains excessive aliasing`) at the share of aliased nodes the library
    refuses it at, counted for a part of the document at a time where the
    library counts node by node: a document at that share itself MAY be
    decoded where the library refused it, or refused where it decoded it.
    A document well under that share MUST NOT be refused for the aliases of
    one part of it: what the library is handed at a time, counted with the
    node made to hold it, MUST stay under what the library refuses alone.
- Refuse a document the YAML library refuses, or panics on, for a mapping
  key that is a sequence or a mapping, or an alias of one, in words that say
  so and where: `yaml: the mapping key at line 3 is a sequence; only scalar
  keys (text, numbers, booleans) can be read` (`a mapping`, `an alias
  of a sequence`), naming the first such key of the document in the order it
  is written. A decoded document's keys are the keys of JSON objects, which
  such a key cannot be, and the library's own words say nothing of it: one
  alone is `invalid map key: []interface {}{"a"}`, with no line, two
  different ones in a mapping are `mapping key "" already defined`, as the
  library tells keys apart by their text and these have none, one tagged
  `!!str` or merged among text keys is `cannot unmarshal !!seq into
  string`, and one in a merged mapping makes the library panic. The failure
  MUST be one to the log wherever in the document the key is (its line left
  out). A document with such a key that the library refuses for something
  else, or decodes, as it does one whose key is in a value a merge leaves
  out and never reads, MUST be refused, or decoded, as before.
- Refuse a document with a mapping two of whose keys, written otherwise,
  are one text in the decoded document, whose keys are text: `1` and `1.0`,
  `16` and `0x10`, `true` and `True`, `'1'` and `1`, a key and an alias of
  it. The library tells keys apart by how they are written and refuses none
  of these, and of two that decode into one value it keeps the later
  without a word. The error MUST be in the words of a key written twice,
  naming the key by that text and both lines (`line 2: mapping key "1"
  already defined at line 1`), named and counted as above; keys merged into
  a mapping with `<<` that are the text of one of its own MUST be refused
  too (`mapping key "1" is in a mapping twice, written otherwise each time,
  once merged into it with <<`). Which key is refused MUST NOT depend on the
  order of a Go map. A null key (`~`, `null`, or none) has no text and MUST
  be refused at its line: `line 2: mapping key "~" is null, which is no
  text; quote it to read it as text`.
- Fail the decode, and nothing more, of a document the decoding panics on.
  The YAML library panics on a merge into a mapping that has a key that is
  no text where a merged mapping has a sequence or a mapping for a key,
  which MUST be refused for that key (above); any other panic of the
  library MUST give the library's own words (`the YAML library failed on the
  document: runtime error: hash of unhashable type []interface {}`) and no
  stack. A panic of the exporter's own code MUST NOT be put on the library:
  whose it is MUST be told by the innermost function of the library or of
  the exporter that was running when it was raised, the standard library's
  passed over, and the exporter's own MUST say that it is a defect of the
  exporter, and where, the file, the line and the function (`the exporter
  failed on the YAML document (yamlwalk.go:<line> decode.(*yamlMap).set):
  interface conversion: interface {} is int, not string; this is a defect
  of the exporter and not of the document, please report it`), and no
  stack. A runtime error MUST be recognised by the log (§ 25.1) by its text
  up to the words `runtime error` and by the file and the function it was
  raised in (`the YAML library failed on the document: runtime error
  (decode.go yaml.v3.(*decoder).mapping)`), so that two runtime errors
  raised in two functions are two failures and one whose numbers change is
  one; the line MUST NOT be part of what any of these is recognised by. The
  panic MUST NOT leave the decoder.

Example:

```yaml
- name: application_yaml
  decoder:
    type: yaml

  transform:
    type: yq
  metrics:
    - name: application_requests_total
      description: Total application requests
      type: counter
      error_mode: log
      labels: []
      expression: '.status.requests'
```

---

# 11. XML decoder

The XML decoder MUST:

- Parse XML safely.
- Support XPath queries.
- Handle XML namespaces.
- Support extraction of attributes and element values.

Example:

```yaml
- name: application_xml
  decoder:
    type: xml

  transform:
    type: xpath
  metrics:
    - name: application_requests_total
      description: Total application requests
      type: counter
      error_mode: log
      labels: []
      expression: '/status/requests'
```

The implementation MUST document XPath behavior and namespaces.

A label's expression MUST be evaluated at each node its rule selects — an
element, a text node or an attribute — and an absolute path in it, one that
starts with `/` or `//`, MUST start at the document, as XPath has it and as
the same path does in a rule's expression, over XML and over HTML and
wherever it stands in the expression: at its start, in an argument, in a
predicate, in an operand or in a union. `/status/@site`, `//status/@site`,
`concat(/status/@site, '-', @id)` and `../x[@ref=//y/@id]` MUST read what
they say at every selected node; such a label MUST NOT be read as a path
beneath the selected node, which matches nothing and leaves the label off
without a word. `//name` in a label MUST be the first `name` of the
document, and the documentation MUST say that one beneath the node is
`.//name`. A label without an absolute path MUST be read as it was and
MUST NOT cost more for it: whether a label may reach the root MUST be
decided once for the rule, from its expression, and where that cannot be
told for certain the label MUST be taken to reach it.

A label whose expression cannot depend on the selected node MUST be
evaluated once for the rule and the response, and its value given to every
series of the rule; it MUST NOT be evaluated at each node, which walks the
document as many times as the rule selects nodes. That MUST be taken of two
shapes alone, whitespace around them aside, and decided once for the rule,
from the expression: (a) one absolute location path, `/` or `//` and steps,
with no operator, union, comma, parenthesis or function call outside its
predicates, inside which anything may stand, since a predicate is evaluated
relative to the path's own nodes; and (b) one call of `count`, `sum`,
`string`, `number`, `boolean`, `not`, `normalize-space`, `string-length`,
`name`, `local-name`, `round`, `floor` or `ceiling` with one such path for
its only argument. Every other expression MUST be evaluated at each node,
whether it depends on the node or not. What a label read once gives MUST be
exactly what its evaluation at the node gave, at every node, over XML and
over HTML and for a rule that selects elements, text nodes or attributes:
its text, trimmed; no label where it selects nothing or computes blanks; a
required label that is missing; the sum the exporter adds up; and the
failure of a sum over text that is no number, which MUST name each node as
before. Its text MUST be written once too, a sum's included, and not
formatted again at each node. A rule without such a label MUST cost what it cost. The
documentation MUST say which labels are evaluated once, and that any other
label with an absolute path in it walks the document at every node.

An XPath expression MUST be read to its end by the engine or be refused
where it is compiled, which is at load for a rule's expression and for a
label's, and in the configuration check. The engine's parser stops where
one complete expression ends and ignores what follows, so that an
expression with something after it is evaluated as its start. A closing
`)` or `]` outside a string that closes nothing MUST be refused with its
place, as `XPath "sum(//a))": the ")" at byte 9 closes nothing`, and
anything else that follows a complete expression — `//a 'x'`, `1 2`,
`//a/sum(b)` — with the byte where what would be ignored starts. A
predicate after parentheses within a path, as in `//a/(b)[1]`, of which
the engine's parser reads none, MUST be refused as that, and the error
MUST show where to write it: `//a/(b[1])`. Predicates that follow one
another after an expression in parentheses, a function call or a literal,
as `(//a)[@x][1]`, are read and evaluated in turn by the engine and MUST
NOT be refused. An expression with a NUL byte in it, which the
engine's scanner takes for the end of the text, MUST be refused with the
byte's place before anything is made of it, the key of the compiled
expressions included. The rule has no exception for depth: an expression
nested as deep as the engine's parser reads — 199 levels of parentheses,
predicates and function arguments — cannot be seen in one more pair of
parentheses, and MUST be refused as too deeply nested, with or without
something after it. An expression the engine reads to its end MUST NOT be
refused otherwise, a bracket in a string and an expression nested 198 deep
included. The search for the byte where what would be ignored starts MUST
be bounded, in the bytes of expression it compiles, by a constant: an
expression of up to 250 bytes MUST be refused with the place, and a longer
one MAY be refused without it, so that an expression of 100 KB is refused
in the time it takes to compile it.

The XPath engine compiles expressions it then panics on, by what a response
holds: `sum('abc')`, `sum(string(//a))` over text, `//a[matches(@x, @y)]`
once an `a` has an `x`, `ends-with(//a, 1)`.
A panic while a rule is evaluated — its expression, a label of it, the
nodes of a sum in either — MUST be that rule's failure, handled by its
`error_mode` like any other failure of the rule, and MUST NOT leave the
transform: the other
rules MUST give their series, `on_transform_error` MUST NOT be asked, the
failure MUST be counted, logged and held back on repeats as a rule's
failure is, and under `fail` the probe MUST answer as it does any rule's
failure. The rule MUST give no series for that response, and those it made
before the panic MUST be given back to `limits.max_metrics`. The rule
fails once, as a whole: under `log` and `ignore` the failures of its nodes
gathered in that transform before the panic MUST be replaced by the
engine's, so that the rule is reported with one failure and no missing
value, counted so in the self-metrics, and logged with the engine's
failure and not with that of the first node, which the log would hold back
as the repeat of an earlier scrape's. The error MUST
name the metric, the expression — a label's, with the label's name, when a
label was being evaluated — and the engine's own words, without a stack:
`metric "m" XPath "sum('abc')" cannot be evaluated: the XPath engine failed
on it: sum() function argument type must be a node-set or number`. A
runtime error, of the engine or of the exporter's own code, MUST be
recovered the same way and MUST read `runtime error: ...` there. What
follows `runtime error:` moves with the response, as the bounds of a slice
over texts of different lengths do, so such a
failure MUST be recognised by the log by its text up to and including
`runtime error:`, while its text is logged and answered in full; a panic
with the engine's own message MUST be recognised by its whole text. The
stack of a runtime error MUST be logged once for the failure at debug
level, under every `error_mode`, where the rule's failures are logged, and
MUST NOT be in the error's text or in a line of another level. The panic
MUST be recovered once for the rule and not at each node or label, so that
a rule the engine does not panic on allocates what it allocated, and a
compiled expression the engine panicked on MUST NOT be used again. This
holds over HTML as over XML.

A rule MAY select attributes, as `//job/@size`. Its labels MUST then be
evaluated from each attribute as XPath has it — `.` its value, `name()` its
name, `..` its element — and MUST NOT end the scrape with an error of the
XPath library's own. One label is not as XPath has it: `text()` MUST give
the attribute's value, as it always did and as it does over HTML, although
to XPath an attribute has no text node; configurations tell the series of
such a rule apart by it, and without it they are duplicates of one. Only the
bare label is so read. Any other expression that asks for a node beneath the
attribute — `./text()`, `text()[1]`, `node()`, `self::*`,
`descendant::text()`, or a function of one, as `normalize-space(text())`,
`string(text())` or `substring(text(), 1, 2)` — MUST give no label,
`contains(text(), '1')` MUST be false and `count(text())` 0, over HTML as
over XML, and the documentation MUST say to write them of `.`.

This MUST hold over HTML as over XML. An attribute an HTML rule selects, as
`//td/@data-value` or `//time/@datetime`, MUST have its element for its
parent: `../@name` — by the name as written, as below, `../@og:type` and
`../@2x` included — `../../@id`, `name(..)`, a path through `..` such as
`../../td[1]`, and an expression such as `concat(../@a, '-', .)` MUST read
what they read of the same document as XML, so that the series of the rule
are told apart by its element and the elements around it. A rule that selects
elements or text nodes MUST read what it read before attributes had parents.

An XPath expression that computes a value rather than selecting nodes — a
number, a string or a boolean, as `count(//job)`, `string(/s/@load)` or
`/s/@state = 'ok'` — MUST make one series of that value, a boolean as 1 or 0,
with its labels read relative to the document; a NaN, an empty string or a
string that is not a number MUST be the rule's missing value. A label
expression that computes a value MUST give its text, a number written
shortest. This holds for XPath over HTML too.

A `sum()` over nodes MUST have a value only when every node it adds up is a
number, whitespace around it aside. The NaN the XPath engine computes of
others names no node, and a comparison hides it. This holds for the calls evaluated in the expression's own context, outside
every predicate, which MUST be found once, when the expression is compiled,
and not at each node; a rule and a label without such a call MUST cost what
they cost, to the allocation.

- An expression that is one `sum(...)` and nothing else, whitespace around
  it aside, MUST be added up by the exporter: every node the argument
  selects, in the engine's order, its text read as that of a node a rule
  selects (§ 18.1), so that a sum of numbers the engine reads is the float
  the engine gives, bit for bit. A node that is not a number
  MUST leave the rule without a value: its missing value, as a computed NaN
  is, by `required` and `error_mode`, with an error naming the metric, the
  expression, the first such text, quoted as a value in an error is, and
  how many of the nodes are such.
- A `sum()` that is a part of a larger expression (`sum(//v) div
  count(//v)`, `round(sum(//v))`) is the engine's to compute. Its nodes
  MUST be read first as the engine reads them: where one is no number to
  the engine, the rule MUST be missing its value, and the error MUST name
  the sum and the text.
- A label whose expression has such a `sum()` MUST be held to the same. A
  label has no missing value, so its series MUST fail as one with a label
  that cannot be read does, by the rule's `error_mode` and whatever
  `required` says, with an error naming the metric, the node, the label and
  the text, and the series of the rule's other nodes MUST be made.
- A `sum()` inside a predicate, and one whose argument is a number or a
  string and no node-set, are the engine's as before, and the nodes of a
  sum are read whether or not the engine would come to evaluate it; the
  documentation MUST say so. A string argument is the number it reads as,
  and one that is no number makes the engine panic, which is the rule's
  failure as above; the documentation MUST say what a string argument
  gives.
- A panic of the engine while the nodes of a `sum()` are read MUST NOT
  fail the rule by itself: that sum MUST be left to the engine, which gives
  the expression its value where it does not come to the call, as on the
  right of an `or` whose left is true, and fails the rule where it does.
- A prefix before the name MUST be passed over, as the engine passes over
  it: `fn:sum(//v)` alone MUST be added up by the exporter as `sum(//v)`
  is, and in a larger expression it is a part like any other.

Text that is `NaN`, `Inf` or `Infinity` is a number where a document writes
it (§ 18.1) and MUST be exported, and a `sum()` that is the whole expression
MUST add it up, while in a larger one, where the engine reads no `Inf`, it is
text that is not a number; a NaN an
expression computes — `number('n/a')`, a sum that comes to NaN — stays the
rule's missing value. The documentation MUST say why the two differ: the
first is the value the source gives, the second the engine saying it read
no number. All of this holds over HTML as over XML.

A label read from an element's text or from an attribute, or computed as a
string, MUST be trimmed of leading and trailing whitespace, as a CSS label
is, so the indentation of pretty-printed XML is no part of it. This holds
for the node's own attribute, `@title`, as for one read through a path,
`../@title`, over XML and over HTML; an attribute of blanks alone is an empty
value, which leaves the label off (§ 18.1).

`transform.namespaces` MUST map prefixes to namespace URIs for every XPath
expression of the collector, its metrics' and its labels' alike. A prefixed
name in an expression MUST then match by the URI, whatever prefix the document
writes for that namespace, or none, and an expression using a prefix the map
does not have MUST be refused at load. Without `transform.namespaces` a prefix
MUST be matched against the prefixes as the document writes them. The prefix
`xml` MUST always be bound to `http://www.w3.org/XML/1998/namespace`, which
XML reserves it for and no document declares: an expression using it, as
`@xml:lang` and `../@xml:lang` do, MUST load and match with
`transform.namespaces` set or not, without the map naming it and whatever the
map holds for it. An empty prefix, one that no expression can write (`a:b`,
`1a`) and a URI with blanks around it MUST be refused at load; an empty URI
MUST be accepted, for the names in no namespace.

Attributes are told apart by prefix and namespace as well as by name: of
`a:id="1"` and `b:id="1"` on one element, each a rule selects MUST be the
node its labels are read at. A comment that a rule or a label itself selects,
in XML or HTML, MUST read what it says, and MUST stay no part of the text of
an element around it.

A rule MUST take each node its expression selects once, however many ways
there are to it (`//div//td` over nested `div`s), attributes included. So
MUST an expression, a rule's or a label's, that is one `count()` or one
`sum()`. In a larger expression and in a predicate the engine counts a node
once for each way to it, and the documentation MUST say so.

An evaluation of an XPath expression MUST stop when the probe's deadline
(§ 3.2a) passes, within the expression too and not only between the nodes it
selected. That is the transform's failure and not the rule's, whose
`error_mode` MUST NOT apply to it.

A label expression that is `@` followed by the name of one attribute of the
node MUST be read from the node by that name as the document writes it,
where that is what it means:

- Over HTML, which has no namespaces, every name: whatever follows the `@`
  when it holds no `/`, `|`, `[`, `]`, `(`, `)`, `=`, `<`, `>`, `!`, `+`,
  `*`, `,`, `$`, quote or blank — `@xml:lang`, `@og:type`, `@v-on:click`,
  `@:href`, `@@click`, `@2x`, `@data-id` — whatever `transform.namespaces`
  holds. The same name after one or more `../` steps MUST be read from that
  ancestor by the name as written, whether the node the rule selected is an
  element or not — a text node, as `//td/text()` selects them, has an
  element for its parent like any other — and an attribute the HTML parser
  gives a namespace, as `xlink:href` inside `svg`, MUST be found by its name
  as written too.
- Over XML, a plain name, `^@[A-Za-z_][\w.-]*$`, as `@name` or `@data-id`;
  and, while `transform.namespaces` is not set, a plain name with a plain
  prefix, `@m:unit`, the prefix being the document's own.

Every other label expression, those starting with `@` included — over XML
with `transform.namespaces` set a prefixed attribute such as `@x:unit`, whose
prefix MUST then mean what the map says and MUST be refused at load when the
map lacks it and it is not `xml`; over either a union, a predicate, a
comparison, a step after the attribute — MUST be compiled and evaluated as
XPath with the collector's namespaces, and checked at load (§ 24.2); it MUST
NOT be taken for an attribute's name, which leaves the label off without a
word. For a collector whose decoder is left to each response, unset or
`auto`, and which does not set `transform.namespaces`, a label MUST
be accepted at load when the document of either kind would read it. One that
sets `transform.namespaces` reads XML, the one kind of document namespaces
mean anything in: with the decoder left to each response its labels MUST be
checked at load as those of an `xml` decoder are, so that a label with a
prefix the map lacks, `@x:unit` or `../@x:kind`, and a name only HTML can
have, `@1x`, `@a:b:c` or `../@:kind`, are refused with the message the `xml`
decoder gives; where the label is one attribute's name as an HTML document
would read it, the message MUST go on to say that `transform.namespaces` has
the labels checked as XML's and that `decoder.type: html` is the setting for
a target that answers HTML. An `html` decoder's labels MUST be checked as HTML's whatever
`transform.namespaces` holds. On the scrape, a label that cannot be read in
the kind of document that arrived — XML, for a name only HTML can have, where
the load accepted it for HTML — MUST NOT be left off: the rule MUST fail,
handled by its `error_mode` as any failure of the rule is, with a message
naming the label, the kind of document and why it cannot be read there. A
rule that selects no node makes no series and MUST NOT fail for it.

The XML decoder MUST refuse a document whose elements nest more than 512
deep, the bound the HTML parser has for its own, as a `decode` failure saying
so; XML a pre-script leaves MUST be held to the same bound. The text of the
nodes a rule selects MUST NOT cost the product of their number and the depth
they nest to: where a selected node lies within the one selected before it,
what is beneath them MUST be read once, each node's text being the text the
document gives for it alone.

A compiled XPath expression MUST NOT be evaluated by two scrapes at once:
antchfx/xpath runs an expression's query tree in place. The expression cache
(`internal/expr`) MUST give each use a compiled copy of its own, from a pool
per expression, so scrapes of one collector, and collectors sharing an
expression, run concurrently without a data race.

---

# 12. HTML decoder

The HTML decoder MUST support parsing imperfect real-world HTML.

Support:

- XPath
- CSS selectors
- Bare element selectors such as `h1`, `title`, and `meta`.

HTML extraction MUST operate on the parsed document tree, not only on class or
ID selectors. For example, `selector: h1` MUST select an `h1` element and use
its text as the metric value. XPath MUST remain available for HTML structures
that are better expressed with XPath predicates or attributes.

Recommended implementation libraries:

- Go HTML parser for native parsing, and/or
- Python `lxml.html` for Python decoding when Python is selected.

Example conceptual configuration:

```yaml
- name: application_html
  decoder:
    type: html

  transform:
    type: css
  metrics:
    - name: application_server_cpu
      description: Server CPU utilization
      type: gauge
      error_mode: log
      items: '#servers tr:has(td)'
      expression: td:nth-child(2)
      labels:
        - name: server
          expression: td:nth-child(1)
        - name: environment
          value: production
```

For CSS transforms, the metric expression selects the element whose text is
converted to a number. Without `items` a metric is one value: the expression
MUST match at most one element, a match of several failing the rule under its
`error_mode` with an error pointing at `items`, and only static `value` labels
are allowed, an expression label being refused at load. With `items`, the
expression and each expression label are selectors within one selected
element, such as a table row: they MUST be matched against what is beneath
the item and nothing else, so neither the item itself nor an element around
it is a match. Use XPath when a value is the item itself, or when a label
must be read from a sibling or an ancestor of that element. A CSS selector
MUST read the text of the element it selects and never an attribute; a value
or a label that is an attribute is XPath's to read, and the documentation
MUST say so.

A selector MUST match elements alone, never the text in them, and its
matching MUST stop when the probe's deadline (§ 3.2a) passes, which is the
transform's failure and not the rule's.

XPath equivalent SHOULD be supported.

Rules over HTML are written against what a browser shows of a page, so the
text of an HTML element, wherever the `css` and `xpath` transforms read it —
a value, a label, a cell of an item, the first node a label's XPath selects —
MUST be the text of every text node beneath the element, comments left out,
without the text that stands inside a `script` or a `style` element beneath
it, in `svg` too. A rule or a label that selects a `script` or a `style`
element itself, or a text node inside one, MUST read that text: a page's
data in `<script type="application/ld+json">` stays readable. Where selected
nodes nest (§ 11), each MUST still read the text it has alone.

The content of a `template` element MUST NOT be part of the document the
transforms read, as it is not part of a browser's: it MUST be detached when
the page is parsed, a page a pre-script leaves included, so that CSS
selectors, `items`, XPath expressions and labels match no node inside a
template and its content is no part of the text of an element around it. The
`template` element itself MUST remain, empty, with its attributes. An element
named `template` inside `svg` or `math` is no HTML template and MUST keep its
content. A declarative shadow root — an HTML `template` with a
`shadowrootmode` attribute, whatever its value, or the earlier `shadowroot`
attribute — is content a browser attaches to the element around it and
renders: its content MUST be kept, as children of the `template` element
that selectors and expressions match like any other, a `template` inside it
being emptied as above.

Nothing else is left out: an element hidden by an attribute or a style, the
markup inside `noscript` and `iframe`, which the parser keeps as their text,
an `object`'s fallback, a `textarea` and a `pre` MUST be read as the parser
gives them. What an expression itself asks of its library is the library's
and is not rewritten: XPath's functions and comparisons work on the string
value of a node and the `:contains()` of a selector looks in all its text,
scripts and styles included; the documentation MUST say that this differs
from the exporter's own reading of a selected node. An XML document has no
scripts, styles or templates: elements of those names there MUST be read like
any other. A page without a script, a style or a template MUST NOT cost a
rule more allocations to read than it did, nor its parse more than one
further pass over the nodes of the document.

---

# 13. CSV decoder

The CSV decoder MUST support:

- Header row
- Configurable delimiter
- Quoted fields
- Escaped quotes
- Empty fields
- Optional trimming of whitespace
- TSV as a delimiter configuration

CSV SHOULD normalize into an array-of-records model.

Example input:

```csv
server,cpu,memory,status
web01,72,61,up
web02,31,48,up
```

Normalized conceptual object:

```json
[
  {"server":"web01","cpu":"72","memory":"61","status":"up"},
  {"server":"web02","cpu":"31","memory":"48","status":"up"}
]
```

The normalized representation MUST be available to Python transforms and
pre-scripts as `data`. A `jq` or `yq` transform MUST refuse a CSV response
unless a pre-script turns it into structured data first; the `csv` transform
reads the rows directly. A header naming one column twice MUST fail the
decode naming the column, rather than one column silently overwriting the
other. A column with an empty header name that holds a value in any row MUST
fail the decode naming its number; one empty in every row, as a trailing
delimiter leaves, MUST be left out of the rows. With a header row, a row with
more fields than the header in which any field past the header's last holds
a value — one that is not empty, nor, under `decoder.csv.trim_space`,
whitespace alone — MUST fail the decode naming the line of the body that
value is on and its column number (`CSV line 5 has a value in column 5,
which the header does not name`), rather than the value being dropped: it
has no name to be read by, and a delimiter that is not the body's or a
quoted field not read as one shows in nothing else. Fields past the header's
last that all hold nothing MUST be left out, as a trailing delimiter's
column is; a row with fewer fields than the header MUST have empty text in
the columns it lacks; and without a header row rows MAY have any number of
fields each, and the first line of the body MUST be a row like the others:
no setting but `decoder.csv.comment` skips lines.

`decoder.csv.comment` MUST name one character that is not the delimiter, a
double quote, white space or a control character, and the configuration
MUST be refused, by the exporter and by the schema alike, otherwise; the
schema cannot compare it with the delimiter, which the exporter alone
refuses. With it, every line that begins with that character where a record
begins MUST be left out, as InfluxDB's annotated CSV needs for its
`#datatype`, `#group` and `#default` lines. A line that begins with a blank
before the character, and a line inside a quoted field, MUST NOT be. A
quote in a comment line MUST NOT open a field. The lines an error names
MUST be the body's own, comment lines counted. With a header row, the first
record after comment lines that follow an empty line after a record MUST be
read as the header of a new table, as annotated CSV writes one: it MUST be
left out when it names the first header's columns, and MUST fail the decode
naming its line when it names others, rather than its table's rows being
read under the first header's names. The memory the decoded rows take MUST
grow with the fields the body holds, not with the header's columns times the
rows: the empty text of a column a short row lacks MUST be what a rule, a
script and an error read in it without being stored in each row, so that a
header of 2,000 columns over 2,000 lines of one field, a body of 15 kB, is
decoded in a few megabytes at most rather than as four million cells.
Likewise the work of finding which unnamed header columns are empty in every
row MUST grow with the cells the rows hold, not with the unnamed columns
times the rows, so that a header of 50,000 unnamed columns over 50,000
lines of one field is gone through once. A
line MUST end at a line feed, with a carriage return before it or without
one, and at a carriage return that no
line feed follows, as a spreadsheet's "CSV (Macintosh)" ends its lines: a
body MAY end some lines one way and some another, and the lines an error
names MUST count each. Inside a quoted field a carriage return MUST be the
field's text, as a line feed is, but for one with a line feed after it, which
MUST be read as the line feed alone, and under `decoder.csv.trim_space` one
that ends a line MUST NOT be taken for whitespace before the field after
it. A quoted field left open has no end to be inside of: the body MUST be
refused with the error the same body gives with line feeds in place of the
carriage returns after that field's quote — the line the body ends on and
the column there, not the field's line and the length of the rest of the
body. A body without a carriage return that ends a line MUST be read from the
bytes it arrived in, without a copy. An empty line MUST be no row; a
line of whitespace alone MUST be a row, which holds no value; and a last
line without a line end MUST be read like the others. Quoting is no
setting: a field that starts with a quote MUST be read as a quoted field
whatever the delimiter, a tab included. A quote inside a field that
does not start with one MUST be read as written rather than failing the
decode; a quoted field left open, or holding a quote that is neither doubled
nor the one closing it, MUST still fail it, with the error it has in a body
without such a field, whatever the other fields of the body hold: it MUST NOT
be read on over the rows after it. `decoder.csv.trim_space` MUST trim the
whitespace on both sides of every field, with a header row and without one,
and a field whose first character after whitespace is a quote MUST be read
as a quoted field, the delimiters inside it kept. Whitespace between a
quoted field's closing quote and the delimiter or the end of the line after
it MUST be trimmed as well, whatever the delimiter, a doubled quote, a
delimiter and a line break inside the field kept as they are; anything else
after a closing quote MUST still fail the decode, and without `trim_space`
so MUST whitespace there. With a delimiter that is
itself whitespace and not a space, a tab above all, it MUST NOT take the
delimiter for whitespace of the field after it: an empty field MUST keep its
column, while whitespace other than the delimiter between the start of a
field and its opening quote MUST still be skipped, whitespace inside a
quoted field MUST be left as written, and an error MUST name the line and
column the body has it in. With a space as the delimiter the whitespace a
field starts with MUST be skipped, spaces included, so that a run of spaces
is one delimiter and columns aligned with spaces are read; an empty field
is written there as a quoted field with nothing in it (`""`), which MUST be
read as one. A space after a closing quote is the delimiter there, and only
other whitespace is trimmed after it. Without `trim_space` every space MUST
be a delimiter of its own, as any other delimiter is.

`decoder.csv.delimiter` MUST be exactly one character, and one the CSV
reader can split on: not a double quote, a carriage return, a line feed or
the Unicode replacement character. Anything else — two characters such as
the backslash and `t` of a single-quoted `'\t'`, a word such as `tab`, a
quote — MUST be refused when the configuration loads, with a message showing
the value and how a tab is written: `delimiter: "\t"` in double quotes, where
YAML reads `\t` as the tab character.

---

# 14. Prometheus decoder

The Prometheus exposition format MUST be supported as an input decoder.

Example input:

```text
# HELP http_requests_total HTTP requests
# TYPE http_requests_total counter
http_requests_total{service="api"} 123

# HELP queue_depth Queue depth
# TYPE queue_depth gauge
queue_depth 42
```

The decoder MUST convert source samples into the internal `MetricSet` representation.

It SHOULD preserve:

- Metric names
- Metric types
- Help strings
- Labels
- Timestamps where supported
- Histogram and summary series where feasible

Optional post-decode operations SHOULD support:

- Include/filter metric names
- Exclude metric names
- Rename metrics
- Add labels
- Remove labels
- Rename labels
- Filter based on labels

Example:

```yaml
- name: vendor_prometheus
  transform:
    type: prometheus
  metrics:
    - name: application_requests_total
      description: Vendor HTTP requests
      type: counter
      error_mode: log
      labels: []
      expression: '^vendor_requests_total$'
```

The implementation MUST avoid double-encoding Prometheus text. It must parse it into the common representation first.

## 14.1 Parser

The decoder parses the text exposition format, version 0.0.4, and
OpenMetrics 1.0 text (below), with its own
parser (`internal/decode/promparse.go`) rather than `github.com/prometheus/common/expfmt`. That
package was the only reason the binary carried `prometheus/common`,
`prometheus/client_model`, the protobuf runtime and `munnerz/goautoneg`; the
parser that replaces it is a few hundred lines, and dropping them cut the
binary by about 14%. The exporter MUST NOT depend on those modules again, and a
test fails if `go.mod` requires them.

The parser MUST follow expfmt's rules:

- A sample belongs to the family named by an earlier HELP or TYPE line, or by
  the sample itself. For a summary or histogram family `foo`, `foo_sum` and
  `foo_count` (and, for a histogram, `foo_bucket`) belong to `foo`; for any
  other family they, like an OpenMetrics `_total`, are families of their own.
- A family without a TYPE line is untyped. A TYPE line after the family's first
  sample, and a second HELP or TYPE line, are errors. The type is
  case-insensitive; `gauge_histogram` and anything else outside counter, gauge,
  summary, histogram and untyped are errors.
- Summary and histogram series are grouped by their labels without `quantile`
  and `le`, regardless of label order, and those two labels MUST be floats.
  Two different label sets MUST be two series whatever bytes their values
  hold, a value that is not UTF-8 among them.
- Metric and label names MAY be quoted UTF-8, including the braces form
  `{"my.metric", key="value"} 1` for a metric name that is not a bare name.
  `__name__` is reserved, and a label name may appear once per sample.
- HELP text and label values unescape `\\`, `\n` and `\"`; any other escape is
  an error. A label value that is not valid UTF-8 MUST NOT fail the parse: it
  is repaired with U+FFFD and counted after the transform, as every decoder's
  output is (§ 6.1a).
- A value is a Go float without `p`, `P` or `_`, so `NaN`, `+Inf` and `-Inf`
  are accepted and hexadecimal floats and digit separators are not. A
  timestamp is an integer number of milliseconds.
- Comments other than HELP and TYPE, including OpenMetrics' `# EOF`, are
  ignored. A family that ends up without samples is dropped.
- Every error names its line: `text format parsing error in line N: ...`. An
  error about a histogram or a summary as a whole, which is not on one line,
  names the series and the line of its first sample: `text format parsing
  error: the histogram h{op="get"}, which starts in line N, ...`.

It deliberately differs from expfmt where expfmt was wrong for a scrape target:

- It accepts a body whose last line has no newline, CRLF line endings, and
  trailing blanks after the value, the timestamp or the TYPE; expfmt rejected
  all three.
- It rejects a histogram or summary count, or a bucket count, that is negative,
  NaN or infinite, which expfmt silently turned into an arbitrary integer, and
  one that is a fraction, which would otherwise lose it: a count MUST be a
  whole number, in any spelling (`7`, `7.0`, `1e3`). A count a pre-script
  leaves (§ 16) MUST be held to the same rule.
- It keeps a histogram or a summary as the target wrote it. One without a
  `_sum` or without a `_count`, which OpenMetrics allows and expfmt read as a
  sum or a count of 0, MUST be marked as having none, so that none is
  exported (§ 21); a histogram without a `_count` MUST take its count from its
  `+Inf` bucket, and one with a `_count` and no `+Inf` bucket is given the
  bucket when it is written, as before.
- It MUST NOT reject a histogram whose `+Inf` bucket and `_count` differ, nor
  one with neither of the two. A target that updates its buckets and its
  count without a lock is scraped between the two now and then, and one such
  series MUST NOT fail every family of the scrape. The histogram MUST be
  kept with both numbers as they were read, the `+Inf` bucket's own count
  beside the `_count`, or with neither, and § 21 says how each output writes
  it.
- It leaves out a sample line that belongs to a histogram or summary family
  by its name and is none of its samples: under a histogram `h`, a sample
  named `h`, or `h_bucket` without an `le` label; under a summary `s`, a
  sample `s` without a `quantile` label. Client libraries write such lines
  and Prometheus ingests them (Micrometer's `x{quantile="0.95"}` under
  `# TYPE x histogram`, VictoriaMetrics' `x_bucket{vmrange="..."}`), so the
  line MUST NOT fail the decode: every other sample of the family and every
  other family MUST be read as if the line were not there. The value of such
  a line has no place in a series, so it MUST NOT make a series, of its
  family or of a second family of the same name, which an exposition cannot
  hold; and it MUST NOT be dropped silently. The lines left out of the
  families that are kept MUST be reported with the decoded series, as their
  number and, for the first, its line, the sample and the samples the family
  has (`line N: expected h_bucket with an le label, h_sum or h_count as a
  sample of the histogram h, got h`); they MUST be counted in
  `http_exporter_decoder_lines_skipped_total` and logged at warn level, once
  for a scrape with that first line and the number, repeats suppressed and
  the end logged as the failure log does (§ 25.1), per collector, target and
  file. A line that is malformed as syntax MUST still fail the parse. An
  OpenMetrics `_created` sample is no such line, and is read and dropped
  uncounted (below).
- It MUST NOT reject a value the text format allows because OpenMetrics does
  not allow it a series of its type: a counter or a `_sum` that is NaN or
  negative, buckets or quantiles out of order, bucket counts that fall, a
  `le` of NaN, a quantile outside 0 to 1. Such a series is passed on, and § 21
  says how each output writes it.
- It rejects what cannot be one series, where expfmt kept the last sample or
  wrote both: a second `_sum` or `_count` sample of a series, naming its
  line; and, naming the series with its labels and the line of its first
  sample, two buckets with one upper bound however written (`le="1"` and
  `le="1.0"`) and two values of one quantile.
  A series the collector's rules do not keep is not held and so is checked
  only sample by sample.
- It rejects a label set with no metric name, such as `{a="b"} 1`, which
  expfmt attached to the previous line's family, and names that mix bare and
  quoted parts, such as `a"b"`, which expfmt spliced together.
- It leaves a label written with an empty value off its series, which
  expfmt kept: `m{l="",k="v"}` MUST be read as `m{k="v"}`, since Prometheus
  reads a label with an empty value as none and no series the exporter makes
  has one (§ 18.1). An exposition MUST be read as the same exposition without
  those labels is read: the same series, in the same order, or the same
  error. The label MUST be read and checked as any other before it is left
  off, so what was refused about it still is, in the same words: a label
  name written twice on a sample, when one of its values or both are empty,
  and an empty `le` of a histogram's sample or `quantile` of a summary's,
  which is a bound that is no float. On a series without buckets or
  quantiles, an OpenMetrics gauge histogram's `foo_bucket` among them, `le`
  and `quantile` are labels as any other and MUST be left off when empty.
  The label MUST be off before a series is made of the sample, so that a
  histogram's or a summary's samples are grouped without it, and a
  pre-script, a `python` transform and the rules of a `prometheus`
  transform are given the series without it. Two series a target tells
  apart by nothing else are then one: a histogram's or a summary's samples
  written so MUST be one series' samples, refused where that series has a
  sample twice, and two plain series MUST both be returned, without the
  label, for validation to refuse as the duplicates they are (§ 21).
  Reading an exposition that has no such label MUST cost no allocation it
  did not cost.
- It never panics. expfmt panicked on inputs such as `{b="c",} 1`, which a
  target could serve to crash the exporter from a static target scrape, where no
  HTTP handler recovers the panic.

Families are returned in the order they were first seen, and series in the
order of their first sample, so a decode is deterministic.

The body MUST be read as OpenMetrics 1.0 text when its `Content-Type` is
`application/openmetrics-text`, or, when the `Content-Type` does not say
`text/plain; version=0.0.4`, when its last line is `# EOF`. The same parser
reads it (`internal/decode/openmetrics.go`), without `prometheus/common`, and:

- a timestamp MUST be read as a float number of seconds and kept in
  milliseconds;
- an exemplar after the value or the timestamp of a counter's sample or a
  histogram's bucket MUST be kept on that series or bucket: its labels, its
  value and its timestamp, if it has one. One after any other sample, one that
  does not parse, is not valid UTF-8, repeats a label name, does not separate
  its labels with commas or has more than 128 characters of label names and
  values together MUST be skipped, and the sample read without it. The
  exemplar of a series that a `prometheus` rule's `scale` changes MUST be
  dropped. OpenMetrics answers MUST write a kept exemplar after its counter's
  sample or its bucket's count, its labels in order of name and its timestamp
  only if it had one, and none in a family written as `unknown`; the OTLP
  export MUST carry it on the sum's or the histogram's point, a `trace_id`
  label of 32 hex digits as its `traceId` and a `span_id` of 16 as its
  `spanId`, in lower case, unless they are all zeros, any other label as a
  filtered attribute, and the point's time for one without a timestamp; the
  Prometheus text format MUST NOT;
- a counter family `foo`'s sample `foo_total` MUST be the counter `foo_total`,
  with the family's type and help, and a counter family named `foo_total` MUST
  be read the same way;
- `_created` samples of counters, histograms and summaries MUST be dropped,
  since the model has no creation time;
- `unknown` MUST be read as untyped, `stateset` as a gauge, `info` as the
  gauge `foo_info`, and `gaugehistogram` as the gauges `foo_bucket` (with `le`
  a plain label), `foo_gcount` and `foo_gsum`, each with the family's help;
  any other type MUST be an error. A `stateset`'s and an `info`'s series MUST
  keep the type they were read as, for the OpenMetrics answer (§ 21);
- a family's first `# UNIT` line MUST give its series their unit, when the
  line names the family itself, the family's name ends in `_` and the unit,
  and the unit has only a metric name's characters, wherever the line is among
  the family's lines; any other `# UNIT` line, and one of an `info` or a
  `stateset`, MUST be ignored. A `# UNIT` line MUST NOT make a family of its
  own: a name it gives that a later family's samples have, as `x_count` of a
  summary `x`, MUST stay that family's. A `prometheus` rule's `scale` MUST
  drop the unit and the kept type of the series it changes;
- a line other than a blank one after `# EOF` MUST be an error; a body
  without `# EOF` is accepted.

The text format 0.0.4 MUST be read as before: integer millisecond timestamps,
`_created` and `_total` as families of their own, and `unknown` an error. The
http request type sends no `Accept` header of its own; a collector asks for
OpenMetrics through `request.headers`.

For a `prometheus` transform without a `pre_script`, the decoder MUST keep only
the series the transform passes on — those a rule's expression (or name)
matches, or, without rules, those `include` and `exclude` pick — and MUST stop
at the first kept series past `limits.max_metrics` with the limit's error
(§ 20). The other lines MUST still be parsed and checked. With a
`pre_script`, which is given every series, every series MUST be kept.

The decoder MUST stop only for series the transform is sure to make a series
of. A rule whose `error_mode` is `log` or `ignore` carries on without a
series it cannot make: one its `type` cannot apply to, a histogram or a
summary under another type and any other metric under one of those two; a
histogram or a summary under a `scale`; and a series that lacks a label the
rule requires. A series of a metric that no rule matching its name is sure
to keep — every such rule carrying on, and setting a type or a scale that
cannot apply to a metric of that type, or requiring a label — MUST be kept
and MUST NOT count while it is decoded: the transform counts the series it
makes of them (§ 20). A scrape of which the rules keep no more series than
the limit MUST NOT be refused for the series they carry on without. A series
of a metric that one matching rule is sure to keep, a rule under `fail`
among them, MUST count as before, so that the decoder stops as it did for
every collector none of whose rules can carry on without a series.

---

# 15. Plain text decoder

The text decoder MUST support arbitrary text responses.

At minimum support:

- Raw body access
- Regex extraction
- Capture groups
- Optional labels from capture groups
- Numeric conversion

Example:

```yaml
- name: legacy_text
  transform:
    type: regex
  metrics:
    - name: application_connections
      description: Current application connections
      type: gauge
      error_mode: log
      labels: []
      expression: 'Connections:\s+(\d+)'
```

Complex parsing can use Python. Prefer a `transform.pre_script` that reshapes
the response into structured data, so the metric declaration stays identical to
every other transform; use the Python transform when metric names are not known
until the response is read.

---

# 15a. Graphite decoder

The `graphite` decoder MUST read Graphite series from either of:

- the render API's `format=json` answer, a body starting with `[`: a list of
  `{"target", "tags", "datapoints": [[value, timestamp], ...]}`;
- carbon plaintext lines, `<path> <value> [<timestamp>]` one a line, blank and
  `#` lines skipped. A missing timestamp, or `-1`, MUST be the time of the
  decode. A timestamp of 10¹¹ or more MUST be refused as one in milliseconds,
  naming the line, and so MUST a timestamp that is NaN or infinite, which is
  no time. A value or a timestamp with an underscore (`1_000`) or in
  hexadecimal form (`0x1p-2`) MUST NOT be read as a number, as text a rule
  reads is not (§ 18.1): its line is not a carbon line, in a body still
  recognised as carbon lines by its content (§ 6). Lines of one path and
  one set of tags, in any order, MUST be one series with a point per line.

For a `graphite` collector the answer MUST be render JSON: any other, empty
included, MUST fail the decode saying the Graphite server did not answer with
render JSON and quoting the start of the answer, never be read as carbon
lines.

A tagged name, `path;tag=value;...`, MUST be split into its path and tags
at the first `;`, and in a render target at the first outside brackets and
quotes, so a function's result named after a tagged argument,
`movingAverage(cpu.load;env=prod,'5min')`, keeps that name as its path, while
the path of a carbon line may hold either, `disk.o'neil;dc=a`; the tags after it MUST then be split on every `;`, since a
tag value may hold a quote or a bracket, `owner=o'neil`, which MUST NOT swallow
the tags after it. A render target that is the `name` among the tags the
render API gave, followed by `;` and tags, MUST be split after that name,
whatever quote or bracket it holds; one that does not read as a tagged name,
such as `alias()` can make, MUST be kept as its name. A tag called `name`
after a path MUST NOT replace the path as `name`, as in carbon. The
decoder MUST produce one document for every transform:

```json
{"series": [{"path": "a.b", "segments": ["a", "b"], "tags": {"name": "a.b"},
             "value": 42, "time": 1727000000, "points": [[40, 1726999940], [42, 1727000000]]}]}
```

- `path` MUST be the series' name without tags; `segments` it split on dots;
  `tags` the render API's tags when it gives any, else those of the tagged
  name, always holding `name`, the path when the render API's tags lack it.
- `points` MUST be every point with a finite value and time, oldest first,
  points for one time kept in the order read. A `null`, NaN or infinite value
  MUST be left out, graphite-web's `1e9999` and `-1e9999`, out of the float
  range, read as infinities rather than failing the decode, and a series left with no point MUST be left out of the
  document.
- `value` MUST be the points reduced by `decoder.graphite.value`: `last`, the
  default, the newest point, the last read among points for one time; or
  `max`, `min`, `avg` or `sum` over every point, an `avg` being finite also
  when the points' sum is past the float range. `time` MUST be the newest
  point's time in Unix seconds. Samples MUST NOT be exported with it as a
  timestamp.
- A series whose newest point is older than `decoder.graphite.max_age`, when
  set, MUST be left out. Its age MUST be computed from whole and fractional
  seconds, without overflow for any time a float can hold.
- A render series equal to an earlier one — path, tags and points — MUST be
  left out; one with the same path and other points or tags MUST be kept.
- Series MUST keep the order the answer or the file gave them.
- A malformed answer — a point that is not two numbers, a series without a
  path, a carbon line's tag that is not `name=value`, anything but blanks after the list —
  MUST fail the decode, naming the series where there is one. A line that is
  not a carbon line MUST fail it naming the line number, unless
  `decoder.graphite.invalid_lines` is `skip`, when it MUST be left out and
  the rest read.
- What was left out — series with no point, older than `max_age` and repeated,
  and skipped lines, the first described — MUST be reported with the
  document. The series left out MUST be counted in
  `http_exporter_decoder_series_left_out_total` and logged at debug level with
  the count for each reason; skipped lines MUST be counted in
  `http_exporter_decoder_lines_skipped_total` and logged at warn level with
  the first of them, repeats suppressed and the end logged as the failure log
  does (§ 25.1), per collector, target and file.

`decoder.graphite` MUST be refused at load on a collector whose decoder is
neither `graphite` nor `auto`, as must a `value` outside the five, an
`invalid_lines` other than `fail` or `skip`, and a negative `max_age`. A collector whose decoder is `graphite` MUST have a `jq`,
`yq` or `python` transform; any other MUST be refused at load.
