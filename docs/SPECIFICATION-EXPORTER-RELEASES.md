# Exporter Specification — Releases

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.12 CI, container, and chart releases

CI MUST materialize Go module checksums before running tests and MUST run the
test, race, vet, build, and Helm validation checks. On every pull request
whose changes the go filter (§ 34.33) matches, CI MUST also build the code
for `darwin` on `amd64` and `arm64`, linking both commands, since the release
builds archives for it, and MUST build the image from the Dockerfile without
pushing it, so a change that breaks either fails before a release does.

Known vulnerabilities MUST be reported by a workflow of its own, on every
push and pull request and on a weekly schedule, for reference: it MUST NOT
fail, whatever it finds and when the check could not run, and MUST write its
findings to the run's summary and raise a warning. It MUST scan what ships and
what the workflows run — every command of the module, the exporter and the
repository's tools, with all each imports — and MUST NOT scan the packages
only tests use, so that an advisory for code only a test reaches, as the gRPC
server of the tests' stand-in is, is not reported against the exporter.
`make vulncheck` MUST scan the same packages with the same pinned version. A
test MUST keep the two equal, MUST fail for a command they do not cover, and
MUST hold the list of the module's packages left out, failing for a package
that is neither scanned nor on it.

The exporter and the Helm chart MUST be released on independent cycles, from
separate tags and separate workflows. Releasing one MUST NOT publish the other,
so a chart fix does not require an exporter release and an exporter release does
not republish an unchanged chart.

Release tags MUST be namespaced by what they release: `exporter/<name>-vX.Y.Z`
for the exporter and `chart/<chart-name>-X.Y.Z` for the chart.

Each GitHub Release's description MUST be its section of `CHANGELOG.md` at the
repository root, never notes generated from the merged pull requests. Its
sections MUST be headed `## exporter X.Y.Z` or `## chart X.Y.Z`, each
component's versions strictly descending. Every section MUST begin with the
subsection `### What changed for you`, holding at least one line: what someone
upgrading has to do or will notice, such as a renamed or removed key or value,
a changed default or a changed metric, or "Nothing; you can upgrade without
changes."; the only other subsections MUST be `### New` and `### Fixed`, in
that order. Every pull request that changes what a user sees MUST write its
lines, under the same subsections, to a file of its own,
`changelog.d/exporter/<name>.md` or `changelog.d/chart/<name>.md`, and MUST
NOT write them to `CHANGELOG.md`; a test MUST check the files' place and
shape. A release MUST combine its component's files into its section and
delete them, which `tools/changelog.py release <exporter|chart> <version>`
does, and each release workflow MUST fail, before it builds or checks anything
but the tag, while a file of its component is left (`tools/changelog.py
combined <exporter|chart>`). `tools/release-notes.sh <exporter|chart>
<version>` MUST print the section's text without its heading and MUST fail,
naming the section, when it is missing or does not begin with `### What
changed for you` and a line under it. Both release workflows MUST run it
before they build or check anything but the tag, and MUST pass what it prints
to `gh release` with `--notes-file`. `CHANGELOG.md` MUST have a section for
the chart version `Chart.yaml` declares and one for the exporter release its
`appVersion` names.

Each release workflow MUST be triggered by every tag under its namespace, not
only by well-formed ones, and MUST fail when the tag does not match the required
format. A workflow triggered only by the strict pattern would leave a malformed
release tag matching no workflow at all, which is indistinguishable from a
successful release that produced no artifacts. Because a tag filter's `*` does
not match `/`, covering a namespace requires both the `<prefix>/**` and
`<prefix>*` patterns. The format check MUST run before any other step, so an
invalid tag costs nothing.

The exporter release workflow MUST be triggered by tags under `exporter` and
MUST:

- resolve the release version from the tag, which carries a prefix and
  therefore cannot be parsed as a bare semantic version, and fail when the tag
  does not end in `MAJOR.MINOR.PATCH`;
- publish versioned and `latest` container tags to GHCR, moving `latest` only
  to the newest release of all and the `MAJOR.MINOR` tag only to the newest
  release of that line, so a patch to an older line never takes them back;
- run the test suite against the Python the image ships, the Dockerfile's
  `PYTHON_VERSION`, with the Dockerfile's pinned `lxml`, `PyYAML` and
  `python-dateutil`, and with the modules of `test/python/requirements.txt`
  installed and required, as CI does;
- build release binaries for the documented target platforms, linked with
  the `-ldflags` the Dockerfile links the image's with, the version and the
  revision from the same values, so `--version` reports the same for an
  archive's binary as for the image's;
- create a GitHub Release, described by the version's section of
  `CHANGELOG.md`, containing the software archives and a file of
  their SHA-256 checksums, `prometheus-universal-exporter-<version>-sha256sums.txt`
  in `sha256sum` format, so a download can be checked with `sha256sum -c`.
  The release documentation MUST give the check for every platform an archive
  is built for: macOS has no `sha256sum`, so beside the Linux command it MUST
  give `shasum -a 256 -c`, which reads the same file;
