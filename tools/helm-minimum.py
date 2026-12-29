"""Check the chart with the oldest helm it supports, beside the pinned one.

The chart README names a minimum helm (HELM_MINIMUM_VERSION in the Makefile).
CI and `make helm-test` check the chart with the pinned helm, HELM_VERSION,
and nothing else would notice a template that the older release cannot read
or renders differently. So this lints the chart with the minimum helm and
renders a set of cases with both, which must produce the same manifests.

The manifests are compared as YAML, not as text: the two releases place blank
lines between documents differently, which no Kubernetes object sees.

Usage: python3 tools/helm-minimum.py MINIMUM_HELM [PINNED_HELM]
PINNED_HELM defaults to the helm on PATH.
"""

import subprocess
import sys

import yaml

CHART = "charts/prometheus-universal-exporter"

# Each case turns on part of the chart, so between them every template
# renders something.
CASES = [
    [],
    ["--set-json", 'monitors=[{"name":"service-targets","enabled":true,"type":"service","collector":"example","interval":"30s","scrapeTimeout":"10s"},{"name":"pod-targets","enabled":true,"type":"pod","collector":"example","interval":"30s","scrapeTimeout":"10s"}]'],
    ["--set-json", 'probes=[{"name":"sites","collector":"example","targets":["https://www.example.com"],"targetLabels":{"team":"web"}},{"name":"ingresses","collector":"example","ingress":{"selector":{"matchLabels":{"probe":"true"}}}}]'],
    ["--set", "staticTargets.enabled=true", "--set-file", "staticTargets.data=configs/static-targets.example.yaml", "--set-file", "config.data.config\\.yaml=configs/config.otlp.example.yaml"],
    # The allocator's token Secret is named, so the chart generates no
    # random token, which would differ between any two renders.
    ["--set", "allocator.enabled=true", "--set", "allocator.tokenSecret.name=allocator-token", "--set-json", 'allocator.selfMetrics={"otlp":{"enabled":true,"endpoint":"http://otel-collector:4318/v1/metrics"}}'],
    ["--set", "allocator.enabled=true", "--set", "allocator.tokenSecret.name=allocator-token", "--set", "autoscaling.enabled=true", "--set", "podDisruptionBudget.enabled=true"],
    ["--set", "allocator.enabled=true", "--set", "allocator.tokenSecret.name=allocator-token", "--set", "autoscaling.enabled=true", "--set", "autoscaling.type=keda", "--set", "autoscaling.targetBusy=1.5", "--set", "autoscaling.targetStaticTargetsPerPod=40", "--set", "autoscaling.keda.prometheusAddress=http://prometheus:9090", "--set-json", 'autoscaling.keda.prometheusMetadata={"unsafeSsl":true}'],
    ["--set", "webAuth.enabled=true", "--set", "webAuth.secretName=exporter-auth", "--set-json", 'monitors=[{"name":"t","enabled":true,"type":"service","collector":"example"}]'],
    ["--set", "healthProbes.mode=exec", "--set", "strategy.type=Recreate", "--set", "goGC.percent=400"],
]

# Values the chart's schema or templates refuse, which both helms must
# refuse too: the minimum helm has to read the schema as strictly as the
# pinned one, or it installs what the chart means to reject.
REFUSED = [
    ["--set-json", "replicaCount=2147483648"],
    ["--set", "allocator.enabled=true", "--set-json", 'allocator.selfMetrics={"grups":{}}'],
    ["--set", "server.listenAddress=:http"],
    ["--set", "server.shutdownDelay=10s", "--set", "terminationGracePeriodSeconds=20"],
]


def refuses(helm, *args):
    return subprocess.run([helm, *args], capture_output=True, text=True).returncode != 0


def run(helm, *args):
    result = subprocess.run([helm, *args], capture_output=True, text=True)
    if result.returncode != 0:
        sys.exit(f"{helm} {' '.join(args)} failed:\n{result.stderr}")
    return result.stdout


def manifests(rendered):
    return [document for document in yaml.safe_load_all(rendered) if document]


def main() -> int:
    if len(sys.argv) not in (2, 3):
        sys.exit(__doc__)
    minimum = sys.argv[1]
    pinned = sys.argv[2] if len(sys.argv) == 3 else "helm"
    print(run(minimum, "version", "--short").strip(), "beside", run(pinned, "version", "--short").strip())
    run(minimum, "lint", CHART)
    for case in CASES:
        old = manifests(run(minimum, "template", "test", CHART, *case))
        new = manifests(run(pinned, "template", "test", CHART, *case))
        if not new:
            sys.exit(f"helm template rendered nothing with {case}")
        if old != new:
            for index, (a, b) in enumerate(zip(old, new)):
                if a != b:
                    sys.exit(f"the two helms render different manifests with {case}; the first that differs is document {index + 1}:\n{yaml.safe_dump(a)}\nagainst\n{yaml.safe_dump(b)}")
            sys.exit(f"the two helms render {len(old)} and {len(new)} manifests with {case}")
        print(f"same {len(new)} manifests with {case or 'the defaults'}")
    for case in REFUSED:
        for helm in (minimum, pinned):
            if not refuses(helm, "template", "test", CHART, *case):
                sys.exit(f"{helm} template accepted {case}, which the chart refuses")
        print(f"both refuse {case}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
