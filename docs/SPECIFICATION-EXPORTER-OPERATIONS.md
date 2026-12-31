# Exporter Specification — Operations

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

# 24. Configuration lifecycle

Configuration MUST be external to the binary, preferably YAML.

Support startup validation.

Strongly recommended:

- Config syntax validation before activation, including the collector Python
  scripts, whose contract section 18 defines.
- Atomic config reload.
- Collector-level validation.
- No partially loaded collector state.
- Optional SIGHUP/config-file reload and/or HTTP reload endpoint.

If a new configuration is invalid, the exporter should retain the last known valid configuration where practical and expose an explicit configuration error metric/log.

### 24.1 Configuration watch

Watching the configuration files for changes MUST be opt-in through a CLI flag
and MUST be disabled by default, so an exporter started without it reads its
configuration once and picks up changes on restart. The flag MUST cover every
configuration file the exporter was given, including the static target
document, so a deployment does not have to reason about which files are watched.

The watch interval MUST be configurable and MUST have a documented default of
60 seconds, which keeps an idle exporter from stating its configuration files
continuously while still picking a change up promptly enough for a reload. A
non-positive interval with the watch on MUST be rejected as a command-line error
(exit 2), at startup and with `--dry-run`, rather than silently disabling
the watch that was explicitly requested. The exporter SHOULD report whether the
watch is active in its startup log.

Changes MUST be detected by file modification time, size and mode rather
than by filesystem event notification: any time other than the one last read
is a change, an older one included, and so is a change of a file's
permissions alone, of the configuration file, a collector file and the
static target file, which may have made it readable again or unreadable; and
the files MUST be stamped before they are
read, at startup and on reload, so an edit made while they are is seen by the
next tick. Kubernetes republishes a mounted ConfigMap by atomically
swapping a `..data` symlink, which replaces the inode a file-level event watch
is attached to; such a watch stops firing after the first change unless it
watches the directory and re-arms. Polling is unaffected by this.

The watch MUST cover the collector files (§ 5.0): a collector file changed, a
file newly matching a pattern, and a file removed MUST each reload the
configuration, although the configuration file itself did not change. A reload
that fails MUST NOT be retried until one of the files changes again, but for
one refused because a file it reads could not be read: the configuration
file, a collector file or the static target file missing, a directory, or
unreadable. Such a file MUST be read again at every tick until it is in
force or refused for another reason, although nothing its stamps hold
changed, since a file can become readable through its owner, an ACL or a
directory's permissions, which no stamp shows; and with it the other of the
two files when that one waits for it (§ 24.1a). A try at a tick that is
refused with the text of the last refusal of that file, as the failure log
recognises a failure (§ 25.1), MUST NOT be logged nor counted in the reload
self-metrics (§ 22.0b) again; one refused otherwise MUST be logged and
counted once, as any rejected reload. A file refused for what it says, not
YAML or not valid, MUST NOT be read at a tick at which none of its files
changed. The
collector files watched MUST be those the configuration file lists, even when
that configuration is refused, so a configuration adding a collector file with
a mistake in it reloads once that file is fixed. Starting the watch MUST NOT
reload a configuration that has not changed since it was loaded.

The watch MUST cover a sql collector's `request.statement_file`, and each of
its `request.statements`, in force as
it covers a descriptor file, below: one changing, appearing or disappearing
MUST reload at the next tick, the statement read again and checked as the
load checks it. The watch MUST cover the descriptor files of the configuration in force: the
`request.protoset_file` and `request.proto_files` of its collectors, which
only a `grpc` collector may set (§ 5.1), and the files those `.proto` files
import, through however many files, which are every path the compile of the
`proto_files` looked at on disk, as set out below for a refused reload. The
configuration is checked against these files when it loads, and a collector
reads them again at a call when they change, as this watch tells a change
(§ 5.1), so one of them changing,
appearing or disappearing MUST reload at the next tick, as a change to the
configuration file does, although no configuration file changed: the
configuration MUST be read and checked again, against the descriptors as a
call would read them then (§ 5.1). A descriptor file that no longer defines a
collector's method, no longer takes its message or no longer compiles MUST
thus be a rejected reload at that tick — logged with the reason, counted, and
shown by the reload self-metrics (§ 22.0b) — and one the configuration still
fits MUST be a reload logged as any other, which MUST keep everything a reload
of an unchanged configuration keeps (§ 24.1a). A reload rejected for such a
file MUST leave the configuration in force and MUST NOT be tried again until a
file changes again; the collectors read the changed files at their next call
whatever became of it.

The static target file MUST be read and checked with the configuration at
such a tick when a target of the file in force sets a `request.message` for
a collector that names descriptor files, so that a message the changed files
refuse is a rejected reload of the target file, on its own line and in its
own series. Which descriptor file changed need not be told: the target file
MAY be read for a file of a collector none of its targets uses, and is then
found as it was. A target file none of whose targets does, and one whose own
last reload was refused, MUST NOT be read for a descriptor file: the latter
is read again only for what it was refused for, below. That holds for a
target file refused only because the configuration in force disagrees with
it, which waits for the configuration (§ 24.1a): it MUST be read again when
the configuration file or a collector file changes, or a file that a refused
configuration is tried again for, and MUST NOT be read because a descriptor
file of the configuration in force changed, unless its own check opened that
file. The configuration such a tick reads is the one that refused it.

A descriptor file MUST be stamped, as what its path leads to (below), before
the configuration is checked against it, at startup and on reload: a file
the configuration names before anything reads it, and a file one of those
imports when the files that import it have been read to learn which it is,
before the configuration is validated, a file that changed between that
reading and its stamp counting as changed. Which files a collector's
`.proto` files import MUST be learnt then from the configuration as its
files write it, its `request.type` and `request.descriptors` taken as the
validation takes them, as written (§ 5.1): a collector written `type: GRPC`,
which the validation refuses, has none stamped, and nothing is stamped once
the configuration is in force. The compile
that learns them MUST be the one the validation uses. A descriptor file
changed at any later moment — while the configuration is validated, while
the rest of a startup or a reload runs, or once the configuration is in
force — MUST therefore reload at the next tick, and starting the watch MUST
NOT reload for descriptor files that have not changed since the
configuration was loaded.
The files watched MUST be those of the configuration in force, from the
reload that put it in force: a reload that removes a collector, or names
other files for it, changes them. Without the watch, a startup and a reload
that is accepted MUST NOT stamp a descriptor file, nor read one to learn
what it imports: they read the descriptor files only to check the
configuration (§ 5.1), and nothing is watched in force.

While the configuration last read is refused, whatever triggered that reload,
the files it names that loading it opens MUST count among the files whose
change reloads it, with those the configuration in force names:
`otlp.tls.ca_file`, `cert_file` and `key_file` when `otlp` is enabled,
`web.basic_auth.username_file` and `password_file` when it is enabled, and a
collector's `request.protoset_file` and `request.proto_files`. A reload
refused because one of them was missing or half replaced — a Secret being
rotated — MUST thus be tried again at the tick after the file is in place,
without the configuration being touched. Such a file MUST be stamped before
the load reads it, as what its path leads to: its modification time, size
and permissions, the file a symbolic link resolves to, its identity (device
and inode) where the system gives it, or that there is none, so a swapped
`..data` link, and a file renamed over by another, are a change even when
the new file has the time and size of the old.

The files that a collector's `.proto` files import, which the configuration
does not name, MUST count among them too, through however many files: every
path the compile of the `proto_files` looked at on disk — a file it read,
where the import paths resolved it, and a place where it looked for a file
and found none, which for a missing import is every import path and for a
file found in a later import path each one before it. A reload refused for
an imported file that did not compile, was missing, or lacked what the
configuration uses MUST thus be tried again at the tick after that file
changes or appears. A file of the same name in a later import path than the
one it was found in, and the places where a well-known file
(`google/protobuf/*.proto`) that is built in was looked for, MUST NOT be
among them. Which files are imported is known only once the files that
import them have been read, so they MUST be stamped once they have, and a
file that changed between that reading of it and its stamp MUST reload at
the next tick, as a change made while a named file was being read does. The
descriptor files of the configuration that was read, named and imported,
MUST be watched while it is refused as they were stamped before it was
validated (above): one that changed at any moment since — mended after the
validation read it and before the reload was refused, say — MUST reload at
the next tick, and MUST NOT be stamped again as the refusal finds it.

A tick that finds nothing changed MUST NOT read the configuration, MUST NOT
compile a `.proto` file and MUST NOT log, with descriptor files in force as
without: it MAY only stamp the files. However many files changed since
the last tick, a tick MUST make one reload, logged as any other. Once the
configuration is in force, the files among these that are not descriptor
files — the `otlp.tls` files and the `web.basic_auth` files — MUST NOT
reload it: nothing in the configuration is checked against them, and what
uses them reads them again itself. Its descriptor files, named and imported,
MUST go on reloading it, as above.

The static target file MUST be held to the same. While the target file last
read is refused, whatever triggered that reload, the files that checking it
against the configuration opens MUST count among the files whose change
reloads it: the `request.protoset_file` and `request.proto_files` of the
collectors named by its targets that set a `request.message`, in the
configuration it was checked against and in the one in force, and the files
those `.proto` files import, as for the configuration. They MUST be
stamped before the check reads them, as above, the imported ones once the
files that import them have been read to learn which they are, so that one
that changes after the check read it reads the target file again; a tick
that finds them as
they were MUST NOT read the target file and MUST NOT log; and once the
target file is in force they reload it as descriptor files of the
configuration in force do, above. A target file refused
before that check — one that cannot be read as a target file, or is invalid
on its own — opens no other file, and no file but itself changing MUST read
it again. A target's own credential files are read at a scrape and MUST NOT
refuse a reload.

Enabling the watch MUST NOT weaken any reload rule: an invalid configuration, a
configuration that would disable OTLP while a loaded static target sets
`export_via_otlp`, a
collector name defined twice, and a pre-script that stops producing `data` MUST
all still be rejected with the last valid configuration left active.

When a disabled watch is configured, the exporter MUST NOT run a polling loop at
all.

### 24.1a Reloading on demand

The exporter MUST reload when asked, not only when the watch finds a change:

- On `SIGHUP`, always. The signal MUST be caught from the moment the process
  begins, before the configuration is read: one that arrives during the
  start MUST NOT end the process, as the default action of an uncaught
  `SIGHUP` would, and MUST cause one reload once the exporter has started.
- On `POST` or `PUT` `/-/reload`, when started with `--web.enable-lifecycle`,
  which MUST default to off. Without the flag the endpoint MUST answer `403`
  saying how to enable it; any other method MUST answer `405` with
  `Allow: POST, PUT`. The endpoint MUST be protected by `web.basic_auth` like
  `/probe` and the self-metrics path, and refuse a request of another
  site's page as every endpoint does (§ 42.5). It MUST answer `200` when every file was accepted,
  and `500` with the reason when one was rejected, the previous configuration
  staying in force.

