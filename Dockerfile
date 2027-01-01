ARG GO_VERSION=1.27
ARG PYTHON_VERSION=3.12
ARG LXML_VERSION=6.2.1
ARG PYYAML_VERSION=6.0.5
ARG PYTHON_DATEUTIL_VERSION=2.9.0.post0

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build

WORKDIR /src

# go.mod replaces gojq with the copy in third_party (third_party/gojq/PATCH.md),
# which the download reads the requirements of.
COPY go.mod go.sum ./
COPY third_party/gojq/go.mod third_party/gojq/go.mod
RUN go mod download

# The build context holds only what the binaries are built from
# (.dockerignore): a change to the docs, the tests, the chart or the
# workflows leaves this layer, and every one after it, cached.
COPY . .

# The build arguments are declared here, after the module download, not at the
# top of the stage: every RUN after an ARG depends on its value, and REVISION
# changes with every commit, so declared earlier it would make go mod download
# miss the layer cache on every build. TARGETOS and TARGETARCH come here too,
# so one download serves every platform the image is built for.
ARG TARGETOS
ARG TARGETARCH
# REQUEST_TYPES selects the request types built in, as a comma-separated list
# such as "http". Empty, the default, builds every type but the opt-in ones
# (docs/CONFIGURATION.md, Choosing request types at build time).
ARG REQUEST_TYPES
# OPT_IN_REQUEST_TYPES adds opt-in request types, which the published image
# leaves out, as a comma-separated list, such as "imap,pop3".
ARG OPT_IN_REQUEST_TYPES
# SQL_DRIVERS adds the sql request type's opt-in database drivers, as a
# comma-separated list such as "oracle,snowflake". Empty, the default, the
# type has its built-in mysql, postgres and sqlserver drivers alone.
ARG SQL_DRIVERS
# DISCOVERY_RULES, set to anything, builds the discovery rules in: observers,
# and the rules that make targets of their endpoints (docs/DISCOVERY-RULES.md),
# which the published image leaves out.
ARG DISCOVERY_RULES
# VERSION is the release this image is, reported by --version and the
# http_exporter_build_info self-metric. Empty, the version Go stamps is used.
ARG VERSION
# REVISION is the commit the image is built from, reported the same way. The
# build stage has no git, and the build context no .git (.dockerignore), so Go
# cannot stamp it itself; the release workflow passes the tag's commit.
ARG REVISION

# Go's build cache is a cache mount, kept by the builder from one build to
# the next: a change to some packages recompiles those alone, and a new
# REVISION, which the link alone reads, only relinks. The mount is never part
# of the image, and with -trimpath the binaries are the same with or without
# it. The linux/amd64 and linux/arm64 builds share it, as Go's cache allows.
RUN --mount=type=cache,target=/root/.cache/go-build \
    tags="$(sh tools/request-type-tags.sh "${REQUEST_TYPES}" "${SQL_DRIVERS}" "${OPT_IN_REQUEST_TYPES}" "${DISCOVERY_RULES:+discovery_rules}")" || exit 1; \
    CGO_ENABLED=0 \
    GOOS=${TARGETOS} \
    GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.revision=${REVISION}" -tags "${tags}" \
    -o /out/prometheus-universal-exporter . \
    && CGO_ENABLED=0 \
    GOOS=${TARGETOS} \
    GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.revision=${REVISION}" -tags "${tags}" \
    -o /out/pue-allocator ./cmd/pue-allocator

# The Python image, made ready here and copied from into the final image, which
# takes the interpreter and the few Debian packages it needs, and leaves out
# the shell, apt, util-linux and the rest of the base.
FROM python:${PYTHON_VERSION}-slim AS python

# Debian security fixes are applied at build time rather than waiting for the
# next python image, so a rebuild picks them up as soon as Debian ships them.
# tzdata gives Python scripts the named time zones zoneinfo and dateutil.tz
# read, the one kind of file the Python sandbox lets a script open. This
# layer depends on the python image alone, so the update workflow's bump of
# a library below reuses it.
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y --no-install-recommends \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends tzdata \
    && groupadd --system --gid 65532 exporter \
    && useradd --system --uid 65532 --gid exporter exporter \
    && rm -rf /var/lib/apt/lists/*

# The library versions are declared after the system layer, not before it:
# every RUN after an ARG depends on its value, so declared earlier a new
# version would run apt-get again too.
ARG LXML_VERSION
ARG PYYAML_VERSION
ARG PYTHON_DATEUTIL_VERSION

# pip is removed once the libraries are in: the exporter never installs a
# package at runtime, so pip would only be attack surface, and its CVEs would
# be reported against the image.
RUN pip install --no-cache-dir \
    lxml==${LXML_VERSION} \
    PyYAML==${PYYAML_VERSION} \
    python-dateutil==${PYTHON_DATEUTIL_VERSION} \
    && python -m pip uninstall -y pip \
    && rm -rf /usr/local/lib/python3*/ensurepip