- push the image with an SBOM and the full provenance of its build
  (buildx's `sbom: true` and `provenance: mode=max`) attached as
  attestations;
- sign the image with cosign, keyless with the workflow's OIDC identity, by
  the digest its push reported, never by a tag, which could be moved to other
  content between the push and the signature, and verify that signature
  against the workflow's identity; `latest` and `MAJOR.MINOR`, moved to the
  same digest, are covered by it;
- sign the checksums file, the same way, into a Sigstore bundle,
  `prometheus-universal-exporter-<version>-sha256sums.txt.sigstore.json`,
  verify it, and publish the bundle with the archives. The release
  documentation MUST give the commands that verify the bundle
  (`cosign verify-blob --bundle`) and the image (`cosign verify`), each
  naming the issuer `https://token.actions.githubusercontent.com` and an
  identity that matches only `release.yml` run for an exporter release tag;
  and
- publish nothing before every archive, the checksums and the image are
  built, the image without being pushed, and then publish in this order: the
  image under its version tag alone, then its signature and the checksums'
  signature; the GitHub Release, created as a draft with its assets, the
  checksums' bundle among them, and then published; and last `latest` and
  `MAJOR.MINOR`, moved to the digest the version tag was pushed with. A
  failure at any step MUST leave `latest` and `MAJOR.MINOR` unmoved unless
  the Release is published, and no Release published without its image. A
  rerun MUST succeed where the Release already exists, draft or published,
  by replacing its assets and setting its description again
  (`gh release edit --notes-file`) rather than creating it again.

Every workflow that runs the test suite — CI, the exporter release, and the
Dockerfile update workflow, which runs `make ci` against the updated pins
before proposing them — MUST first install that Python and those libraries,
read from the Dockerfile; one that runs `make ci` MUST also install the pinned
golangci-lint and gopls (`make lint-install gopls-install`), since `make ci`
runs both.

The chart release workflow is specified in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 42.12.

Every workflow MUST set `permissions` at its top, granting no write there, so
no job runs with the repository's default token, which may write to
everything; a job that has to write MUST grant itself only the scopes it
needs. CI and the vulnerability check MUST NOT write at all. The exporter
release's publishing job MAY write `contents` (the GitHub Release),
`packages` (the image) and `id-token` (cosign's keyless signatures of the
image and the checksums); the chart release's MAY write `contents`, `packages`
(the chart and its Artifact Hub metadata) and `id-token` (cosign's keyless
signature); the Dockerfile update job MAY write `contents` and
`pull-requests` (the branch and the pull request it opens). `id-token` MUST
be granted to exactly the job of each release workflow that signs. A test
MUST hold the write grants to that list, failing for a workflow without top-level
permissions, for a write granted at the top, and for a job's write grant that
is not on the list.

Every action a workflow uses MUST be pinned to a full 40-character commit SHA,
followed on the same line by the release it is in as a comment
(`uses: actions/checkout@<sha> # v7.0.1`), the first-party `actions/*`
included, so one rule covers every workflow. A tag or branch can be moved by
whoever controls the action's repository, and the next run would execute what
it then names with the job's token, which in the release and Dockerfile update
jobs may write; a commit SHA names one tree for good. An action in this
repository (`./...`) and an image (`docker://...`) are exempt. The pins MUST be
kept current by Dependabot's `github-actions` updates of the repository root
(§ 42.16), which move the SHA and rewrite the version comment together. A test
MUST fail for a `uses:`, a commented-out one included, that is not in that
form, and for a `.github/dependabot.yml` without that update.

Both release workflows MUST run their respective validation checks before
publishing artifacts, and MUST publish nothing unless CI has passed on the
commit the tag names. CI has passed on a commit when the newest finished
`ci.yml` run that a push of that commit to the default branch started, and
that ran the suite, concluded `success`; a commit not on that branch MUST
fail at once, since no run of it would come. A run that did not succeed MUST count whatever it ran; a
run that succeeded MUST count only when its step that runs the repository's
checks concluded success, found by its name, which a test MUST keep the same
in `ci.yml` and the script: a push whose changed paths ran none of the Go
steps passes with every step skipped, and MUST NOT take back a failure before
it. A run a pull request started does not count, since it tested the pull
request merged into its base. A first
job, which every publishing job needs, MUST validate the tag and then check
this with `tools/ci-passed.py`, reading the Actions API with a token limited
to `contents: read` and `actions: read`. A commit whose CI runs are queued or
running, or that has none yet — a tag is often pushed right after its
commit is merged — MUST be waited for, up
to an hour; when every run has finished and the newest counted one did not
succeed, when none ran the suite, when the wait runs out, and when the API refuses the request, the release MUST
fail, saying that CI has not passed on the commit and to run CI or wait for
it, then push the tag again or re-run the release.

The repository's tests MUST cover the release tag contract: that each release
workflow triggers on its whole namespace, that the format it enforces accepts
well-formed tags and rejects malformed ones, and that the version committed in
`Chart.yaml` would produce a tag the chart release accepts. They MUST run
`tools/ci-passed.py` against a stand-in of the API, for a run that passed, one
that failed, a run that skipped the suite after one that failed, runs that
finish while it waits, no run, a wait that runs out, a run of another
branch or a tag, which counts for nothing, and a commit not on the default
branch, and MUST fail when a publishing job of a release workflow does not need
the job that runs it. They MUST also
fail when a workflow runs the test suite without first setting up the image's
Python and libraries, or runs `make ci` without installing golangci-lint and
gopls; when the exporter release publishes its archives without the checksums
file, publishes anything before every archive and the image are built,
publishes out of the order above, pushes the image with tags other than its
version or without its SBOM and full provenance, signs the image other than
by the digest it pushed, after `latest` moves or before the push, does not
sign the checksums file before the Release or leaves its bundle out of the
Release's assets, grants `id-token` to a job that does not sign, or links an archive's binaries with other `-ldflags` than the
image's; when CI builds no darwin binaries or no image; and when the chart release pushes before checking its default image, or
signs the chart by tag rather than by the digest it pushed (SPECIFICATION-CHART.md
§ 42.12).
