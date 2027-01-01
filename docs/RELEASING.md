# Releases

The exporter and the Helm chart are released independently, each from its own
tag and workflow. A chart fix does not require an exporter release, and an
exporter release does not republish the chart.

## CI has to pass first

Neither release publishes anything unless CI has passed on the commit the tag
names. The first job of each workflow, `preflight`, checks the tag's format
and then runs `tools/ci-passed.py`, which reads the commit's `ci.yml` runs
through the GitHub API. CI has passed when the newest finished run that a push
of that commit to `main` started, and that ran the suite, concluded
`success`. A run
that failed counts whatever it ran; a run that succeeded counts only when its
step *Run the repository's checks* did, since a push whose changed paths ran
none of the Go steps passes with every step skipped and says nothing about
the commit — so it takes back no failure before it. Runs started by a pull
request do not count, since they tested a merge rather than the commit.

CI runs on a push to `main` and on a pull request. A push to another
branch runs nothing of its own, its pull request's run being the one that
tests it, and neither does a tag's push: the run of the commit's push to
`main` is the one a release waits for, so a release costs no second run of
the suite, nor a flaky test's second chance to stop it. A release tag must
name a commit on `main`; one that does not fails at once, saying so.

A push to a pull request's branch ends the run of the push before it, and
a pull request's race jobs run each test once. A push to `main` runs the race
suite twice, and ends the run of the push to `main` before it too, so that
runs nobody waits for do not hold up the others.

So a release is made of `main`'s newest commit, and nothing is merged until
its CI has passed. The release of a commit whose run was ended stops, saying
that the run was cancelled. Tag the newer commit, or re-run the ended run from
its page under Actions while no other run of `main` goes on, which it would
end.

A tag is often pushed right after its commit is merged, so while the
commit's runs are queued or running, or none has started yet, the job waits, for up to an hour, looking every 30 seconds.
When every run has finished and the newest counted one did not succeed, or
none ran the suite, or the hour runs out, the release stops with `CI has not passed on <sha>: run CI or wait for it,
then push the tag again or re-run this release`, before anything is built or
pushed. To release that commit once CI is green — after re-running a failed CI
run, say — re-run the failed release run from its page under Actions (*Re-run
all jobs*), or delete the tag and push it again:

```sh
git push --delete origin exporter/prometheus-universal-exporter-v1.0.0
git push origin exporter/prometheus-universal-exporter-v1.0.0
```

When CI fails on the commit for a reason of the commit's own, fix it in a new
commit and tag that one instead.

## Release notes

Each GitHub Release's description is its section of
[`CHANGELOG.md`](../CHANGELOG.md), not a list of the pull requests merged
since the last tag: a user upgrading needs to know what to do, and a pull
request's title rarely says. The exporter's sections are headed `## exporter
MAJOR.MINOR.PATCH` and the chart's `## chart MAJOR.MINOR.PATCH`, each
component's newest first. Every section begins with `### What changed for
you`: what someone upgrading has to do or will notice — a configuration key or
chart value renamed or removed, a default changed, a metric renamed, a request
refused that was accepted — or "Nothing; you can upgrade without changes."
when there is nothing. `### New` and `### Fixed` follow, each left out when it
would be empty; a section has no other subsections.

What is not released yet is not in `CHANGELOG.md`. Every pull request writes
its lines to a file of its own, `changelog.d/exporter/<name>.md` or
`changelog.d/chart/<name>.md`, with the same subsections, so two pull requests
never edit the same lines
([`changelog.d/README.md`](../changelog.d/README.md)). Lines are written for
the people who run the exporter or install the chart: an internal refactor, a
test or a CI change gets none. A line about the chart alone names the chart
value it is about.

Releasing begins with a commit that combines the component's files into the
release's section:

```sh
python3 tools/changelog.py release exporter 1.1.0
python3 tools/changelog.py release chart 1.1.0
```

Each writes the section, `## exporter 1.1.0`, at the top of `CHANGELOG.md`
from the component's files, in the order of their names, and deletes those
files; the other component's stay. It writes "Nothing; you can upgrade
without changes." when no file has a line for `### What changed for you`, and
begins the chart's section with the exporter release that `appVersion`
names, when no earlier chart deployed it, so set `appVersion` first. Read the
section and reorder or join its lines where that helps, then commit it with
the deletions. For a pull request merged after that, run the same command
again before tagging: it adds the new files' lines to the section.

A release whose component still has files in `changelog.d` fails before
anything is built or checked (`python3 tools/changelog.py combined
exporter|chart`), as those changes would ship without their lines.