# The final image's files, in /rootfs:
#
#   - the packages the interpreter's modules and the exporter need, their files
#     and their entries of dpkg's database, by which a scanner finds them;
#   - what their installation made: the CA bundle, the users and the C.UTF-8
#     locale;
#   - Python, without the modules for a terminal, SQLite, dbm files, libuuid and
#     OpenSSL, whose libraries are left out. uuid works without its own, and
#     hashlib and hmac with the hashes built into Python. The exporter's TLS is
#     Go's, and a script may not import ssl, so OpenSSL would only bring its
#     vulnerabilities.
RUN set -eu; \
    packages="base-files ca-certificates libbz2-1.0 libc6 libcrypt1 libffi8 libgcc-s1 liblzma5 libzstd1 netbase tzdata zlib1g"; \
    rm -f /usr/local/lib/python3*/lib-dynload/_curses*.so /usr/local/lib/python3*/lib-dynload/_dbm.*.so \
        /usr/local/lib/python3*/lib-dynload/_ssl.*.so /usr/local/lib/python3*/lib-dynload/_hashlib.*.so \
        /usr/local/lib/python3*/lib-dynload/_gdbm.*.so /usr/local/lib/python3*/lib-dynload/_sqlite3.*.so \
        /usr/local/lib/python3*/lib-dynload/_tkinter.*.so /usr/local/lib/python3*/lib-dynload/_uuid.*.so /usr/local/lib/python3*/lib-dynload/readline.*.so; \
    mkdir -p /rootfs/var/lib/dpkg; \
    { dpkg-query --listfiles $packages | grep -v -e '^/\.$' -e '^/usr/share/man' -e '^/usr/share/locale'; \
      find /etc/ssl/certs /usr/lib/locale/C.utf8 /usr/local; \
      ls -d /etc/passwd /etc/group /etc/nsswitch.conf /etc/localtime; } \
    | sort -u | tar --create --no-recursion --files-from=- | tar --extract --preserve-permissions --directory=/rootfs; \
    dpkg-query --status $packages > /rootfs/var/lib/dpkg/status

FROM scratch

LABEL org.opencontainers.image.source="https://github.com/eenchev/prometheus-universal-exporter"
LABEL org.opencontainers.image.description="Prometheus Universal Exporter"
LABEL org.opencontainers.image.licenses="Apache-2.0"

ENV PATH=/usr/local/bin:/usr/bin:/bin LANG=C.UTF-8

COPY --from=python /rootfs/ /

# Every library a script may name loads, and so does each module of Python's
# own that is written in C: one whose Debian library is left out above fails the
# build here. There is no shell to run it with.
RUN ["/usr/local/bin/python3", "-B", "-c", "import glob, hashlib, hmac, importlib, sysconfig, uuid, zoneinfo, lxml.etree, lxml.html, yaml, dateutil.tz; [importlib.import_module(f.rsplit('/', 1)[1].split('.')[0]) for f in glob.glob(sysconfig.get_config_var('DESTSHARED') + '/*.so') if '_test' not in f and 'xx' not in f]; assert all(hmac.new(b'k', b'm', h).digest() and hashlib.new(h) for h in hashlib.algorithms_guaranteed if not h.startswith('shake')) and zoneinfo.ZoneInfo('Europe/Sofia') and dateutil.tz.gettz('Europe/Berlin')"]

COPY --from=build /out/prometheus-universal-exporter /bin/prometheus-universal-exporter
# The target allocator, run from the same image with its own entrypoint,
# /bin/pue-allocator (docs/ALLOCATOR.md).
COPY --from=build /out/pue-allocator /bin/pue-allocator

# By number, not name: Kubernetes checks runAsNonRoot against the image's
# user only when it is numeric, and refuses to start a named one.
USER 65532:65532

EXPOSE 8080

# The container's health is the exporter's readiness, asked by the exporter
# itself (--healthcheck), since the image has no curl or wget. It asks the
# listen address CMD gives; a container run with another one, or as the
# allocator (--entrypoint /bin/pue-allocator), sets its own health command,
# such as /bin/pue-allocator --healthcheck --web.listen-address=:9116, or
# none. Kubernetes ignores HEALTHCHECK and runs the chart's probes instead.
HEALTHCHECK CMD ["/bin/prometheus-universal-exporter", "--healthcheck", "--web.listen-address=:8080"]

ENTRYPOINT ["/bin/prometheus-universal-exporter"]

CMD ["--config.file=/etc/prometheus-universal-exporter/config.yaml", "--web.listen-address=:8080"]