Whatever its trigger — the watch, `SIGHUP`, `/-/reload` or a bundle of the
allocator — a reload that puts the configuration in force MUST say on its
`configuration reloaded` line, at `info`, under `changes`, the collectors
it added, removed and changed, and one that puts the static target file in
force on its `static targets reloaded` line the static targets: as
`collectors added: a, b; collectors removed: c; collectors changed: d`, the
lists that are not empty in that order, each sorted, or `no changes` when
none is. Each line MUST also name, as the list after those, the other keys of
its file whose values differ: `settings changed` with those of
`denied_targets`, `otlp` (unless its export is off before and after),
`rate_limits`, `secret_stores`, `web.basic_auth`, `web.self_metrics` and
`web.ui`, and
`static target settings changed` with those of `concurrency` and
`interval`. A collector MUST be changed when its fingerprint (§ 42.13)
differs, which the reload MUST read from those it works out to follow the
configuration, encoding no definition for it, a key it takes from its
file's `defaults` (§ 5.0b) as much as one it writes, and a static target when
anything in its entry differs. Each list MUST name at most 10 and count the
rest (`and 3 more`). A refused reload MUST NOT change what the last said.
The landing page (§ 23) MUST show the time of the last reload that put
something in force, and what it changed, both files' changes together, as
a table: a row for each list that is not empty, the configuration's before the
static target file's, each with what changed, how (added, removed or changed),
how many did, and the names, at most 10 with a count of the rest. A reload
that changed nothing MUST be shown as `no changes`, without a table.

After any reload, whatever its trigger, the per-collector state MUST follow the
new configuration when the reload is made: on the path that reloads, before
the reload returns or `/-/reload` answers, and without a probe having to ask
for it. Where it has not been, it MUST follow before it is next used. A removed collector's
self-metric series, per-request series, scrape-time histogram, the
statistics of its Python workers (§ 22.1a), cached results
and remembered failures MUST be dropped, so its series stop being exposed and
exported and Prometheus marks them stale, and a collector added again under
the name MUST start from zero. A probe or static target scrape that read the
removed collector in a configuration from before the reload, however far it
had come when the collector's state was dropped — waiting for a scrape slot,
about to count, at its target, running its script, or ending — MUST NOT be
counted in the counters, the scrape-time histogram, the Python worker series
or a per-request series of a collector
added again under the name, MUST NOT start a per-request series of the
removed collector, and MUST NOT leave statistics under the removed
collector's name for a collector added again to take over. A probe or scrape
of a collector the reload kept MUST be counted for it wherever it was at the
reload. A collector whose definition changed MUST keep its counters, those
of its Python workers among them, MUST
have its cached results dropped, since their keys carry the old definition,
and MUST have its remembered failures forgotten (§ 25.1), as a removed
collector's are, so that the first failure of the new definition is logged as
a first failure and not as a repeat of the old one's, and MUST have the
targets its `failure_backoff` was backing off from forgotten (§ 42.13c), as a
removed collector's are; an unchanged collector
MUST keep everything.

What a reload changed — the collectors and static targets it removed,
changed or left as they were — MUST be worked out before the lock of the
per-collector statistics is taken, which every probe takes to find its
collector's statistics and every read of the self-metrics takes: the lock
MUST be held only to drop and replace what the following changes, and the
exporter MUST NOT encode, hash or compare a collector's definition while it
holds it. Following a reload MUST work out the fingerprint of each collector
of the new configuration (§ 42.13) at most once and MUST NOT work out again
those of the configuration it had followed, which it MUST keep with that
configuration; a static target file reloaded alone MUST work out none. A
reload MUST work them out before it puts its configuration in force, once
the configuration has been read and checked, on the path that reloads and
with the configuration before it still in force, which probes MUST go on
being answered by meanwhile without waiting; with them it MUST work out the
fingerprints not yet worked out of the collectors of the configuration
followed that the new one still names. A reload that is refused MUST work
out none. Once a reloaded configuration is in force the exporter MUST NOT
encode or hash a collector's definition to tell what the reload changed,
on the path that reloads or on a probe's: a probe that comes before the
reload has followed its configuration MUST NOT wait for a fingerprint. The
schedule of the static targets, which starts a target again when the
definition of its collector changed (§ 42.14), MUST tell that by the same
fingerprints, those kept with the configuration followed, read only when
that is the very configuration it plans with, and MUST plan what it would
plan had it encoded each definition itself. It MUST NOT work out again a
fingerprint that is kept: after a reload of a configuration, whose
fingerprints the reload made, it MUST NOT encode or hash a definition, so
that each collector is encoded once in all for the reload, static targets
or none; a fingerprint that nothing had asked for yet, of the configuration
the exporter started with, it MUST work out once and keep with that
configuration, where the probes and the next reload find it made. To find a
collector of the configuration followed by its name — a probe its own, the
scrape of a static target and its debug scrape (§ 42.17) its target's, the
schedule the one whose fingerprint it reads — the exporter MUST NOT go
through the collectors of that configuration: where each is MUST be noted
once for the configuration, by the reload that works out its fingerprints,
before it is in force, or, for the configuration the exporter started with,
by the first to ask, and the collector found MUST be the one going through
them finds, the first of that name. A read of the per-request self-metrics, which finds the collector of
every static target in force to name the target's request (§ 22.1), MUST
find each so too, while the configuration it read is the one followed, and
MUST track the requests it tracked while it went through the collectors for
every target. Past the limit of tracked combinations (§ 22.1) such a read
offers again every static target whose request is not tracked, and making
room for one by dropping the combinations no probe or scrape asked for in
the hour MUST NOT go through the tracked combinations for each target
offered. It MUST go through them only when one that can expire may have
gone that long unasked, which it MUST tell without going through them, so
that a read goes through them at most once however many targets are left
over, and again only to drop one that has gone the hour unasked since; and
it MUST track, drop and count exactly what going through them for each
target did. The debug scrape of a static target MUST find its target, the
first of that name in the file in force, without copying the targets it
passes on the way, so that finding it allocates nothing however many targets
the file has, and MUST NOT write to the target it found. To tell whether a
static target of a name is one of the static target file followed — the
scrape of a static target that ends, before it publishes (§ 42.14), and a
read of the static targets endpoint that names targets, of every name it
gives (§ 42.14a) — the exporter MUST
NOT go through the targets of that file: the names its targets have MUST be
noted once for the file, by the following of the reload that put it in
force, before the lock of the per-collector statistics is taken, or, for
the file the exporter started with, when it starts; they MUST be kept only
for the file followed, so that they do not grow with the reloads; and what
is told MUST be what going through the targets tells, of the file in force
when it is asked: a name is told of a file exactly when a target of it has
that name, as it is written. For a file a reload has put in force and has
not followed yet, as for a configuration that is not the one followed, the
exporter MAY go through them as it did. The
fingerprints kept MUST NOT grow with the reloads: the exporter MUST keep
those of the configuration in force, and MAY keep those of one
configuration before it while probes still read that one. What was worked
out MUST be done only if, with the lock held, the configuration and the
static target file it was worked out for are still in force and the
configuration it was worked out from is still the one followed. Otherwise it
MUST be worked out again from what is followed then, so that a reload that
overtakes another's following is followed with it as one, or be found done:
a probe that needs the per-collector state while a reload works out its
following MUST NOT wait for a lock the reload holds, and MAY work out and do
the same following itself, of which exactly one MUST be done.

A read of the self-metrics MUST hold that lock only to find the statistics
of each collector of the configuration it read, and to make those of a
collector first heard of: it MUST read the collectors' names, and make what
it gives the statistics back in at the size the configuration says, before
it takes the lock, and MUST NOT copy a collector's definition to read its
name. What it gives back MUST NOT depend on that: every collector of the
configuration read, sorted by name, each with the statistics kept for it, or
with statistics retired and kept nowhere when a reload removed it between
the read of the configuration and the lock.

What a probe or static target scrape writes under its collector's name when
it ends MUST go nowhere once the collector it read is no longer the one in
force: a reload followed since has removed the collector, or changed its
definition, whether or not a collector is back under the name with the
definition it had. Its result MUST NOT be cached, for `cache.ttl` or for
`cache.stale_if_error`, so that it neither answers a collector brought back
under the name nor counts in the `limits.max_cache_entries` of the one now
there; its failure MUST NOT be remembered (§ 25.1) and MUST be logged at debug
level only, marked `"superseded":true`; and its success MUST NOT be logged as,
or count as, a recovery. The probe MUST still be answered with what it
collected. Whether the collector is still the one read MUST be decided by the
generations of the configurations followed, as for the statistics, and MUST
be asked under the lock of the cache, and of the failure log, with the
followed configuration replaced under those locks as the reload's drop is
made, so that nothing is written after the drop that the drop was to remove;
it MUST NOT take another lock on a probe's path. A probe or scrape of a
collector that every configuration followed since has had unchanged MUST
cache and log as it did, whichever configuration it read; one made with a
configuration that is not in force by a caller that does not say when it read
it MUST write nothing either. A failure that ends before the reload is
followed is one from before the reload: it MAY be logged and remembered, and
MUST be forgotten when the reload is followed.

The result a static target's scrape publishes (§ 42.14a), with the outcome
noted for its last success, MUST be held to the same, and to the target: it
MUST go nowhere, over OTLP included, once a reload followed since has removed
or changed the scrape's collector, or has removed the target or changed
anything in its definition, whether or not a target is back under the name as
it was. The static target file in force MUST therefore be followed with the
configuration, a reload of either alone included. So a scrape begun before
such a reload MUST NOT replace the result of the first scrape of the target
now under the name, however the two end. A scrape of a target that every
reload since has left as it was, with its collector, MUST publish as it did.

What a static target's scrape, and the schedule of its turns (§ 42.14a),
tells the failure log (§ 25.1) MUST be held to the target as well as to the
collector, as the result is: once a reload followed since has removed the
target or changed anything in its definition, its collector as it was, a
failure MUST NOT be remembered and MUST be logged at debug level only, marked
`"superseded":true`, and a success MUST NOT be logged as, or count as, a
recovery of the target now under the name. Following a reload MUST forget
what is remembered under the name of a static target the reload removed or
changed, as it forgets a changed collector's, under the lock of the failure
log with the followed configuration replaced under it, so that the first
failure of the new definition is logged as a first failure and not as a
repeat of the old one's. What is remembered of a target the reload left as
it was MUST stay, and so MUST what the static targets endpoint remembers of
a metric it left out and what a trip remembers under the address it went to,
which a probe of that address shares.

