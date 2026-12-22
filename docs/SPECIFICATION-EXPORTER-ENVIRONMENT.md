# Exporter Specification — Environment Variables

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.15a Environment variable expansion in configuration

The chart's flag, `env` and `envFrom`, which set the variables, are in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 42.15a.

The exporter MUST support an optional `--config.expand-env` flag that
substitutes `${NAME}` references in the configuration document and in its
collector files (§ 5.0), and an optional `--static-targets.expand-env` flag
that does the same for the static target document (§ 42.14), from the process
environment before each is parsed. The two MUST be independent: each document
MUST be expanded only when its own flag is on, so an operator can take the
static targets' addresses and credentials from the environment while the
configuration is used as written, or the other way round. Everything below
applies to both, and an error about an unset variable MUST name the flag that
asked for the expansion.

It MUST default to off. A configuration legitimately contains dollar signs that
are not references — a regex metric rule, a jq expression, a Python pre-script —
and expanding by default would rewrite an operator's own text without being
asked. With the flag off, a document MUST be used exactly as written.

Only the braced form MUST be treated as a reference. `$NAME` MUST be left
untouched even with the flag on, so regexes and shell-style text keep working.
`$$` MUST produce a literal dollar, so `$${NAME}` survives as `${NAME}`. A name
MUST match the usual environment variable spelling; anything else, including an
unterminated `${`, MUST be left alone rather than reported as an error.

A reference to a variable that is not set MUST be an error that stops startup,
not an empty substitution. An empty substitution yields a document that parses
and is wrong — a collector with no path, a credential that is silently blank —
which the exporter would then serve. Every unset name MUST be reported in one
message, and the message MUST name the document. A variable that is set to an
empty string MUST substitute normally: that is a deliberate choice. As the
whole of an unquoted value it MUST give what the value written `""` gives —
loaded, or refused for the reason `""` is — and MUST NOT become YAML's null,
which no key takes.

A reference MUST be expanded where the document holds it as a value — a
scalar value or key, plain or quoted, whole or in part — and the expansion
MUST read back as exactly the variable's value, whatever it holds: a ` #`
MUST NOT start a comment, a leading `*` or `&` MUST NOT become an alias or an
anchor, and a line break MUST NOT end the line and turn the rest into YAML. A
variable supplies a value, never structure. The expansion SHOULD read as the
value would written by hand — unquoted where that reads it back unchanged, so
a number stays a number, and a double-quoted string otherwise. A reference in
a comment MUST be left alone, set or not. This MUST hold in a flow sequence
or mapping, where a bare reference is not valid YAML until it is expanded,
whether the reference is the whole value or key, part of a longer one, as in
`{Authorization: Bearer ${TOKEN}}`, or stands beside quoted values, as in
`{X-Name: "x", X-Token: ${TOKEN}}`; after an anchor; and for values YAML
reads specially on their own:
an expanded key, an empty value and `-` MUST always be written quoted. Reading a document with a
bare flow reference MUST NOT change how any other value of it expands: a
reference in a block value, or in a plain value elsewhere, MUST expand to
the variable's value exactly as in a document without one, and nothing the
exporter adds to read the document — a quote, a placeholder — may end up in
a value. Text of the document that only looks like what the exporter writes
in a reference's place while reading MUST be kept as written. A block value
(`|` or `>`) MUST be expanded in every one of its lines, also when its header
carries an indentation indicator, as in `|2`, and its first line is indented
further than the rest. Where a value cannot be rewritten
in place — a block value given a line break, a control character YAML does not
allow or bytes that are not UTF-8, an unquoted value folded over
lines, an explicitly tagged one — the document MUST be refused naming the
line and how to write it, and the variable, never its value, that holds the
character. The expanded document MUST keep the file's line
numbers, which its errors name.

A reload MUST read the documents the way startup did. A reload that stopped
expanding would replace a working configuration with one full of literal
references, and a reload that started expanding would rewrite a configuration
the operator never asked to have expanded. A reload whose references cannot all
be resolved MUST be rejected with the previous configuration left active.

Environment references MUST NOT be confused with path parameters (§ 42.10a),
which use `{{param_<name>}}` and are bound per probe rather than at load time.