`tools/release-notes.sh exporter|chart VERSION` prints a section's text
without its heading, and both release workflows run it, once the tag's
version is known and before they build or check anything, passing what it
prints to `gh release` with `--notes-file`. It fails, and the release with
it, when the section is missing or does not begin with
`### What changed for you` and a line under it, saying which; to release
then, add the section in a new commit and tag that one. A test reads
`CHANGELOG.md` and fails on a heading of another shape, versions out of order
or a subsection of another name, and requires a section for the chart version
`Chart.yaml` declares and for the exporter release its `appVersion` names.

## Exporter

An `exporter/prometheus-universal-exporter-vMAJOR.MINOR.PATCH` tag runs
`release.yml`, which, once CI has passed on the tagged commit, runs the test
suite against the Python and libraries the
image ships (the Dockerfile's `PYTHON_VERSION`, `LXML_VERSION`,
`PYYAML_VERSION` and `PYTHON_DATEUTIL_VERSION`, as CI does), builds the
cross-platform archives and the container image, and then publishes them: the
image to GHCR and a GitHub Release containing the archives and
`prometheus-universal-exporter-<version>-sha256sums.txt`, their SHA-256
checksums:

Combine the exporter's changelog files into `CHANGELOG.md` with `python3
tools/changelog.py release exporter 1.0.0` ([Release notes](#release-notes)),
commit, push, and wait for CI; then tag that commit:

```sh
git tag -a exporter/prometheus-universal-exporter-v1.0.0 -m "Exporter v1.0.0"
git push origin exporter/prometheus-universal-exporter-v1.0.0
```

The image is published as `ghcr.io/eenchev/prometheus-universal-exporter:1.0.0`,
also tagged `1.0` when it is the newest release of 1.0, and `latest` when it
is the newest release of all. It holds the target allocator too, as
`/bin/pue-allocator` ([Target allocator](ALLOCATOR.md)). Each archive, one
for each of `linux` and `darwin` on `amd64` and `arm64`, holds the two
binaries, `prometheus-universal-exporter` and `pue-allocator`, and
`config.example.yaml`. A patch to an older line, say 1.0.1 after
1.1.0, is published as `1.0.1` and `1.0`, and leaves `latest` on 1.1.0.

Nothing is published until everything is built, and what is published goes
out in an order that a failure at any step leaves consistent:

1. The archives, for every platform, and their checksums are built, and the
   image is built for `linux/amd64` and `linux/arm64` without being pushed.
   A compile error of one platform alone, or a broken image build, fails the
   release here, with nothing published. The `linux/amd64` image is then
   scanned for known vulnerabilities
   ([Vulnerability scanning of the image](#vulnerability-scanning-of-the-image)),
   and a critical one with a fix available fails the release here too.
2. The image is pushed under its version tag alone, `1.0.0`, from the build
   above, which it does not repeat, with an SBOM of what it holds and the
   full provenance of its build (`mode=max`) attached as attestations.
3. The image is signed with cosign by the digest the push reported, not by
   its tag, which could be moved between the push and the signature, and
   the checksums file is signed into a Sigstore bundle,
   `prometheus-universal-exporter-1.0.0-sha256sums.txt.sigstore.json`. Both
   signatures are keyless: their certificates name `release.yml` and the tag
   it ran for, and each is verified before the release goes on.
4. The GitHub Release is created as a draft with the archives, the
   checksums file and its bundle, and its description from `CHANGELOG.md`,
   and then published, so it never shows without them.
5. `latest` and `1.0` are moved to the image the version tag names, by its
   digest (`docker buildx imagetools create`), when the release is the newest
   of all or of its line.

A failure at steps 2 to 4 leaves `latest` and `1.0` where they were; a
failure at step 5 leaves a published Release whose image is out under its
version. Re-running the release repeats every step: the image is built and
pushed again under the same tag and signed again, the checksums are signed
again, and the Release, which `gh release create`
would refuse because it exists, is found with `gh release view` and its
assets replaced (`gh release upload --clobber`) and its description set
again from `CHANGELOG.md` (`gh release edit --notes-file`) before it is
published, if it was left a draft. The tags then move as on the first run. The archives'
binaries are linked with the `-ldflags` the image's are, so `--version`
reports the release's version and commit whichever a user runs.

To check a downloaded archive, download the checksums file beside it and run,
on Linux:

```sh
sha256sum --ignore-missing -c prometheus-universal-exporter-1.0.0-sha256sums.txt
```

macOS, which the `darwin` archives are for, has no `sha256sum`; its `shasum`
reads the same file:

```sh
shasum -a 256 --ignore-missing -c prometheus-universal-exporter-1.0.0-sha256sums.txt
```

The checksums are only as good as the file they are read from, so check its
signature first: download the bundle beside it and run

```sh
cosign verify-blob prometheus-universal-exporter-1.0.0-sha256sums.txt \
  --bundle prometheus-universal-exporter-1.0.0-sha256sums.txt.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/eenchev/prometheus-universal-exporter/\.github/workflows/release\.yml@refs/tags/exporter/prometheus-universal-exporter-v[0-9]+\.[0-9]+\.[0-9]+$'