Whose a remembered failure is — which collector's, and whether a static
target's own — MUST be what the probe, the scrape or the schedule that
reported it said, kept with the failure, and MUST NOT be read out of the key
the failure is remembered under. Following a reload MUST therefore forget
exactly the failures of the collectors it removed or changed, and exactly
the own failures of the static targets it removed or changed — a failed
scrape, a skipped turn, a rule of the scrape — whatever a probe's target, an
address, a file's name, a metric name, an expression or `items` hold: what
is remembered of a probe whose target is the words `static target` and the
name of a static target, and of a file of a directory so named, MUST stay
when a reload removes or changes that static target.

A probe MUST NOT join a trip in flight (§ 42.13a) that was started by a probe
of another stay of its collector — one that read the collector before a
reload changed it and another changed it back, or before it was removed and
brought back — although the two have the same key: the trip writes under the
collector's name only what the probe that started it may, so the probe that
joined would have its result left uncached and its failure unremembered while
its own collector stands. It MUST make a trip of its own. Probes of one stay
MUST share as before, whichever configurations they read the collector in.

Both MUST reload the configuration, with its collector files, and the
static target file when there is one, whether or not they changed, under the
same rules as the watch (§ 24.1), and record the result in the reload
self-metrics (§ 22.0b). Every reload, whatever its trigger, MUST be logged with
the trigger — `watch`, `sighup` or `http` — and a rejected reload's line MUST
carry `file`, the path of the configuration or static target file rejected, so
an error that gives only a line number can be placed. With the watch on, a
rejected reload's line MUST also say, as `retried_when`, what the watch reads
that file again for, naming each of these that holds and nothing else: the
file itself changing, which for the configuration counts its collector
files; a file watched for it while it is refused (§ 24.1), when there is
one, the files a configuration names and the files those import each named
when there are such; and the other of the two files, when the file was
rejected only because it disagrees with the other as in force, which a
change to the other MUST then read again; and, after the changes, that the
file is read again at every tick while a file it reads cannot be read, when
it was refused for that (§ 24.1). For a target file that waits, a
change to the configuration is one to its file, to a collector file or to a
file a refused configuration is tried again for, and not one to a descriptor
file of the configuration in force (§ 24.1). Without the watch nothing is read
again until a reload is asked for, and the line MUST NOT carry
`retried_when`. Reloads MUST be
serialized, so two triggers at once never interleave. The Helm chart MUST expose the flag as a
value (SPECIFICATION-CHART.md § 33.10).

The configuration and the static target file are checked against each other,
so they MUST be put in force as one pair, in one step: when a reload accepts
both, no reader may find the new one of the two in force with the old other.
Whatever needs both — a static target scrape above all — MUST read the pair
once rather than each on its own, and a scrape MUST use the configuration
its target was read with. Validation MUST NOT write into a configuration or
a static target file in force, which scrapes are reading: whatever spelling
it normalizes — a target's `accept_status`, `retry.statuses`, `accept_codes`
and `retry.codes` — MUST be written once, when the file is loaded and before it
is in force, and the check of the target file against the configuration,
which a reload repeats on the file in force, MUST only read both. That check
MUST NOT go through the configuration's collectors for each target, which
for as many targets as collectors costs the square of their number: where
the collectors are MUST be noted once for a check, by their names, and each
target's collector found there, the one going through them finds, the first
of that name, so that the check accepts what it accepted and refuses a file
for the same target and with the same message. Nor may the check find the
placeholders of a collector's request (§ 42.10a, § 42.10b) again for each
target that names the collector, or read which keys a target's `request`
block can set from their declaration again for each target: the
placeholders MUST be found once for each collector in a check, and the keys
once, with the same verdict and the same message as before. The collectors
whose descriptor files the check opens (§ 24.1) MUST be found the same way, once
for each configuration the file is checked against, and only once a target
sets a `request.message`: a target file in which none does MUST NOT have
the collectors gone through for it at all. A reload MUST check each pair of
a static target file and a configuration it asks about at most once — the
pair it read, a file it read with the other in force, the pair a file is
refused for — and asked about the same pair again MUST give the verdict the
check gave, the same error; a target file read alone MUST have the
configuration in force gone through once to find those collectors, not
once as the configuration read and again as the one in force. A reload
that changes a collector's definition MUST make that collector's static
targets due again (§ 42.14).

### 24.2 Validation of metric rules

Everything about a metric rule that can be known before a scrape MUST be
checked when the configuration loads — at startup, on reload and by `--dry-run`
— with a message naming the collector, the rule and, where it applies, the
label. A rule MUST be named by its metric name, as in `collector "node"
metric "up"`. A rule that has no name to be named by — `name` left out,
written `""` or nothing but blanks — MUST be named by its place among the
collector's `metrics`, counted from 1, as in `collector "node" metrics rule
2`, in every message of the load about it: that it has no name, `collector
"node" metrics rule 2 has no name`, which a rule of any transform but
`prometheus` is refused for, and whatever else is wrong with it, since
`metric ""` says which rule of thirty it is to nobody. A name that is no
metric name for another reason MUST be quoted as written, and a message
about a rule that has a name MUST read as it did before this rule. What is
checked:

- A declared metric name MUST be a valid Prometheus metric name and MUST NOT
  start with `__`. Under `name_escaping` `underscores` or `values` it, and
  every other name the collector writes, MAY be any name that is not blanks
  alone and is not exported starting with `__` (§ 21.1).
- Every expression MUST compile in its transform's language: jq and yq value,
  `items` and label expressions (compiled, not only parsed, so an undefined
  function or variable is caught); regular expressions; CSS selectors, which
  goquery would otherwise silently treat as matching nothing; XPath expressions
  and relative label expressions, with the collector's namespaces, all but a
  label that is one attribute read by its name (§ 11); and a prometheus
  transform's patterns, `include` and `exclude`.
- `labels_from` MUST be refused on a rule of any transform but `jq` and
  `yq`, and its expression MUST compile.
- A rule MUST name each of its labels once, under every transform: a second
  label of a name, with a `value` or an `expression`, MUST be refused naming
  the rule and the label, since a series has one label of a name and the
  later of the two would be that label while the earlier was lost.
- A regex metric's expression MUST have at least one capture group — the
  value is the group named `value`, or else the first, and the error says so
  — and MUST NOT have two groups named `value`.
- A rule's `time_format` MUST be a name or a layout with a year, a month and
  a day, no blanks around it and `PM` beside the hour of a 12-hour clock, and
  its `time_zone` a known zone; `time_zone` without `time_format`,
  `time_format` beside `value_map`, and `time_format` on a `python` or
  `prometheus` rule MUST be refused (§ 18.1).
- A regex label MUST name a capture group the regex has, by number or name.
- A prometheus transform's `rename` targets MUST be valid metric names.
  `include`, `exclude` and `rename` MUST be rejected on any collector other
  than a prometheus transform without `metrics` rules, rather than ignored.
  An entry of `include` or `exclude` MUST NOT be the empty string or nothing
  but blanks (§ 6).
- A label of a `python` rule MUST NOT set `value` (§ 18.1).
- Two rules of a collector MUST NOT be the same rule (§ 18.1).
- The `expression` of a `prometheus` rule MUST NOT match the `name` another
  rule of the collector passes on the metric of, where the two give its
  series one name and the same labels, but for a rule that its `type` keeps
  to the histograms or the summaries (§ 18.1).
- `transform.labels` keys and `rename_labels` targets MUST be valid label
  names, and two `rename_labels` entries with one target MUST be rejected.

- A `{{param_...}}` placeholder (§ 42.10a, § 42.10b, § 42.10c) in a setting
  of a collector where a probe's parameters are not filled in MUST be refused,
  naming the field — `request.bearer_token`, `request.basic_auth.username`,
  a credential or TLS file, `request.tls.server_name`, a prometheus
  transform's `include` or `exclude`, a `value_map`, a key of
  `transform.labels`, a label's `name`, the `value` of a label that also
  sets `expression` — since it would be sent or exported as written, and the
  refusal MUST name the label values among the places that are filled. The
  values of `transform.labels` and the `value` of a rule's static label are
  filled (§ 42.10c) and MUST NOT be refused; a placeholder of one that is
  not well formed MUST be, naming the collector and the value, a rule
  without a name by its place. Every string the collector holds MUST be checked but
  those written in a language of their own, where the text `{{param_` is that
  language's and no placeholder: `transform.script` and
  `transform.pre_script`, a metric's `items`, `expression` and `description`,
  and a label's `expression` MUST NOT be searched, so that a Python f-string
  (`f"{{param_x}}"`), a jq string, a regex matching the text and a
  description naming a parameter load and run as written; nothing fills a
  placeholder there. The fields that are filled in MUST be asked of the code
  that fills them rather than listed a second time, so the check stays
  complete as fields are added. Braces that open no `param_` placeholder are
  text.
- A limit that is a whole number — the `limits` counts and lengths,
  `max_concurrent_probes`, `retry.attempts`, `max_files`, the OTLP and static
  target counts — MUST NOT be negative and MUST be written as a whole number:
  a negative one MUST be refused naming the key and the value, and a number
  with a fraction, such as `max_metrics: 0.5` or `max_concurrent_probes: 1.9`,
  MUST be refused naming the key, the value and the line, in the
  configuration, a collector file and the static target file alike, rather
  than becoming the default or losing its fraction. A whole number written
  as `4.0` or `1e3` is one, and MUST be read by its digits and not as the
  floating-point number nearest to it: `9007199254740993.0` is that number,
  and `9.223372036854775807e18` is 2^63 - 1. A whole number so written that
  the key's integer does not hold, under -2^63 or from 2^63 (`1e19`, `-1e19`,
  `9.223372036854775808e18`), MUST be refused once, naming the key, the
  number as written and the range, never wrapped around or read otherwise on
  one platform than on another; one it holds MUST then be checked as the
  key checks the same number written with digits alone, in the same words.
  A number with a fraction MUST be refused however small the fraction
  (`1.00000000000000000001`). A number so written past the range of a
  floating-point number (`1e400`), which YAML 1.2 reads as a number and the
  YAML decoder as text, MUST be refused as past the key's integer, in the
  same message; in quotes or tagged `!!str` it is text. Such a number MUST be
  written into the key the YAML decoder decodes it into: a key written as an
  alias is the key its anchor holds, not the anchor's name, and a message
  MUST name it so. A whole number written with digits alone MUST
  be read as the YAML decoder reads it. A negative `limits.script_timeout` MUST be
  refused. 0, like a limit left out, keeps its meaning: the default. A
  `limits.script_timeout` that is set MUST be at least 1ms, under which a
  script's time measures the pipes to its worker and the machine's load more
  than the script, and a smaller one MUST be refused naming the collector,
  the key, the value, the least and the default. A
  `limits.max_output_bytes` that is set MUST be at least the 38 bytes a
  Python script that emits no metric answers in, and a smaller one MUST be
  refused naming
  the collector, the key, the value in bytes, the least and the default
  (§ 16.7). The check of the limits MUST say of every other set of limits
  what it said, which a test MUST show against the check as it was.
- A mapping key YAML reads as null — `null`, `~`, or an empty key — in any
  mapping of names to values, such as `value_map`, `headers` or `labels`,
  MUST be refused naming the mapping and the line, since the decoder would
  drop the entry; quoted, it is that text.
- A mapping key that is a sequence or a mapping, or an alias of one,
  anywhere in the configuration, a collector file or the static target
  file — a block merged in and an `x-` block nothing uses included — MUST
  be refused before the file is decoded, each such key at its line, as in
  `line 3: a mapping key is a sequence; only scalar keys (text, numbers,
  booleans, null) can be read`, a collector file's error naming the file as
  its other errors do; two of a kind on one line MUST be said once. A file
  without such a key MUST load, or be refused, as it was, which a test MUST
  show against the load without this refusal.
- A value YAML reads as none — nothing after the colon or the dash, `null`
  or `~`, in any spelling YAML takes for them — MUST be refused wherever a
  file takes a value: at every key the configuration, a collector file and
  the static target file have, required or not and whatever it takes, a
  block and a list among them; at every entry of every list; and at every
  value of every mapping of names to values. The decoder takes such a key
  for the key left out, or, of a static target's `request.path` and
  `request.body`, for one written `""`, drops such an entry, so that a rule
  meant under a bare dash is missing with nothing said, and takes such a
  value of a mapping for `""` or 0. The error MUST name the line and the
  place — the key, as in `line 7: ttl has nothing after its colon, which
  YAML reads as no value at all; write its value, or take the key out`, the
  list and the entry's place in it, counted from 1, as in `line 12: metrics
  entry 1 is a dash with nothing after it, …; write a metric rule there, or
  take the entry out`, or the mapping and its key — and MUST say how the
  value is written and what to do. Each such value MUST be reported, in the
  order of the file, beside whatever else the decoding refuses, and the
  checks of the configuration that come after decoding are not reached. The
  check MUST be of every key the files' types have, found from the types the
  schemas are generated from and not listed by hand, so that a key added
  later is held to it. A top-level `x-` key (§ 24.2a) is the file's own, and
  MAY hold such a value; text that is empty, `""`, is a value.
- A value MUST be written as the kind its key takes, in the configuration, a
  collector file and the static target file alike, and what a key takes MUST
  be what its schema says (§ 24.3), read from the schemas the files' types
  generate and not listed by hand. The decoder hands a key of text the text
  of whatever is written. A key of free text — one the schemas hold to no
  allowed values and no pattern: a description, an expression, a label's
  `value`, a header, a query parameter, a body, a path, a value of a mapping
  of names to text — MUST take a scalar YAML reads as a boolean or a number
  as the text it spells, so that `value: 1` and `description: 404` need no
  quotes, and a key of a mapping is text however it is written
  (`value_map: {1: running}`). A key the schemas hold to text alone — one
  with allowed values or a pattern, and the few they say are text
  themselves: a collector's, a rule's, a label's and a static target's
  `name`, `metrics_prefix`, `name_escaping`, `request.type`, `method`, `rpc`
  and `descriptors`, `decoder.type`, `transform.type`, the error policies, a
  rule's `type`, `error_mode` and `time_zone`, `decoder.csv.delimiter`,
  `decoder.graphite.value` and `invalid_lines`, and an entry of
  `collector_files`, `redirect_trusted_hosts`, `accept_codes`,
  `retry.codes` and `transform.libraries` — MUST refuse
  such a scalar, which the decoder took as its text, so that `name: true`
  was the name `true`: `line 9: name is written true, which YAML reads as a
  boolean, not as text; to use that text there, quote it: "true"`, naming
  the line and the key, or the list and the entry's place in it, how the
  value is written and whether YAML reads it as a boolean or as a number. A
  key the schemas hold to allowed values MUST be told those values in place
  of the advice to quote, which would not make the value one of them: `line
  5: type is written 1, which YAML reads as a number, not as text; write one
  of dns, graphite, grpc, http, icmp, kubernetes, ldap, localfile, ntp, redis, s3file, snmp, sql, sshexec, sshfile, tcp, tlscert`. A
  rule's and a label's `name` are among them under every `name_escaping`. A
  key that takes a boolean MUST take `true` and `false`, in the three cases
  YAML reads as one, and MUST refuse the words YAML 1.1 read as booleans —
  `y`, `yes`, `on`, `n`, `no`, `off` and their capitalised and upper-case
  forms, quoted or not — which are text to YAML 1.2 and to an editor and
  which the decoder took for booleans: `line 3: enabled is written yes,
  which YAML reads as text, not as a boolean; write true`, saying which of
  the two the word was read as. Text MUST be taken wherever text is, a date
  written without quotes and those words among it; a number or a boolean in
  quotes is text, and the decoder's own refusal of it at a key of numbers or
  booleans stands. Each such value MUST be reported, in the order of the
  file, beside whatever else the decoding refuses, and a document that
  writes none MUST load or be refused as before, message for message. A
  test MUST name the keys held to text alone, so that a key that comes to be
  among them, or to leave them, is seen.
- These four checks MUST look at the values the decoder uses (§ 24.2a): with
  a merge key, the mapping's own key and not the merged one it replaces,
  wherever the merge key stands, and of a list of merges the first that sets
  the key, a merged mapping's own before what it merges in itself. A
  fraction in an anchor that every mapping using it overrides MUST NOT be
  refused; one that is used MUST be, at the line it is written on. A null
  key replaces nothing and is replaced by nothing, so one merged in MUST be
  refused.

An error about an expression MUST quote it: `collector "a" metric "x"
expression ".foo[": unexpected EOF`, as a CSS selector's and an XPath's do.

Every mistake found MUST be reported in one run, not only the first: the
mistakes of every collector, and of every rule of a collector, and of every
collector file, in the order of the files, collectors and rules, one per line.
A collector file that cannot be read MUST NOT keep the collectors of the
others from being checked. Within a collector the settings the rest depend
on — the request, limits, cache, formats and error policies — MAY stop that
collector at its first mistake, and within a rule its own settings — type,
name, labels — at its first; the rule's expressions MUST then each be checked.
Past 20 mistakes the rest MUST be counted (`and 5 more problems`) rather than
listed; `--dry-run` MUST list every one as an error of its own.

### 24.2a Decoding errors

A configuration, collector or static target file that cannot be decoded
MUST be refused with errors in the file's own terms, never the
implementation's: each names its line and says what was wrong there — an
unknown key and where it was found (`in a collector`, `in retry`, `in a
static target's request`), a value of the wrong kind with what was
expected (`a duration such as 30s`, `a whole number`, `a list of values`,
`true or false`) and what was found (`a list`, `a mapping`, `a string`,
`the number 3`). A string found MUST NOT be quoted back: under
`--config.expand-env` it may be a secret an environment reference put where a
mapping belongs, and the message reaches the log and the reload status; the
line number says where it is. A message MUST NOT name a Go type or package or a
YAML tag. An unknown key that is a slip away from one its block takes MUST be
told with that key (`(did you mean "request"?)`), and one as near to two of
them alone. A file that is not YAML MUST be refused with the line the mistake
is on, such as that of the key indented unlike the others of its block or of the
alias of an anchor that is not there, not with the line its block begins on; for
a quote or a bracket that is not closed, that is the line it opens on. Every
error in the file MUST be reported at once, joined by `; `,
rather than only the first, in the order of the file within a block, and on
one line by the column of the key, or the entry of a list, each is about. A
block that checks its own keys — `cache`, `failure_backoff`, `request.tls`
and a static target's `request` — MUST say every unknown key and every value
of the wrong kind it holds, not stop at its first unknown key, and neither it
nor a `cache` or `failure_backoff` written as one value MUST end the reading
of the rest of the file. A value of the wrong kind, which the YAML decoder says with its line alone,
MUST be placed at its own key, not where the block around it begins, so that
on a line such as `defaults: {bogus: 1, limits: {max_metrics: x}}` the
unknown key comes first, in the defaults block, a collector's `request`
block and a block an `enabled` key switches on alike, and loading the same
file again MUST give the same order; the
exception is an unknown key of a collector's `request` block that a key its
type does not take comes before, which MUST be left to be refused once that
key is gone, so that the error names the first in the file (§ 5.1). A key
of a collector's `request` block that its type does not take MUST be refused
as such whatever its value: a value of the wrong kind for the type that
takes it, such as `starttls: true` in an `http` collector, MUST NOT be refused for its kind before it, neither by the
decoder's word nor by the words of what text YAML read as a boolean or a
number, which would tell the values of another type's key; a mistake of
another key that is on the same line MUST still be said. A YAML syntax error is reported as the YAML
parser words it.

Unknown keys MUST be refused everywhere in these files, including in blocks
decoded by custom code such as a static target's `request`, where they
would otherwise be ignored without a word. The one exception is a top-level
key of the configuration, a collector file or the static target file that
begins with `x-` and has more after it: it MUST be ignored, whatever it holds,
and the rest of the file decoded and checked as usual, so the file can keep
YAML anchors (`&name`) there for the rest of it to reuse with aliases
(`*name`) and merge keys (`<<: *name`), such as the request and transform
several collectors share. An `x-` key anywhere below the top level, and a bare
`x-`, MUST be refused as unknown keys. The published schemas MUST accept such
top-level keys through `patternProperties`. With environment expansion on, a reference inside a
top-level `x-` block MUST be expanded only when an alias outside the `x-`
blocks uses what the block defines, directly or through other aliases; an
unused block's references MUST be left alone, their variables not required.
Aliases and merge keys MUST work
in all three files as YAML defines them: a key set beside a merge replaces the
merged value of that key whole, and of a list of merged mappings the first
that sets a key supplies it. They MUST work in every mapping, including
the blocks decoded by custom code — a collector's `cache`, a static target's
`request`, `otlp`, `web.basic_auth` and the top level of a collector file —
with `<<` taking one mapping or a list of them. Wherever the exporter looks
at a mapping's keys itself, a key a merge supplies MUST count as a key of
the mapping: an unknown one MUST be refused as if written there, at any
depth and through an alias, and a `path` or `body` merged into a static
target's `request` MUST replace the collector's as one written out does. A
quoted `"<<"` is an ordinary key. Wherever the exporter looks at a mapping's
keys itself, a key written as an alias of an anchored scalar (`*k : value`
with `&k ttl` elsewhere) MUST be the key its anchor holds, as the YAML
decoder reads it, not the anchor's name: it MUST be accepted where that key
is, a `path` or `body` so written MUST set that key of a static target's
`request`, and a message about it MUST name that key, an unknown one
included. A top-level alias key whose anchor holds an `x-` key MUST be
ignored as one written out is, by environment expansion too. An alias of
`<<` is the text `<<` to the decoder and MUST NOT merge: it is an unknown
key.

Each of these files MUST hold one YAML document. A second document after a
`---` MUST be refused naming the line it starts on, since it would otherwise
be ignored without a word. A leading `---`, and a final `---` or `...` with
nothing after it but comments, MUST be accepted.

### 24.3 Configuration schema

The repository MUST publish a JSON Schema (draft 2020-12) of the configuration
file, `configs/config.schema.json`, so editors can complete keys, show descriptions and
flag unknown keys and invalid values. It MUST be generated from the Go
configuration structs, with the allowed values, patterns, required keys and
descriptions the structs cannot express added by path, so a key added to the
configuration cannot be missing from it. `--print-schema=config` MUST print the
schema of the running binary — its `request.type` values are the request types
that binary was built with (§ 5.1) — and exit 0.

A test MUST fail when the committed file differs from what the code generates
in a build with every request type, which is the build the committed files
describe (§ 5.1),
when a key the configuration reads is missing from the schema or the schema has
a key the configuration does not read, when any shipped configuration (the
examples, the demo configurations and the chart's default configuration) does
not validate against it, and when it accepts any of a set of invalid documents.
The example configurations in `configs/` MUST begin with the
`yaml-language-server` modeline pointing at the published schema.

The configuration schema MUST require `collectors` or `collector_files`, each
non-empty when it is the one present. The repository MUST also publish
`configs/collector-file.schema.json`, the schema of a collector file (§ 5.0): a required,
non-empty `collectors` list, `defaults` and no other key, its collectors described by the
same rules as the configuration's, which a test MUST check. Both schemas MUST
describe `defaults` (§ 5.0b) with exactly the keys it takes, each by the rules
of the collector's key it sets, which a test MUST check.
`--print-schema=collector-file` MUST print it and exit 0; a test MUST fail when
the committed file differs from what the code generates.

The repository MUST likewise publish `configs/static-targets.schema.json`, the schema
of the static target file (§ 42.14), generated from the Go target structs
with its own rules by path, and `--print-schema=static-targets` MUST print it and
exit 0. A test MUST fail when the committed file differs from what the code
generates, when the example target file does not validate against it, and when
it accepts any of a set of invalid target files; the example target file MUST
begin with the modeline pointing at it.

The schemas and the example configurations MUST live together in `configs/`,
not at the repository root, and the schemas' published addresses MUST be under
it. `make schemas` MUST regenerate all three, and the target allocator's two
(§ 42.14d).

A key the schemas hold to a set of words MUST be taken by the exporter in the
spelling the schemas take and no other, so that a file an editor marks is one
the exporter refuses: `request.type`, `transform.type`, `decoder.type`, the
three `error_handling` policies, a rule's `error_mode`,
`request.pagination.type`, `request.descriptors`, `decoder.graphite.value`
and `decoder.graphite.invalid_lines` in lower case and without blanks around
them, and `request.method`, a collector's and a static target's, in upper case
or lower case; any other spelling MUST be refused at load naming the values
taken. A key whose values the exporter matches in any case, as a standard or
its own documentation has them — `request.driver`, `request.record_type`, a
header name, an `allowed_schemes` entry, a gRPC status code of
`retry.codes` or `accept_codes` — MUST be taken in any case by the schemas
too, and the schemas MUST refuse what the exporter refuses there: a gRPC
status code's entry that names no code, or `OK`, MUST be refused by the
schemas' pattern as by the load.

The schema describes the canonical spelling, and MUST allow an unquoted number
or boolean where the exporter reads free text, since YAML reads `expression: 1`
as a number. A key with allowed values or a pattern MUST be a string alone,
a rule's and a label's `name` among them whatever the collector's
`name_escaping`, and the exporter MUST refuse a number or a boolean there as
the schema does; a boolean key MUST be a boolean alone, and the exporter
MUST refuse the words YAML 1.1 read as one (§ 24.2). A test MUST read every
place of the three committed schemas where a single value is written — each
key, each entry of a list, each value of a mapping — and put a boolean, a
number, such a word and a quoted number or boolean at it through the schema
and the exporter, and require that the schema finds a problem at the place
exactly when the exporter refuses what is on its line while reading the
file; the tables of keys MUST put each of their keys through both written
`true` and `1` as well. The exporter's reader takes a few more spellings
for a number than YAML 1.2 does, such as `1_000` and `0b101`, which an
editor reads as text and the exporter MUST refuse as numbers at a key of
text alone: the documentation of the schemas MUST say so. Startup
validation remains the authority on what is valid.

Where a schema can tell, it MUST refuse what the exporter refuses, and a test
MUST put a table of documents through both the committed schema and the
exporter's loader and require the same verdict of each, for at least:
`decoder.csv.delimiter`, a string of at most one character (`maxLength`,
which counts characters, so a tab or a letter of several bytes is one) that
is not a double quote, a carriage return, a line feed, NUL or U+FFFD; the
sizes of § 5.0a; the blocks an `enabled` key switches on (§ 42.1), every
key of which the test MUST try; and durations, in a key of each kind — one
that takes zero, one whose zero is its default, and the target file's
required `interval` — of each of the three schemas. A duration key's pattern
MUST take what the exporter reads as a duration that is not negative, and
beyond that only a duration too long to be held: numbers with units, each
number with a digit before or after its point, or a bare `0`; a `+` before
any of them; and a `-` only before a zero written with no other digit, such
as `-0s`. YAML reads an unquoted `0`, `+0` or `-0` as a number: the exporter
MUST read it as the duration zero it spells, and a duration key of the
schemas MUST take the whole number 0 beside the text, and no other number,
through the one description every duration key shares, which a test MUST
check of every duration key of the three schemas, found by its type. A
number that is not zero has no unit and MUST be refused by both:
`timeout: 30` is no duration, not 30 of anything. No key takes a negative
duration, so `timeout: -5s` MUST be
refused by the schema as it is at the load. A duration written with a `-`
and a digit other than zero is negative however small: the exporter MUST
read one that rounds to zero, such as `-0.4ns`, as negative, so that each
key refuses it as it refuses `-1ns`, and the pattern with it. Only
`otlp.timeout` and `otlp.interval` MUST take a negative duration, in a block
with `enabled: false`, which the exporter keeps unchecked, and MUST refuse
it with `enabled: true`. A duration too long to be held — more than
2^63 - 1 nanoseconds, some 292 years, such as `2562048h` — is written as
one, which is all a pattern can tell: the schemas take it, it stays the
exporter's to refuse, as no duration, the test MUST hold both to that, and
the documentation of the schemas MUST say so. A zero that YAML reads as a
number and that is not written `0` — `0.0`, `00`, `0x0`, `0e0` — reaches a
schema as the number 0, which it takes, while the exporter reads what is
written and MUST refuse it as no duration; the test MUST hold both to that
by name too, and the documentation MUST say it. These two MUST be the only
differences in how a duration is written. A duration key with a least MUST
be held to it by the schemas as far as the digits of a duration of one part
tell it, by a `not` of the text of one number and one unit whose number is
under the least divided by the unit, generated from the constant the loader
checks against: `limits.script_timeout` 1ms, `request.keepalive_interval`
1s, an `sql` collector's and target's `connections.keepalive.interval` 1s,
the static target file's `interval` and a target's `interval` 1s,
`otlp.interval` 1s in a block that is switched on, the allocator's
`refresh_interval` 1s, and `failure_backoff`'s `initial`, `max` and
`min_budget`, which MUST be more than zero. Where zero is the key's default,
zero and a part that comes to no whole nanosecond (`0.5ns`) MUST stay taken;
where it is not, the schemas MUST refuse zero however it is written, the
number 0 and `-0s` and `0s0m` too, as the exporter does. A duration of
several parts under the least, such as `400us400us`, whose parts a pattern
cannot add up, and that `failure_backoff.max` is not shorter than `initial`,
MUST stay the exporter's to refuse, and the documentation of the schemas
MUST say so. A test MUST check the generated patterns against the
exporter's reading of numbers around each least in every unit, and the test
of the two verdicts MUST hold both to a duration under the least of each
such key. What else a schema cannot tell MUST be said in the key's
description and stay the exporter's to refuse: the range of a size. A key of
any other whole number
takes a number written with a point or an exponent as the whole number it
equals, to the exporter as to a schema (§ 24.2): the range of the key's
integer, from -2^63 to 2^63 - 1, which no schema of the exporter bounds, and
a fraction past the digits of the floating-point number a schema is handed,
such as `1.00000000000000000001`, stay the exporter's to refuse, the
documentation of the schemas MUST say so, and a test MUST put such numbers
through both. An entry of `request.accept_status`, and of
`request.retry.statuses`, written as a number is the status it equals to both (§ 5.0), which the tables of keys MUST show of a
number with a point, an exponent, in hex, in octal, with an underscore, and
with a sign and leading zeros; the spellings of a number the exporter's
reader takes beyond YAML 1.2, such as `5_03`, are text that is no status to
an editor, which the documentation MUST say. Text the exporter takes as an
entry and the pattern of an entry refuses — blanks around the digits, and in
quotes a `+` or leading zeros before them — stays a difference of the two,
an editor flagging what the exporter takes as the status the digits read as
(`"0503"` and `"+503"` are 503). A number past the range of a floating-point
number, such as `1e400`, is a number to both, which the exporter refuses at a
key of a whole number (§ 24.2).
A size written as an unquoted
number with an exponent or a fraction of zero (`1e3`, `1.0`) is the whole
number it equals, to the exporter as to a schema (§ 5.0a). The least of
`limits.max_output_bytes` (§ 16.7) MUST be in the schemas of the
configuration and of a collector file as far as a schema can tell it: a
number at the key MUST be 0 or at least 38, with the least taken from the
constant the loader checks against, so that `1`, `37`, `1e1` and `26.0` are
refused by both and `0` and `38` taken by both, which the test of the two
verdicts MUST show. So MUST the least of
`limits.max_response_bytes`, 1KiB (§ 20), from the constant the loader
checks against: `1`, `1e1` and `1023` refused by both, `0` and `1024` taken
by both. So MUST the least of `limits.max_script_memory`, 32MiB, and of
`otlp.batch_max_bytes`, 64KiB, in a block that is switched on. A size
written as text — in quotes, or with a unit, such as `"26"`, `20B`,
`0.01KiB` or `16MiB` — MUST be held to the least of such a key by a `not` of
the text of a number, with a unit or without, that comes to at least a byte
and under the least, read from its digits, so that it is refused by both;
one that comes to no byte, such as `0.5B`, is the zero, and the default, to
both. The test of the two verdicts MUST hold both to it. The other sizes
MUST stay described as every size is.

A `tls` block MUST be held by the schemas to a client certificate with its
key or neither, `""` being a file left out, as the exporter refuses one of
the two alone when the configuration loads: a collector's `request.tls` and
`request.login.tls`, a static target's, and `otlp.tls` in a block that is
switched on. A collector takes a file its file's `defaults` write, so a
collector MUST be held to the file of the two the defaults do not write, and
the `defaults` block to neither; of defaults that write one and a collector
that writes neither, the exporter alone MUST refuse it. A request's
credentials MUST be held by the schemas to what the exporter refuses of
them, a collector's and a static target's: `bearer_token` beside
`bearer_token_file`, a Basic
credential beside a bearer token, a `basic_auth` that writes its username or
its password beside the file of it, and one whose `username_file` or
`password_file` is blanks alone. So MUST an `http`
collector's `pagination` keys of another way of paging (§ 5.1, Pagination), a `grpc`
collector's descriptor files beside another source of `descriptors`, or
that source without its files, and a `python` transform without a `script`.
A test MUST put documents of each through the committed schemas and the
exporter and require one verdict of both.

The names of `request.headers`, a collector's and a static target's, and of
`otlp.headers` in a block that is switched on, MUST be held by the schemas to
what the exporter takes (§ 42.10): an HTTP token, letters, digits and
``!#$%&'*+-.^_`|~``, that is not `Accept-Encoding` in any case; two names
that are one header in different case stay the exporter's to refuse, as a
schema sees each name alone. The names of `request.query` MUST be held to
text of at least a character with no control character, and an entry of
`request.forward_headers` to a header name, with blanks around it or not,
that is none of the headers a probe never forwards (§ 42.4), each taken from
the list the exporter goes by. The tables of keys MUST show each of them,
and the schemas as they were, which took any name.

A key written as the empty string MUST be the key left out, to the exporter
and to the schemas alike, and CONFIGURATION.md MUST say so once, where it
describes the schemas. An optional key that the schemas hold to a set of
values or to a pattern MUST take `""` beside them, in one form each — `""`
last among the allowed values, and `^$|` before the pattern — and the
exporter MUST load it as the key left out: `decoder.type`, `name_escaping`,
`request.method`, `request.descriptors`, `request.rpc`, the three
`error_handling` policies, a rule's `type`, `error_mode` and `name`,
`metrics_prefix`, `decoder.graphite.value`,
`decoder.graphite.invalid_lines`, `otlp.compression`, and a static target's
`name` and `request.method`. A rule of the schemas about a key MUST go by
the key being written with a value other than `""`, not by its being there:
a label MUST have exactly one of `value` and `expression` so written, and
its `expression` MUST NOT be text of nothing but blanks (§ 18.1), which the
schemas MUST refuse by a pattern of the blanks `strings.TrimSpace` takes
off, under `not`, so that the key keeps the types it takes and `""` stays
the key left out; a
`grpc` collector MUST have `rpc` so written, and `descriptors` unless its
`rpc` names a method of `grpc.health.v1.Health`; a `localfile` collector
MUST have `root` so written; and every rule of a collector whose transform
is not `prometheus` MUST have `name` so written. The rule
of a block that `enabled` switches on (§ 42.1) goes by the keys the block
has, to both, so a key written `""` there still needs `enabled`. A key the
exporter requires MUST be refused by both written `""`, as it is left out:
`transform.type`, `request.type`, a collector's and a label's `name`, and a
static target's `collector`. A duration and a size have no empty form, and
MUST be refused by both written `""`; so MUST an empty entry of
`collector_files`, `request.accept_status`, `request.retry.statuses`,
`request.allowed_targets`, `request.denied_targets`,
`request.redirect_trusted_hosts`, `transform.include`, `transform.exclude`
and `transform.libraries`, and an empty key of a
`value_map`, of `request.metadata`, `request.headers` and `request.query`,
of a static target's `params`, `labels` and `request.headers`, and an empty
entry of `request.forward_headers`. An entry of `transform.include` or `transform.exclude` of nothing
but blanks MUST be refused by both too (§ 6), by the pattern a label's
`expression` is held to. A label of a rule of a collector whose
`transform.type` is `python` MUST NOT have `value` written with a value other
than `""`, to the schemas as to the exporter (§ 18.1), and MUST have
`truncate: true`; a rule of such a collector MUST NOT have `type`,
`description` or `error_mode` so written, nor `required` at all, a boolean
having no empty form. A rule's `expression` of a collector whose
`transform.type` is `prometheus` MUST NOT be text of nothing but blanks, by
the pattern a label's `expression` is held to (§ 18.1), and a rule of such
a collector MUST have `name` or `expression` written with a value other than
`""` (§ 18.1).

A key written with no value at all — nothing after its colon, `null` or
`~` — is not the key written `""`, and MUST be refused by the schemas and
by the exporter alike, as an entry of a list and a value of a mapping so
written MUST be (§ 24.2): null is none of the types a key of the schemas
takes, and the exporter MUST NOT take what they refuse. The schemas were
not widened to take null at each optional key: that makes every key's type
a list with `null` in it and every rule about a key being written a rule
about its not being null either, some quarter more of each schema, and an
editor would no longer flag a key left empty by mistake. A test MUST find
every key, every list and every mapping of names to values from the
committed schemas themselves, in the configuration, a collector file and
the target file, and hold the schema and the exporter to refusing a
document that writes that one place with nothing, with `null` and with `~`,
the exporter by the line and the place; and the tables of constrained keys
(below) MUST put each of their keys through both written `null` and `~`.
The test's own validator MUST read null as a JSON Schema validator does, as
of the type `null` alone.

A rule's `name` and a label's `name` MUST be classic names to the schemas
where the exporter holds them to that (§ 21.1) and any name that is not
blanks alone where it does not: the pattern of each MUST stand under a rule
of the collector that holds unless its `name_escaping` is `underscores` or
`values`, and the keys' descriptions MUST say so. That a name is not
exported beginning with `__`, as written or as `underscores` escapes it,
and what the keys of `transform.labels` and the targets of `rename` and
`rename_labels` may be, which the schemas hold to nothing, stay the
exporter's to refuse, and a test MUST show each past the schema and refused
by the exporter.

A block that `enabled` switches on is kept unchecked while it says
`enabled: false`, and that MUST hold of the schemas as of the exporter, for
every key of the block: what the exporter refuses of a key only in a block
that is switched on, the schemas MUST refuse only there, under a rule that
goes by `enabled` being `true`. Of the `otlp` block that is a negative
`timeout` or `interval`, a `compression` that is neither `gzip` nor `none`,
a negative `max_pending_points`, `unready_after_failures` or
`batch_max_size`, an `unready_after_failures` over 1000, and a
`batch_max_bytes` written as a number under its least; the rest of what the exporter checks of the block — the endpoint, the
headers, the `tls` files, the least interval, `service.name` among the
attributes, a `batch_max_bytes` under its least written as text — no schema
can tell. What is not of a key's type at all — text for a number, a list for
text, an unknown key — is not a setting kept for later, and MUST be refused
by both in a block switched off as in one switched on. A test MUST put every
key of the `otlp` block, found from its struct, through both, switched off
and on, with the values a block that is on is refused for and with values
that are none of the key's type.

The schemas MUST refuse of a `value_map`, a rule's and a label's, what the
exporter refuses of its keys and values (§ 18.1): a key that is empty or
has a blank before or after it, a blank being what `strings.TrimSpace`
takes off, by a pattern Go and JavaScript read alike; a rule's value that
is no number; and a value of `""` in the map of a `required` label. `"*"`
is a key like any other to a schema. A key written twice and a key YAML
reads as no key at all are YAML's and the exporter's to refuse, a validator
being handed the mapping made of them; and where a `value_map` may stand —
not on a static label, in a `python` or `prometheus` rule or in a rule
without a name — stays the exporter's to refuse.

The schemas MUST refuse of a rule's `histogram` block (§ 18.1) what a schema
can tell, as the exporter does: the block on a rule whose `type` is not
`histogram` or is left out, on a `python` or `prometheus` rule, without
`buckets`, and with no bucket or more than 100. Whether the bounds are
finite, in increasing order and each once, and whether such a rule has a
label `le`, stay the exporter's to refuse, the description saying so, and a
test MUST show both kinds.

That no two rules of a collector are the same rule (§ 18.1) is the
exporter's alone to refuse. A schema compares the items of a list only
whole, with `uniqueItems`, and that is another verdict: it would take two
rules that differ in a `description` or a `scale`, or of which one writes
`expression: ""` and the other nothing, which are the same rule. The
schemas MUST take each such pair, the description of `metrics` MUST say
what the exporter checks of it, and a test MUST show such pairs past the
schema and refused by the exporter, and the pairs that are two rules taken
by both. The same holds of a `prometheus` rule of a name beside one whose
expression matches that name (§ 18.1): whether an expression matches what
another item of the list names is nothing a schema asks, so the schemas
MUST take the pair, the description MUST say that the exporter checks it,
and the test MUST show it.

A test MUST hold every key that a schema holds to allowed values, a pattern
or a length to one verdict from the committed schema and from the loader,
four ways: left out, written `""`, with a value both take and with one both
refuse, in the configuration, in a collector file and in the target file;
a key taken both left out and written `""` MUST load as the same thing both
ways. The keys MUST come from tables, one for each request type, in a file
with that type's build constraint, and a test of the build with every type
MUST fail when a schema holds a key to such a rule that no table has.

---

# 25. Logging

Every line the exporter writes to its log MUST be a JSON object, with no
exceptions and no second format. Logs are read by machines, so a line in another
shape is not a cosmetic inconsistency: it is a line the collector drops or
chokes on, in the middle of a stream it otherwise parses.

This MUST hold for lines the exporter does not write through a logger it passed
down the call chain. Metric extraction reports a failing rule from inside a
transform, several calls below anything holding a logger, and reaches Go's
default logger instead. The exporter MUST therefore install its own JSON logger
as the process default at startup, rather than relying on every call site to
have been given one — a rule enforced only by convention is one a later change
breaks silently, and the resulting line looks like

```text
2026/09/18 21:43:35 ERROR metric extraction failed metric=demo_value error="..."
```

which is the text handler's default format, not the exporter's.

The configured log level MUST apply to those lines too. `--log.level` MUST be
one of `debug`, `info`, `warn` and `error`, matched case-insensitively; any
other value MUST be refused as a malformed command line, with exit status 2
before `--dry-run` or startup, rather than falling back to `info`.

With `otlp.logs` (§ 42.1b) the lines MUST also be exported over OTLP, through
the logger installed as the process default, so the default logger's lines
are exported too; stderr MUST be written exactly as it is without it.

With `--log.trace-id`, off by default, a line logged during a probe or a
static target scrape MUST carry the trace id of that probe or scrape, 32
lowercase hex digits, as `trace_id`, its last attribute: with `otlp.traces`
that of its trace, whether or not the trace is exported; otherwise that of
the caller's `traceparent`, or one made for the log. The lines of a debug
run MUST carry the run's in its report and on the Collectors page. Lines of
no probe or scrape MUST NOT have it, and without the flag no line on stderr
MUST have it.

A logged metric extraction failure MUST name the collector as well as the rule.
A metric name is not unique across collectors — the same rule is often copied
between them — so the rule name alone does not say which collector to go and
look at. On a probe or static target scrape it MUST also carry the target, as
that scrape's failure lines do (`target` and `url` for a probe, `target` and
`address` for a static target, and `file` for a file of a directory). A rule
under `error_mode: log` MUST be logged at warning level, since the scrape was
answered, as `metric extraction failed`, and MUST go through the failure log
(§ 25.1), keyed by collector, target and rule, so a rule failing on every
scrape is logged once and then as a repeat, and `metric extraction recovered`
is logged once it produces its series again. The rule is told apart as § 18.1
tells it, by its metric name, its expression and its `items`: of several
rules of one metric name each MUST be logged, remembered and recovered by
itself, so that one starting to fail beside one that has been failing is
logged in full, and one that produces its series again is logged as
recovered while the other is still remembered. Where several rules of the
collector that differ in expression or `items` export the metric name, the
rule's lines — the failure, its repeats and its recovery — MUST carry the
rule's `expression`, and its `items` when it has any, after `metric`;
whether they do MUST follow from the collector's rules and not from which of
them failed on a scrape. A scrape of a target, or a directory's file, none
of whose rules has a failure remembered — as nearly every scrape is — MUST
cost the failure log one lookup: it MUST NOT make the key of each rule, whose
size is that of the rule's expression, to ask whether that rule recovered.
Neither MUST a scrape make it while a failure of one of its rules is
remembered — as it is on every scrape of a target that lacks one value, for
as long as it lacks it: what such a scrape allocates for the failure log
MUST NOT grow with the length of its rules' expressions, a rule's key being
made when its failure starts to be remembered and not on the scrapes that
find it remembered. Nor MUST a rule's key be made for a failure the failure
log does not remember — one that starts while the log is full (§ 25.1) and
is logged every time, on every scrape for as long as the log stays full, and
one a debug probe reports, which the failure log is told nothing of: what
such a scrape allocates for the failure log MUST NOT grow with the length of
its rules' expressions either. A rule that failed on a scrape MUST NOT be
logged as recovered by that scrape, whether or not its failure was
remembered when the scrape reported it.
What the failure log remembers of a rule MUST be found by the scrape of the
target, or the directory's file, the rule failed on, whatever the collector,
the target and the file are named: a rule's failure MUST be remembered as
one of the trip or file its scrape reported it for, and the scrape MUST ask
with that same key, compared whole. The trip or file MUST NOT be read back
out of the key the rule's failure is remembered under, in which a target, a
file's name or an expression may hold what the key's parts are joined with:
the rules of a directory's file named `rule` MUST be logged as recovered as
those of any other file are, and their failures forgotten then.
The lines of a metric name only one rule exports
MUST carry neither. A `prometheus` rule without a name MUST be logged with
an empty `metric`, and one with a name and no expression, which matches by
its name, with an empty `expression` where its name is shared. A rule under
`error_mode: fail`
MUST NOT have a line of its own: the scrape's failure, which carries `metric`,
is its one line. A logging path MUST NOT be what fails a scrape, so an absent collector
MUST degrade to an empty name rather than panicking.

The startup line MUST report the listen address, the number of collectors, the
number of static targets, and whether the configuration watch is enabled.
When the watch is enabled it MUST also report the interval, because that is what
bounds how stale a running configuration can be; when it is disabled the
interval MUST be omitted rather than reported as a value that has no effect.

### 25.1 Repeated failures

A failure MUST be logged in full the first time. While the same thing keeps
failing the same way — the same collector, target, file of a directory where
there is one, rule where the failure is a rule's (§ 25), stage and failure —
a repeat MUST be logged at debug level
only, marked `"repeat":true`, except that once five minutes have passed since
the last line at the failure's own level it MUST be logged at that level again
with `repeated`, the occurrences since that line, and `failing_since`, when the
failure began. A different stage or failure MUST be logged at once as a new
failure.

The same failure is the same error text, its position in the response and its
measured sizes apart: the row, node, item, series, point, line or column an
error names, the place of a value among a label's, and a length, a count or a
duration measured of the response — a value's bytes, the labels of a series,
the elements a selector matched, a file's age — MUST NOT tell one failure from
another, so a failure that moves in a changing response is logged once, summed
up in `repeated`, and recovered from with every occurrence counted. Every line,
a repeat too, and the answer to the scraper MUST carry the error in full, with
the position and the size it had on that scrape. What else the text says MUST
still tell failures apart: a name, a limit, a value read from the response
(`value "n/a" is not a number` and `value "N/A" is not a number` are two
failures). Which part of a text is a position or a size MUST be said by the
error where it is made and MUST survive the errors that wrap it; no text is
searched for numbers. An error whose text a library made is recognised by its
text as it is, but for a CSV and an XML syntax error, whose line and column
are known apart from the message, and for the errors below, of which a value
the library keeps only in its text MAY be read from that text, in the one
form the library writes it in and nowhere else; a text not of that form MUST
be recognised whole. The line a YAML error names — `yaml: line N:`, each
`line N:` of its list of problems, and the `already defined at line N` of a
key written twice — MUST NOT tell one failure from another, and neither MUST
how many times a problem is listed: problems that read the same without their
lines are one, so a list with the same problem in every item is the same
failure when it grows by an item. No more than ten different problems MUST be
told apart; past ten the failure is recognised by the first ten and by there
being more, however many. An error on a document's first line, for which the
library writes no line, MUST be the same failure as the same error on a later
line. The length a decode error gives of a part or a value it cut, or of
itself (`... (100000 bytes)`, § 6 and § 10), is a size like any other and
MUST NOT tell one failure from another: what was cut is recognised by the
start that is shown, and an error that shows several values, as a series
named by its labels, by the start of each.
Neither MUST what
a failed fetch has of the one connection or attempt: the address a connection
was made from, of every network error in the failure and in the text of a
name server exchange that failed; the stream of an HTTP/2 stream error and
the last stream of a `GOAWAY`; the time an expired or not yet valid
certificate was held against; the offset at which compressed data was found
corrupt; and, in the message of a gRPC status, that address, that time and
the size of a message over a limit, each only where it stands after the words
the client's own library leads up to it with: `read` or `write`, a TCP or UDP
network, and the address before `->`; `x509: certificate has expired or is
not yet valid: current time`; and `grpc: received message larger than max (`
or `grpc: message after decompression larger than max (`. A status message is
the target's as often as the client's: a value the target sent in it — an
address before `->`, a time, a size over a limit of its own — MUST still tell
failures apart, and MUST NOT be taken for the client's by its shape; only a
message that holds those very words has the value after them left out. The
same holds for the text of a name server exchange. Reading an error for
these parts MUST NOT fail the probe: an error of a shape that is not the
expected one, or one that panics when read, MUST be recognised by the whole of
its text. The address a connection went to, the
name server asked, the error code, the certificate's own time and the limit
MUST still tell failures apart. Of several
labels of a series that cannot be exposed, and of several labels a script gave
whose values are no text, the failure MUST name the first by
name, the same on every scrape, and not whichever the labels' map gave first.
The first success after a failure MUST be logged at info level with
the stage, `failed_for` and `failures`. This MUST apply to failed probes and
stages continuing under `log`, a rule failing under `error_mode: fail` or
`log`, probes
rejected by `max_concurrent_probes`, failed static target scrapes, failed files of a
directory, a directory over `max_files` or its listing bound, and repaired
invalid UTF-8. At most 10,000 failures MUST be remembered, beside those of
static targets' scrapes, which MUST be remembered whatever their number; those
not reported for an hour MUST be forgotten, at most once a minute, and a new one
that finds no room MUST be logged every time. The failures of a collector a
reload removed or changed MUST be forgotten when the reload is made, and a
failure or success reported after the reload by a probe or scrape of a
collector the reload removed or changed MUST change nothing that is
remembered (§ 24.1a).

Every probe failure should include enough context to identify:

- collector
- target
- operation stage
- error

Example conceptual log:

```text
level=error
collector=legacy_application
target=https://example/status
stage=decode
error="invalid JSON at position 381"
```

Do not log credentials, authorization headers, or sensitive request bodies by default.

The failure log MUST tell targets apart by the target as given, not as it is
shown: two targets shown alike because a credential in their query is
masked are two targets, each with failures of its own. A probe MUST be told
apart by its parameters and forwarded headers too, and its lines MUST carry
its `url` label. A failure not reported for an hour MUST be forgotten, whether
or not the log is full: its return is a new failure, and its recovery after
the silence is not logged.

Two things the failure log tells apart MUST NOT be taken for one, whatever
their parts hold. They are: a probe, told by its collector, its target and
its parameters and forwarded headers; a static target, told by its collector
and its name; what a trip found at the address it went to — bytes that were
not UTF-8, lines a decoder left out, a directory over a bound, a directory's
file — told by the collector, the address and the file; a metric the static
targets endpoint left out; and of each, what failed: itself, a stale answer,
a skipped turn, or a rule, told as § 18.1 tells it. The key a failure is
remembered under MUST be that of two of them only when they are one, of one
kind and alike in every part, a part being any bytes: a probe's target may
hold NUL bytes, a directory or a file may be named `schedule`, `stale` or
`rule`, and a target may begin with the words `static target`. So no choice
of a target, an address, a file's name, a metric name, an expression or
`items` MUST make a failure of one a repeat of another's, or make the
recovery of one end another's failure.

---

# 26. Security

The exporter will be capable of fetching arbitrary URLs and executing configured Python code; therefore security must be considered explicitly.

Requirements:

- Never log credentials.
- Avoid SSRF escalation where reasonable.
- Consider configurable allowed URL schemes (`http`, `https`).
- Offer per-collector target allowlists and deny lists (§ 26.1).
- Send the collector's headers, credentials and request body, and present
  its TLS client certificate, only to the origin a request is made to: a
  followed redirect MUST NOT carry them anywhere else, unless the collector
  lists the host (§ 42.15c).
- Send a login's secrets only where the configuration's `request.login.url`
  says, held to the collector's lists, following no redirect; no probe
  parameter MAY change where a login goes (§ 42.6a).
- Protect against excessively large responses.
- Bound regex, jq, yq, and Python execution.
- Restrict Python networking/process/file capabilities.
- Do not install packages dynamically during probes.
- Do not accept arbitrary Python code through query parameters.
- Collector names MUST map only to server-side configured code/config.

## 26.1 Target allowlists and deny lists

An `http`, `graphite`, `grpc`, `sshfile`, `sql`, `dns`, `tlscert`, `ntp`,
`icmp`, `s3file`, `redis`, `tcp`, `ldap`, `sshexec`, `snmp`, `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `modbusrtu`, `bacnet`, `opcua`, `solarmanv5`, `chrony` or `gnmi` collector MAY set `request.allowed_targets`
and `request.denied_targets`, lists of host names, globs of host names
(`*` and `?`, `*` matching dots too, so `*.example.com` matches
`a.b.example.com` but not `example.com`), IP addresses and CIDR networks. An
entry that is none of these, such as one with a scheme, a port or a path,
MUST be refused at load; another request type — `localfile`, and
`kubernetes`, which takes no target — setting either MUST be refused as any
key of another type is. A `dns` collector's lists are matched against the
name alone, and a `PTR` target's against its address (§ 5.1, `dns`). An
`s3file` collector's lists name buckets, whose target is one (§ 5.1,
`s3file`), and are held to the rules of names alone. A name entry MAY hold letters, digits, dots,
hyphens and underscores, a hyphen first or last included. An entry MUST be
written in ASCII: one with any character outside it — an internationalised
name in its own letters, a full-width spelling, a space outside ASCII beside
the entry — MUST be refused at load, with an error naming the key, the entry
and the character and saying that an internationalised name is written in
its ASCII (`xn--`) form, and MUST NOT be read as the entry lower case or
trimming would make of it. The configuration schema MUST refuse such an
entry too. Names MUST be compared without case and
without a final dot, and an IPv4-mapped IPv6 address as its IPv4 address. A
host MUST be checked as it is dialed. A host is an IP address — an IPv6
address MAY carry a zone — or a name, and a name is made of ASCII letters,
digits, `.`, `-` and `_` alone. Such a name is dialed as
written, so it MUST be checked as written, in lower case and without a final
dot, a dot alone MUST be refused as naming no host, and it MUST NOT be refused for what a registered domain may not hold: an
underscore (`my_service`), hyphens in its third and fourth place
(`db--primary`) or a hyphen first (`-edge`).

The name judged MUST be the name the request is made to. For every request
of a collector — the first URL and every redirect followed, direct or through
a proxy, over HTTP/1 or HTTP/2, `http` or `https` — the host the lists
judged, the name looked up and dialed, the `Host` header or `:authority`,
the name the TLS handshake asks for, and the host in the request line or the
`CONNECT` a proxy reads MUST be one name, capitals and a final dot aside
(TLS names no address and no final dot), or the request MUST be refused
before anything is sent; only a `Host` header the collector sets or forwards
and its `tls.server_name` MAY replace that name, in the header and the
handshake. A host with a character outside ASCII — an
internationalised name in its own letters, or a name or an address in
full-width characters, with another dot (U+3002, U+FF0E, U+FF61), with a
combining mark, in capitals, or with a byte that is no UTF-8 — MUST therefore
be refused as a target is refused (`403`), whatever it would convert to,
whatever the lists are and with none set, naming the character and saying
that an internationalised name is written in its ASCII (`xn--`) form: the
HTTP client dials, and names in the handshake and in a `CONNECT`, the form
such a host maps to (`ｏrigin.test` and `origin。test` are `origin.test`) and
writes the `Host` header, the `:authority` and a proxy's request line in the
unmapped one (`xn--rigin-qr33a.test`, `xn--origintest-sh3i`), so a verdict on
either form is a verdict on a name part of the request is not made to. A
name in its `xn--` form is ASCII and MUST be judged and sent as it is
written, without being decoded or validated as punycode. A host that is not
an address and holds any other
character — `%`, which is how a URL's host carries one written `%25`, a
comma, a semicolon, `=`, `*`, a space, a control character — MUST be refused
as a target is refused (`403`), saying
which character, before anything is looked up or sent, whatever the lists
are and whether or not a proxy is in between: a proxy that decodes
`intern%61l.example` would fetch a name the lists never saw. Both rules MUST
hold for the first URL, for the host of every redirect followed and for a
`grpc` target in each of its forms. An IPv4 address written as one number, as fewer
than four parts, or with parts in hexadecimal (`0x`) or octal (a leading
`0`), as resolvers and proxies read them (`2130706433`, `127.1`,
`0x7f.0.0.1`), MUST be checked as the address it is, before anything is sent,
whether or not a proxy is in between.

- Every such collector MUST refuse the cloud metadata addresses,
  `169.254.169.254`, `fd00:ec2::254`, `fd20:ce::254`, `fd00:c1::a9fe:a9fe`,
  `fe80::a9fe:a9fe`, `169.254.42.42`, `fd00:42::42`, `169.254.170.2`,
  `169.254.170.23`, `fd00:ec2::23` and `100.100.100.200`, even with neither list set, unless
  `allowed_targets` lists the address or a network holding it; a name
  allowed by name that resolves to one MUST still be refused, and the
  refusal MUST say it is a cloud metadata service. Their names,
  `metadata.google.internal`, `metadata.goog`, `metadata`, `instance-data`
  and `instance-data.ec2.internal`, MUST be refused by name too, looked up
  or not, unless `allowed_targets` lists that exact name, a glob matching it
  not lifting the refusal; a `dns` collector's question and an `s3file`
  collector's bucket, which nothing connects to, MUST NOT be refused so.
- A collector that asks over UDP MUST refuse, whatever the lists say and
  before anything is sent, a target whose address is a broadcast address
  (`255.255.255.255`, or that of a network the exporter is on) or a
  multicast group.
- A target MUST be refused when its host matches `denied_targets` by name, or
  any address it resolves to is in a denied network.
- With `allowed_targets` set, a target MUST be refused unless its host
  matches it by name, or every address it resolves to is in an allowed
  network. `denied_targets` MUST win over `allowed_targets`.
- An IPv6 address with a zone (`fe80::1%eth0`) MUST be checked as the address
  without its zone, against the lists and the metadata addresses alike.
- An address in NAT64's well-known prefix, `64:ff9b::/96` (RFC 6052), MUST
  be refused when the IPv4 address in its last four bytes is in a denied
  network or is a metadata address, as well as when it is itself; it MUST
  be allowed as the IPv6 address it is alone.
- The configuration's top-level `denied_targets`, entries as a collector's,
  checked at load with errors naming `denied_targets`, MUST be added to the
  `request.denied_targets` of every collector of a type that takes the key,
  but `s3file`, and of a collector run on the Collectors page, so that no
  collector's own lists can drop or lift it. A target behind a proxy that
  the exporter cannot look up MUST then be refused as when the collector's
  own lists hold an address or a network.
- Names MUST be checked before the request and again for the host of every
  redirect followed, and so MUST a host written as an address, needing no
  lookup, before anything is sent. For a target reached directly, addresses MUST be checked
  against the address each connection is made to, without a lookup of the
  exporter's own before it, so a name is resolved once per connection and one
  that resolves elsewhere between lookups is still refused. For a target
  reached through a proxy, the environment's or the collector's
  `request.proxy_url`, the connection is the proxy's and MUST NOT be
  checked as the target's, nor the proxy's address held to the lists, which
  the configuration names; the exporter MUST resolve the target's name itself
  before the request and check those addresses. With
  `request.proxy_resolve: exporter`, the default (`http`, `graphite`, `jmx`,
  `gcpmonitoring` and `grpc`, settable by `defaults`, refused beside
  `unix_socket` and `fastcgi`), the proxy MUST be asked for a connection to
  an address so checked, never for the name: a `CONNECT` tunnel from an
  `http://` or `https://` proxy, for an `http` target as for an `https`
  one, or a SOCKS5 connection, an IPv4 address before an IPv6 one, the
  request going through it as it would go to the target directly, with the
  name in the `Host` header and the TLS server name and verified against the
  certificate; a name that cannot be looked up MUST fail the request without
  the proxy being asked, the error naming `proxy_resolve: proxy`, and a
  refused tunnel MUST name the address, the name and that opt-out. A `grpc`
  connection behind the environment's proxy MUST be made by the exporter's
  dialer to each address grpc-go resolves, checked, through a tunnel to it.
  With `proxy_resolve: proxy` the proxy MUST be asked for the name, and when
  the lookup fails the request MUST go on to the proxy, which resolves the
  name, unless the collector's lists hold an address or a network, its own
  or the configuration's `denied_targets`, in which case it MUST fail with
  an error naming the lists and the failed lookup; the name rules MUST apply
  either way, and a name `allowed_targets` does not match, when it holds
  names only, MUST be refused. The same holds for `grpc`. For an
  `http` collector with a `request.unix_socket` (§ 42.15b) no connection is
  made to an address of the host: the name rules and, for a host written as
  an address, the address rules MUST apply before the request and on every
  redirect, the name MUST NOT be looked up, and a name `allowed_targets`
  does not match by name MUST be refused, whatever networks the list holds.
  The
  documentation MUST say what `proxy_resolve: proxy` leaves unchecked: the
  address a proxy resolves a name to, the cloud metadata addresses included. Whether a request goes
  through a proxy MUST be decided by the proxy function of the transport that
  sends it, and for `grpc` as grpc-go decides, so the check and the
  connection never disagree. A `grpc` call MUST check its connections as
  they are made, looking the server up before the call only behind a proxy,
  and a connection through a proxy asked for the name MUST keep grpc-go's
  own proxy dialing. A
  connection the policy refuses MUST be reported as the refusal, not as the
  `UNAVAILABLE` grpc-go makes of a dialer's error, whether the call or the
  reflection question before it made it. A refused request MUST NOT be
  retried. A connection to a host the request did not check, when nothing it
  checked goes through a proxy, MUST be refused, and so MUST a request
  through a proxy to such a host under `proxy_resolve: exporter`. A UDP socket, an `ntp`
  request's, MUST be checked as a connection is, against the address it is
  connected to, before anything is sent.
- An idle connection MUST NOT carry a request of a collector whose lists
  differ from those of the collector that opened it: connections are checked
  once, when made, so collectors with different lists MUST NOT share a
  connection pool.
- A refused probe MUST be answered `403 Forbidden` naming the rule, whatever
  `error_handling.on_fetch_error` says, without contacting the target, and
  MUST be counted in `http_exporter_targets_refused_total`; a refused static
  target MUST fail in the `target_policy` stage and be counted there too.

The `collector` URL parameter selects configuration; it MUST NOT contain executable code.

---

# 27. Concurrency

The exporter MUST safely serve concurrent Prometheus probes.

Requirements:

- No global mutable scrape state that causes collectors/targets to interfere.
- Concurrent probes to different targets are allowed.
- Respect configured global and per-collector concurrency limits if implemented.
- Avoid race conditions during configuration reload.
- Serve the collector response cache safely under concurrent probes, and never
  hand a caller a metric set that another caller can mutate.