```

A file that verifies was signed by the exporter's release workflow for a
release tag, and every archive whose checksum it names is then checked by
`sha256sum -c`.

To verify the image, by its digest or by a tag, which `cosign verify`
resolves to the digest; `latest` and `1.0` point at the digest the version
was signed by, so the one signature covers them:

```sh
cosign verify ghcr.io/eenchev/prometheus-universal-exporter:1.0.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/eenchev/prometheus-universal-exporter/\.github/workflows/release\.yml@refs/tags/exporter/prometheus-universal-exporter-v[0-9]+\.[0-9]+\.[0-9]+$'
```

The image's SBOM and provenance are read from the registry:

```sh
docker buildx imagetools inspect ghcr.io/eenchev/prometheus-universal-exporter:1.0.0 --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/eenchev/prometheus-universal-exporter:1.0.0 --format '{{ json .Provenance }}'
```

### Vulnerability scanning of the image

`govulncheck` covers the Go code and only what it reaches. The image holds
more: the Debian packages taken from the `python:<PYTHON_VERSION>-slim` base, the
Python runtime, lxml, PyYAML and python-dateutil. Grype scans the whole image,
through `.github/actions/image-scan`, with one policy:

- A critical vulnerability with a fixed version available fails the scan. A
  fresh build, whose `apt-get upgrade` takes Debian's fixes, or a bump of what
  the Dockerfile pins, removes it.
- Critical vulnerabilities without a fix, and every high one, fail nothing.
  They are listed on the run's summary page and in its log, with the package,
  its version and the fix state, and raise a warning on the run for review.
  The entries of `gcc-14` are about its C++ library, `libstdc++`, which is not
  in the image: only `libgcc-s1` is, built from the same source.

The scan runs in three places:

| Where | Image | A fixable critical vulnerability |
| --- | --- | --- |
| `ci.yml`, job `image` | the image CI builds, from cached layers | is reported, and fails nothing |
| `release.yml` | the release's `linux/amd64` image, built afresh, before anything is pushed | fails the release, with nothing published |
| `image-scan.yml`, Mondays and on demand | the published `latest` | fails the run, which GitHub notifies about |

CI does not fail on the scan: its image reuses cached layers, so a fix Debian
shipped since the layer was built is not in it, and an advisory published
overnight would block unrelated pull requests. When a release fails the
scan, rerun it once the fix is published, which builds the image again, or
update the Dockerfile's pins and release again. A failure of `image-scan.yml`
is fixed by a new release.

Grype is used rather than Trivy because Trivy's GitHub Actions had their
release tags replaced with malicious code in March 2026 (CVE-2026-33634).

## Helm chart

Chart tags are namespaced under `chart/`. Bump `version` in
`charts/prometheus-universal-exporter/Chart.yaml` first — it is the source of
truth, and `release-chart.yml` refuses to publish a tag that disagrees with it.
The documented install commands and the chart README's dependency example pin
the same version, and so does the parent chart the chart checks render
(`testdata/chart/parent/Chart.yaml`); tests fail until they follow, and
until `CHANGELOG.md` has a `## chart 0.2.0` section, which
`python3 tools/changelog.py release chart 0.2.0` writes from the chart's
changelog files ([Release notes](#release-notes)):

```sh
# after setting version: 0.2.0 in Chart.yaml and writing ## chart 0.2.0
git tag -a chart/prometheus-universal-exporter-0.2.0 -m "Chart 0.2.0"
git push origin chart/prometheus-universal-exporter-0.2.0
```

Once CI has passed on the tagged commit, the workflow writes the version's
section of `CHANGELOG.md` into `Chart.yaml` as the `artifacthub.io/changes`
annotation (`tools/chart-changes.py`), which is the changelog Artifact Hub
shows for the version: a line of `### What changed for you` is a change of
the kind `changed`, of `### New` `added` and of `### Fixed` `fixed`, with its
links. The annotation is written at the release only, so `CHANGELOG.md`
stays the one place the changes are written, and `Chart.yaml` does not set
it; the tool refuses one that does. The workflow then re-runs the chart lint
and template checks, checks that the image
the chart deploys by default, `ghcr.io/eenchev/prometheus-universal-exporter:<appVersion>`,
exists (`docker buildx imagetools inspect`), packages the chart exactly as
`Chart.yaml` declares it, pushes it to
`oci://ghcr.io/eenchev/charts/prometheus-universal-exporter`, signs it with
cosign by the digest `helm push` reported — not by the tag, which could be
moved between the push and the signature — verifies that signature, and
creates a GitHub Release with the archive and the version's section of
`CHANGELOG.md` as its description. When the image does not exist, the
release fails before anything is pushed, saying to release the exporter first.

To verify a published chart by its digest:

```sh
cosign verify ghcr.io/eenchev/charts/prometheus-universal-exporter@sha256:<digest> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/eenchev/prometheus-universal-exporter/\.github/workflows/release-chart\.yml@refs/tags/chart/prometheus-universal-exporter-[0-9]+\.[0-9]+\.[0-9]+$'
```

`cosign verify` also accepts the tag, which it resolves to that digest.

`appVersion` in `Chart.yaml` is the exporter release a chart version deploys:
`image.tag` is empty by default, which renders `appVersion`, so installing a
chart version always runs the exporter release it was validated against. It is
maintained by hand, and the Artifact Hub `artifacthub.io/images` annotation
names the same tag; a test fails when they disagree. Release the exporter
first, so the image the chart points at exists when the chart is published;
the chart release checks it and refuses otherwise.

A release of both, say 1.1.0:

1. Run `python3 tools/changelog.py release exporter 1.1.0`, commit, push, and
   wait for CI. Tag and push `exporter/prometheus-universal-exporter-v1.1.0`,
   and wait for `release.yml` to publish the image.
2. In `Chart.yaml`, set `version` (the chart's own version) and `appVersion:
   "1.1.0"`, and the `artifacthub.io/images` tag to `1.1.0`. Update the
   `--version` in the `helm install` examples of `README.md` and the chart
   README. Run `python3 tools/changelog.py release chart <version>`, whose
   section says that it deploys exporter 1.1.0. Commit, push, and wait for
   CI.
3. Tag and push `chart/prometheus-universal-exporter-<version>`.

Both workflows trigger on every tag in their namespace, not only well-formed
ones, and fail fast on a tag that does not match the required format — a tag
like `exporter/prometheus-universal-exporter-1.0.0` (no `v`) or
`chart/prometheus-universal-exporter-0.2` reports the expected format instead of
matching no workflow and looking like it released.

## GHCR package visibility

A package pushed to GHCR is private until somebody says otherwise, and the first
symptom is a user running `helm install` against a public chart and being asked
to authenticate. Both packages — `prometheus-universal-exporter` (the image) and
`charts/prometheus-universal-exporter` (the chart) — have to be made public
once, in the repository's package settings on GitHub. Nothing in the workflows
can do it: `GITHUB_TOKEN` can push a package but cannot change its visibility.

Artifact Hub cannot index a private chart either, so this step comes before
registration rather than after.

## Artifact Hub

The chart is listed on [Artifact Hub](https://artifacthub.io/packages/search?repo=prometheus-universal-exporter),
which indexes the OCI repository rather than the Git repository. `Chart.yaml`
carries what it shows — the maintainer, home, sources, keywords and
`artifacthub.io/*` annotations — and `.artifacthub-repo.yml` at the repository
root is the ownership file it reads, with the repository ID Artifact Hub
generated at registration.

Nothing needs doing per release: Artifact Hub polls the OCI repository and
picks a new chart version up on its next index run.
After a release, check that the new version appears.

The registration was manual, done once, and is recorded here in case it has to
be redone — for example after the OCI repository moves:

1. Publish at least one chart version, and make the GHCR package public as
   above; Artifact Hub cannot index a private chart.
2. Sign in at [artifacthub.io](https://artifacthub.io).
3. Open the control panel and add a repository.
4. Choose the **Helm charts** kind and the **OCI** flavour.
5. Give it the URL `oci://ghcr.io/eenchev/charts/prometheus-universal-exporter`.
6. Copy the repository ID Artifact Hub generates.
7. Put it in `.artifacthub-repo.yml` as `repositoryID`, then commit and push.

Do not change `repositoryID` otherwise: Artifact Hub would stop verifying
ownership and stop indexing new versions. A test in the Go suite fails if the
file stops parsing, loses its owners, or its `repositoryID` is not a UUID.
