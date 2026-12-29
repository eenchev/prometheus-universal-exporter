{{- /* The blocks of values the templates read keys of. Helm takes a null for
     "delete this key and its defaults", and an empty `ingress:` in a values
     file, its keys commented out, is a null: the templates then failed with
     "nil pointer evaluating interface {}.enabled", naming no key. Every
     template includes this first, so the failure names the block and says
     what to do, whichever template Helm renders first. A null allocator,
     webAuth, targetAuth, sshAuth, sqlAuth, kubernetesAccess, healthProbes
     or goGC is that feature off, and is not refused. */ -}}
{{- define "prometheus-universal-exporter.requireBlocks" -}}
{{- range $path := list "image" "serviceAccount" "service" "neg" "ingress" "server" "staticTargets" "staticTargets.monitor" "config" "selfMetrics" "goMemLimit" "autoscaling" "autoscaling.keda" "podDisruptionBudget" "networkPolicy" "allocator.tokenSecret" "allocator.staticTargets" "allocator.networkPolicy" "allocator.pdb" "allocator.scrapeConfig" -}}
{{- $parts := splitList "." $path -}}
{{- $block := index $.Values (first $parts) -}}
{{- if and (eq (len $parts) 2) (kindIs "map" $block) -}}
{{- $block = index $block (last $parts) -}}
{{- else if eq (len $parts) 2 -}}
{{- $block = dict -}}
{{- end -}}
{{- if kindIs "invalid" $block -}}
{{- fail (printf "%s is null, which removes every default the chart has under it: an empty `%s:` in a values file, its keys commented out, or --set %s=null. Delete the key to keep the defaults, or write the keys you mean under it" $path (last $parts) $path) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "prometheus-universal-exporter.extraArgs" -}}
{{- /* The chart already renders the flags below from named values. Go's flag
       package keeps the last occurrence, so an extraArgs entry repeating one of
       them would win silently — and for --web.listen-address the container port
       and the probes would still follow server.listenAddress, leaving a pod
       that listens on one port while Kubernetes checks another. Rejecting the
       collision while rendering costs nothing; debugging it costs an
       afternoon. */ -}}
{{- $managed := dict
  "--config.file" "the chart renders the configuration itself, so change it through config.data, or set config.enabled to false and supply the ConfigMap yourself"
  "--web.listen-address" "set server.listenAddress instead"
  "--web.self-metrics-path" "set selfMetrics.path instead"
  "--python.path" "set server.pythonPath instead"
  "--config.watch-interval" "set server.configWatchInterval instead"
  "--static-targets.file" "set staticTargets.enabled and staticTargets.data instead"
  "--web.static-targets-path" "set staticTargets.path instead"
  "--config.expand-env" "set server.expandEnv instead"
  "--static-targets.expand-env" "set staticTargets.expandEnv instead, or allocator.staticTargets.expandEnv with the allocator"
  "--log.level" "set server.logLevel instead"
  "--probe.timeout-offset" "set server.probeTimeoutOffset instead"
  "--probe.default-timeout" "set server.probeDefaultTimeout instead"
  "--probe.max-timeout" "set server.probeMaxTimeout instead"
  "--probe.max-concurrent" "set server.probeMaxConcurrent instead"
  "--python.max-workers" "set server.pythonMaxWorkers instead"
  "--python.max-idle-workers" "set server.pythonMaxIdleWorkers instead"
  "--python.idle-timeout" "set server.pythonIdleTimeout instead"
  "--runtime.memory-limit-ratio" "set goMemLimit.ratio instead"
  "--web.enable-lifecycle" "set server.enableLifecycle instead"
  "--web.debug" "set server.debug instead"
  "--web.gzip-level" "set server.gzipLevel instead"
  "--web.status-refresh" "set server.statusRefresh instead"
  "--web.allowed-hosts" "set server.allowedHosts instead; with ingress.enabled the chart adds ingress.hosts' names itself"
  "--web.shutdown-timeout" "set server.shutdownTimeout instead"
  "--web.shutdown-delay" "set server.shutdownDelay instead"
  "--allocator.url" "set allocator.enabled instead, which points the exporter at the chart's allocator"
  "--allocator.cache-dir" "the chart sets it with allocator.enabled, to the pod's cache volume"
  "--allocator.member" "the chart sets it with allocator.enabled, to the pod's name"
  "--allocator.advertise" "the chart sets it with allocator.enabled, to the pod's address and server.listenAddress's port"
  "--allocator.token-file" "set allocator.tokenSecret instead"
  "--allocator.capacity" "set server.allocatorCapacity instead" -}}
{{- /* These flags make the exporter print something and exit instead of
       serving, so a pod started with one would restart for ever. */ -}}
{{- $oneShot := dict
  "--dry-run" "would make the exporter validate its configuration and exit, so the pod would never serve; run --dry-run as a separate command, a Job or an init container instead"
  "--print-schema" "would make the exporter print a JSON Schema and exit, so the pod would never serve; run it as a separate command instead"
  "--version" "would make the exporter print its version and exit, so the pod would never serve; the version is in the http_exporter_build_info self-metric"
  "--login.authorize" "would make the exporter wait for a sign-in in a browser and exit, so the pod would never serve; run it as a separate command and put the token in a Secret"
  "--login.authorize-url" "goes with --login.authorize, which is run as a separate command"
  "--login.redirect-url" "goes with --login.authorize, which is run as a separate command"
  "--login.token-file" "goes with --login.authorize, which is run as a separate command"
  "--healthcheck" "would make the exporter run its health check and exit, so the pod would never serve; set healthProbes.mode to exec for probes that run it"
  "--help" "would make the exporter print its usage and exit, so the pod would never serve"
  "--h" "would make the exporter print its usage and exit, so the pod would never serve" -}}
{{- range $arg := .Values.extraArgs -}}
{{- $text := $arg | toString -}}
{{- if not (hasPrefix "--" $text) -}}
{{- fail (printf "extraArgs entry %q must start with `--`, for example \"--some.new-flag=value\"" $text) -}}
{{- end -}}
{{- $name := $text | splitList "=" | first -}}
{{- if hasKey $oneShot $name -}}
{{- fail (printf "extraArgs entry %q %s" $text (get $oneShot $name)) -}}
{{- end -}}
{{- if hasKey $managed $name -}}
{{- fail (printf "extraArgs entry %q sets %s, which the chart already manages; %s" $text $name (get $managed $name)) -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.validateMounts" -}}
{{- /* A pod cannot mount two volumes at one path, and Kubernetes says so only
       once the Deployment is applied; a mount at the configuration directory
       would, where it is accepted, replace it, so the exporter starts with no
       config.yaml and crash-loops with an error that points at the file
       rather than at the mount that hid it. So every path the chart mounts,
       and every extraVolumeMounts entry, has to be a path of its own. Paths
       are compared cleaned, so a trailing slash does not hide a collision. */ -}}
{{- $taken := dict "/etc/prometheus-universal-exporter" "the configuration directory" -}}
{{- $static := and $.Values.staticTargets $.Values.staticTargets.enabled -}}
{{- if $static -}}
{{- $_ := set $taken "/etc/prometheus-universal-exporter-static-targets" "the static target directory" -}}
{{- end -}}
{{- /* In allocator mode the pod mounts its cache directory and the
       token's Secret. */ -}}
{{- $allocator := and $.Values.allocator $.Values.allocator.enabled -}}
{{- if $allocator -}}
{{- $_ := set $taken (include "prometheus-universal-exporter.allocatorCacheDir" .) "the allocator cache directory" -}}
{{- $_ := set $taken (include "prometheus-universal-exporter.allocatorTokenDir" .) "the allocator token directory" -}}
{{- end -}}
{{- /* With kubernetesAccess the pod mounts its service account's token,
       which kubernetes collectors list with. */ -}}
{{- $kubernetes := (.Values.kubernetesAccess | default dict).enabled -}}
{{- if $kubernetes -}}
{{- $_ := set $taken "/var/run/secrets/kubernetes.io/serviceaccount" "the service account token directory" -}}
{{- end -}}
{{- range $name := list "targetAuth" "webAuth" "sshAuth" "sqlAuth" -}}
{{- $auth := index $.Values $name -}}
{{- if and $auth $auth.enabled -}}
{{- $path := $auth.mountPath | toString | clean -}}
{{- if hasKey $taken $path -}}
{{- fail (printf "%s.mountPath %q is also %s, and a pod cannot mount two volumes at one path; choose another path" $name (toString $auth.mountPath) (get $taken $path)) -}}
{{- end -}}
{{- $_ := set $taken $path (printf "%s.mountPath" $name) -}}
{{- end -}}
{{- end -}}
{{- $extra := dict -}}
{{- range $mount := .Values.extraVolumeMounts -}}
{{- $path := $mount.mountPath | toString | clean -}}
{{- if hasKey $taken $path -}}
{{- fail (printf "extraVolumeMounts uses mountPath %q, which the chart already mounts as %s; choose another path" (toString $mount.mountPath) (get $taken $path)) -}}
{{- end -}}
{{- if hasKey $extra $path -}}
{{- fail (printf "extraVolumeMounts uses mountPath %q twice, and a pod cannot mount two volumes at one path; give each entry a path of its own" (toString $mount.mountPath)) -}}
{{- end -}}
{{- $_ := set $extra $path true -}}
{{- end -}}
{{- /* The configuration directory, the static target directory and the
       credential directories are ConfigMap, Secret and projected volumes,
       which the kubelet mounts read-only. A mount below one of them, a
       subPath file mount among them, needs its mount point created inside
       that volume, which fails, so the container is never started
       (CreateContainerError), with nothing said where the values were
       written; and so does the configuration or static target directory
       below an enabled credential directory. The runtime mounts a
       parent before what is below it, whichever is written first. */ -}}
{{- $readOnly := list (dict "path" "/etc/prometheus-universal-exporter" "what" "the configuration directory /etc/prometheus-universal-exporter" "kind" "ConfigMap" "hint" "; to add a file to it, add the file to config.data instead") -}}
{{- if $static -}}
{{- $readOnly = append $readOnly (dict "path" "/etc/prometheus-universal-exporter-static-targets" "what" "the static target directory /etc/prometheus-universal-exporter-static-targets" "kind" "ConfigMap" "hint" "") -}}
{{- end -}}
{{- if $allocator -}}
{{- $readOnly = append $readOnly (dict "path" (include "prometheus-universal-exporter.allocatorTokenDir" .) "what" (printf "the allocator token directory %s" (include "prometheus-universal-exporter.allocatorTokenDir" .)) "kind" "Secret" "hint" "") -}}
{{- end -}}
{{- if $kubernetes -}}
{{- $readOnly = append $readOnly (dict "path" "/var/run/secrets/kubernetes.io/serviceaccount" "what" "the service account token directory /var/run/secrets/kubernetes.io/serviceaccount" "kind" "projected" "hint" "") -}}
{{- end -}}
{{- range $name := list "targetAuth" "webAuth" "sshAuth" "sqlAuth" -}}
{{- $auth := index $.Values $name -}}
{{- if and $auth $auth.enabled -}}
{{- $readOnly = append $readOnly (dict "path" ($auth.mountPath | toString | clean) "what" (printf "%s.mountPath %q" $name (toString $auth.mountPath)) "kind" (ternary "projected" "Secret" (eq $name "sshAuth")) "hint" "" "name" $name) -}}
{{- end -}}
{{- end -}}
{{- range $inner := $readOnly -}}
{{- range $outer := $readOnly -}}
{{- if and (ne $inner.path $outer.path) (hasPrefix (printf "%s/" (trimSuffix "/" $outer.path)) $inner.path) -}}
{{- if $inner.name -}}
{{- fail (printf "%s is inside %s, a read-only %s volume in which the mount point cannot be created, so the container would never start; choose a path outside %s" $inner.what $outer.what $outer.kind $outer.path) -}}
{{- end -}}
{{- fail (printf "%s holds %s, which cannot be mounted inside that read-only %s volume, so the container would never start; choose a path that is not above %s" $outer.what $inner.what $outer.kind $inner.path) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $mount := .Values.extraVolumeMounts -}}
{{- $path := $mount.mountPath | toString | clean -}}
{{- range $outer := $readOnly -}}
{{- if and (ne $path $outer.path) (hasPrefix (printf "%s/" (trimSuffix "/" $outer.path)) $path) -}}
{{- fail (printf "extraVolumeMounts uses mountPath %q, which is inside %s, a read-only %s volume in which the mount point cannot be created, so the container would never start; mount it outside %s%s" (toString $mount.mountPath) $outer.what $outer.kind $outer.path $outer.hint) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* The allocator's pod is held to what validateMounts holds the
       exporter's to, over the directories it mounts itself: the
       configuration directory always, the static target and the probe
       targets directories while it reads those files, the token's directory
       always, and the service account token's directory while its
       token is mounted, a kubernetes discovery source's or
       serviceAccount.automount's. Every one of them is a ConfigMap, Secret
       or projected volume, which the kubelet mounts read-only, so no
       allocator.extraVolumeMounts entry may be at one of them or below
       one, nor two entries at one path; one at the service account token's
       directory would, moreover, hide the token a kubernetes source lists
       EndpointSlices with. */ -}}
{{- define "prometheus-universal-exporter.validateAllocatorMounts" -}}
{{- $allocator := .Values.allocator -}}
{{- $readOnly := list (dict "path" "/etc/prometheus-universal-exporter" "what" "the configuration directory /etc/prometheus-universal-exporter" "kind" "ConfigMap" "hint" "; to add a file to it, add the file to config.data instead") -}}
{{- if include "prometheus-universal-exporter.allocatorStaticTargets" . -}}
{{- $readOnly = append $readOnly (dict "path" "/etc/prometheus-universal-exporter-static-targets" "what" "the static target directory /etc/prometheus-universal-exporter-static-targets" "kind" "ConfigMap" "hint" "") -}}
{{- end -}}
{{- if $allocator.probeJobs -}}
{{- $readOnly = append $readOnly (dict "path" "/etc/prometheus-universal-exporter-probe-targets" "what" "the probe targets directory /etc/prometheus-universal-exporter-probe-targets" "kind" "ConfigMap" "hint" "") -}}
{{- end -}}
{{- $readOnly = append $readOnly (dict "path" (include "prometheus-universal-exporter.allocatorTokenDir" .) "what" (printf "the allocator token directory %s" (include "prometheus-universal-exporter.allocatorTokenDir" .)) "kind" "Secret" "hint" "") -}}
{{- if or (include "prometheus-universal-exporter.allocatorUsesKubernetes" .) .Values.serviceAccount.automount -}}
{{- $readOnly = append $readOnly (dict "path" "/var/run/secrets/kubernetes.io/serviceaccount" "what" "the service account token directory /var/run/secrets/kubernetes.io/serviceaccount" "kind" "projected" "hint" "") -}}
{{- end -}}
{{- $extra := dict -}}
{{- range $mount := $allocator.extraVolumeMounts -}}
{{- $path := $mount.mountPath | toString | clean -}}
{{- range $taken := $readOnly -}}
{{- if eq $path $taken.path -}}
{{- fail (printf "allocator.extraVolumeMounts uses mountPath %q, which the chart already mounts as %s; choose another path" (toString $mount.mountPath) $taken.what) -}}
{{- end -}}
{{- end -}}
{{- if hasKey $extra $path -}}
{{- fail (printf "allocator.extraVolumeMounts uses mountPath %q twice, and a pod cannot mount two volumes at one path; give each entry a path of its own" (toString $mount.mountPath)) -}}
{{- end -}}
{{- $_ := set $extra $path true -}}
{{- range $outer := $readOnly -}}
{{- if hasPrefix (printf "%s/" (trimSuffix "/" $outer.path)) $path -}}
{{- fail (printf "allocator.extraVolumeMounts uses mountPath %q, which is inside %s, a read-only %s volume in which the mount point cannot be created, so the container would never start; mount it outside %s%s" (toString $mount.mountPath) $outer.what $outer.kind $outer.path $outer.hint) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* sshAuth mounts what an sshfile collector reads: a Secret's private
       key, its passphrase and a password, and the known_hosts lines. Each
       mistake below would otherwise render a pod Kubernetes refuses, as it
       does a projected Secret source without a name, or one whose every SSH
       scrape fails, with no credential or no known host to check the
       server by. The checks are the values schema's, so both refuse alike;
       this one stands where the schema is skipped. A known_hosts entry is
       told by its shape alone, a line that is not a comment with a host, a
       key type and a key (sshKnownHostsEntry below); whether the key is one
       is the exporter's to say. */ -}}
{{- define "prometheus-universal-exporter.validateSSHAuth" -}}
{{- $ssh := .Values.sshAuth -}}
{{- if and $ssh $ssh.enabled -}}
{{- if not $ssh.secretName -}}
{{- fail "sshAuth.secretName is required when sshAuth.enabled is true: name the Secret holding the SSH private key or password" -}}
{{- end -}}
{{- if not (or $ssh.privateKeyKey $ssh.passwordKey) -}}
{{- fail "sshAuth.enabled is true but neither sshAuth.privateKeyKey nor sshAuth.passwordKey names a key of the Secret; set one of them, or both" -}}
{{- end -}}
{{- if and $ssh.passphraseKey (not $ssh.privateKeyKey) -}}
{{- fail "sshAuth.passphraseKey is set without sshAuth.privateKeyKey, but a passphrase only decrypts a private key; set sshAuth.privateKeyKey or leave sshAuth.passphraseKey empty" -}}
{{- end -}}
{{- if and $ssh.knownHosts $ssh.knownHostsSecretKey -}}
{{- fail "sshAuth.knownHosts and sshAuth.knownHostsSecretKey are both set, but the mounted known_hosts file comes from one of them only; put every line in one of them and leave the other empty" -}}
{{- end -}}
{{- if not (or $ssh.knownHosts $ssh.knownHostsSecretKey) -}}
{{- fail "sshAuth.enabled is true but no known hosts are given, and the exporter refuses an SSH server it cannot verify; set sshAuth.knownHosts to the lines `ssh-keyscan <host>` prints, or sshAuth.knownHostsSecretKey to the Secret's key holding them" -}}
{{- end -}}
{{- if and $ssh.knownHosts (not (regexMatch (include "prometheus-universal-exporter.sshKnownHostsEntry" .) (toString $ssh.knownHosts))) -}}
{{- fail "sshAuth.knownHosts holds no known_hosts entry: no line that is not a comment has a host, a key type and a key; set it to the lines `ssh-keyscan <host>` prints" -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* sqlAuth mounts what an sql collector reads: a Secret's database
       password, a Snowflake private key, and the TLS CA bundle and client
       certificate and key. Each mistake below would otherwise render a pod
       Kubernetes refuses, as it does a Secret volume without a name, or one
       whose every SQL scrape fails, with nothing mounted or a file a
       collector cannot use alone: a client certificate without its key or a
       key without its certificate. There is no passphrase: the exporter
       reads only an unencrypted Snowflake key. The checks are the values schema's, so both refuse
       alike; this one stands where the schema is skipped. */ -}}
{{- define "prometheus-universal-exporter.validateSQLAuth" -}}
{{- $sql := .Values.sqlAuth -}}
{{- if and $sql (hasKey $sql "passphraseKey") -}}
{{- fail "sqlAuth.passphraseKey is not a key of sqlAuth: the exporter reads only an unencrypted private key (an encrypted one cannot be decrypted), so remove its passphrase (openssl pkcs8 -topk8 -nocrypt, see the SQL documentation) and leave sqlAuth.passphraseKey out" -}}
{{- end -}}
{{- if and $sql $sql.enabled -}}
{{- if not $sql.secretName -}}
{{- fail "sqlAuth.secretName is required when sqlAuth.enabled is true: name the Secret holding the database credentials" -}}
{{- end -}}
{{- if not (or $sql.passwordKey $sql.privateKeyKey $sql.caKey $sql.certKey $sql.keyKey) -}}
{{- fail "sqlAuth.enabled is true but no key of the Secret is named; set at least one of sqlAuth.passwordKey, sqlAuth.privateKeyKey, sqlAuth.caKey, sqlAuth.certKey and sqlAuth.keyKey" -}}
{{- end -}}
{{- if and $sql.certKey (not $sql.keyKey) -}}
{{- fail "sqlAuth.certKey is set without sqlAuth.keyKey, but a client certificate is presented with its private key; set sqlAuth.keyKey or leave sqlAuth.certKey empty" -}}
{{- end -}}
{{- if and $sql.keyKey (not $sql.certKey) -}}
{{- fail "sqlAuth.keyKey is set without sqlAuth.certKey, but a client key is presented with its certificate; set sqlAuth.certKey or leave sqlAuth.keyKey empty" -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* A known_hosts entry somewhere in a text, the values schema's pattern
       for sshAuth.knownHosts: at the start of a line, after blanks, a field
       that does not begin a comment, then two more fields. */ -}}
{{- define "prometheus-universal-exporter.sshKnownHostsEntry" -}}
(^|\n)[ \t]*[^#\s]\S*[ \t]+\S+[ \t]+\S
{{- end }}
{{- /* The ConfigMap the inline known_hosts lines are rendered into. */ -}}
{{- define "prometheus-universal-exporter.sshKnownHostsName" -}}
{{- printf "%s-ssh-known-hosts" (include "prometheus-universal-exporter.fullname" .) -}}
{{- end }}
{{- define "prometheus-universal-exporter.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- /* The release's objects are named after the release, so two releases in
       one namespace do not claim the same names: <release>-<chart>, or the
       release name alone when it already holds the chart's name, as helm
       create's chart does. fullnameOverride names them outright.
       Kubernetes refuses a Service whose name begins with a digit, which a
       release's may, so such a release's objects get "pue-" in front. An
       override is not changed: one that begins with a digit fails rendering
       when a Service, the exporter's or the allocator's, would have it. */ -}}
{{- define "prometheus-universal-exporter.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- $fullname := .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- if and (regexMatch "^[0-9]" $fullname) (or .Values.service.enabled .Values.allocator.enabled) }}
{{- fail (printf "fullnameOverride %q begins with a digit, and Kubernetes refuses a Service of such a name; begin it with a letter" $fullname) }}
{{- end }}
{{- $fullname }}
{{- else }}
{{- $name := include "prometheus-universal-exporter.name" . }}
{{- $fullname := .Release.Name }}
{{- if not (contains $name $fullname) }}
{{- $fullname = printf "%s-%s" $fullname $name }}
{{- end }}
{{- if regexMatch "^[0-9]" $fullname }}
{{- $fullname = printf "pue-%s" $fullname }}
{{- end }}
{{- $fullname | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- define "prometheus-universal-exporter.namespace" -}}
{{- .Values.namespaceOverride | default .Release.Namespace -}}
{{- end }}
{{- /* A value as text: a number written out in full, anything else as it
       prints. Helm reads the numbers of a values file, and of --set-json, as
       floating point, and a template prints one of a million or more with an
       exponent: 2000000 as 2e+06, which is not what was written, and is no
       whole number to a flag or to a check that looks for digits. toJson
       writes the number out, 2000000, whether it was written 2000000, 2e6 or
       2000000.0, and a fraction as the fraction it is. */ -}}
{{- define "prometheus-universal-exporter.text" -}}
{{- if kindIs "float64" . }}{{ toJson . }}{{ else }}{{ toString . }}{{ end -}}
{{- end }}
{{- /* A whole number of the values, from (list name value least most),
       written out in full: the value is one by what it is, however it was
       written, and anything else — a fraction, a number outside least to
       most, a text that is no number — fails rendering. The digits are
       counted before they are read, since a number of 1e19 or more is
       beyond what a template can hold as a whole number. A value left out
       or null renders nothing, and is Kubernetes' to default. */ -}}
{{- define "prometheus-universal-exporter.wholeNumber" -}}
{{- if not (kindIs "invalid" (index . 1)) -}}
{{- $text := include "prometheus-universal-exporter.text" (index . 1) -}}
{{- $least := index . 2 | int64 -}}
{{- $most := index . 3 | int64 -}}
{{- if or (not (regexMatch "^-?(0|[1-9][0-9]{0,17})$" $text)) (lt (int64 $text) $least) (gt (int64 $text) $most) -}}
{{- fail (printf "%s %s must be a whole number from %d to %d" (index . 0) $text $least $most) -}}
{{- end -}}
{{- int64 $text -}}
{{- end -}}
{{- end }}
{{- /* A Kubernetes quantity above zero, from (list name value), for an
       autoscaler's averageValue: a number, written out as JSON writes it, so
       0.5 stays 0.5, or a string of a decimal number with m for thousandths,
       such as "1500m". Anything else, zero included, fails rendering, since
       Kubernetes would refuse it or the autoscaler scale to its maximum on
       it. A value left out or null renders nothing. */ -}}
{{- define "prometheus-universal-exporter.averageValue" -}}
{{- if not (kindIs "invalid" (index . 1)) -}}
{{- $text := include "prometheus-universal-exporter.text" (index . 1) -}}
{{- if or (not (regexMatch "^(0|[1-9][0-9]{0,17})(\\.[0-9]{1,9})?m?$" $text)) (regexMatch "^[0.]*m?$" $text) -}}
{{- fail (printf "%s %s must be a number above 0, or a Kubernetes quantity such as \"1500m\"" (index . 0) $text) -}}
{{- end -}}
{{- $text -}}
{{- end -}}
{{- end }}
{{- /* What scales the Deployment: hpa, the chart's own
       HorizontalPodAutoscaler, keda, a KEDA ScaledObject, or nothing with
       autoscaling off. */ -}}
{{- define "prometheus-universal-exporter.autoscaler" -}}
{{- if .Values.autoscaling.enabled }}{{ .Values.autoscaling.type | default "hpa" }}{{ end -}}
{{- end }}
{{- /* What both autoscalers need of autoscaling, and what only one takes. */ -}}
{{- define "prometheus-universal-exporter.validateAutoscaling" -}}
{{- $scaling := .Values.autoscaling -}}
{{- $type := include "prometheus-universal-exporter.autoscaler" . -}}
{{- if $type -}}
{{- if not (has $type (list "hpa" "keda")) -}}
{{- fail (printf "autoscaling.type %q must be hpa, a HorizontalPodAutoscaler, or keda, a KEDA ScaledObject" $type) -}}
{{- end -}}
{{- $minReplicas := include "prometheus-universal-exporter.wholeNumber" (list "autoscaling.minReplicas" $scaling.minReplicas 1 2147483647) -}}
{{- $maxReplicas := include "prometheus-universal-exporter.wholeNumber" (list "autoscaling.maxReplicas" $scaling.maxReplicas 1 2147483647) -}}
{{- if not $maxReplicas -}}
{{- fail "autoscaling.maxReplicas is null; an autoscaler needs the most replicas it may run" -}}
{{- end -}}
{{- if lt (int64 $maxReplicas) (int64 $minReplicas) -}}
{{- fail (printf "autoscaling.maxReplicas %s is below autoscaling.minReplicas %s" $maxReplicas $minReplicas) -}}
{{- end -}}
{{- $busy := include "prometheus-universal-exporter.averageValue" (list "autoscaling.targetBusy" $scaling.targetBusy) -}}
{{- $perPod := include "prometheus-universal-exporter.wholeNumber" (list "autoscaling.targetStaticTargetsPerPod" $scaling.targetStaticTargetsPerPod 1 2147483647) -}}
{{- /* Without the allocator every pod scrapes every static target, so the
       average per pod stays the whole count however many pods there are,
       and the autoscaler would only ever scale up. */ -}}
{{- if and $perPod (not (and .Values.allocator .Values.allocator.enabled)) -}}
{{- fail "autoscaling.targetStaticTargetsPerPod is set without allocator.enabled, but without the allocator every pod scrapes every static target, so the static targets per pod do not fall as pods are added; scale on targetBusy, or enable the allocator, which splits the static targets over the pods" -}}
{{- end -}}
{{- $own := or $scaling.targetCPUUtilizationPercentage $scaling.targetMemoryUtilizationPercentage $busy $perPod -}}
{{- if eq $type "hpa" -}}
{{- if and $busy (not $scaling.busyMetric) -}}
{{- fail "autoscaling.targetBusy is set, but autoscaling.busyMetric, the name the metrics adapter serves the metric under, is empty" -}}
{{- end -}}
{{- if and $perPod (not $scaling.staticTargetsMetric) -}}
{{- fail "autoscaling.targetStaticTargetsPerPod is set, but autoscaling.staticTargetsMetric, the name the metrics adapter serves the metric under, is empty" -}}
{{- end -}}
{{- if $scaling.keda.triggers -}}
{{- fail "autoscaling.keda.triggers is set, but autoscaling.type is hpa, which has no triggers: set autoscaling.type to keda, or give the HorizontalPodAutoscaler its metrics in autoscaling.metrics" -}}
{{- end -}}
{{- if not (or $own $scaling.metrics) -}}
{{- fail "autoscaling.enabled needs something to scale on: targetCPUUtilizationPercentage, targetMemoryUtilizationPercentage, targetBusy, targetStaticTargetsPerPod or metrics" -}}
{{- end -}}
{{- else -}}
{{- if $scaling.metrics -}}
{{- fail "autoscaling.metrics is set, but autoscaling.type is keda, and a ScaledObject takes no HorizontalPodAutoscaler metrics: write them as KEDA triggers in autoscaling.keda.triggers" -}}
{{- end -}}
{{- if and (or $busy $perPod) (not $scaling.keda.prometheusAddress) -}}
{{- fail "autoscaling.targetBusy and autoscaling.targetStaticTargetsPerPod with autoscaling.type keda need autoscaling.keda.prometheusAddress, the URL of the Prometheus that KEDA queries, such as http://prometheus-operated.monitoring.svc:9090" -}}
{{- end -}}
{{- if and $busy (not (regexMatch "^([0-9]+(ms|[smhdwy]))+$" (toString $scaling.keda.rateWindow))) -}}
{{- fail (printf "autoscaling.keda.rateWindow %q must be a Prometheus duration such as 2m" (toString $scaling.keda.rateWindow)) -}}
{{- end -}}
{{- range $key := list "serverAddress" "query" "threshold" -}}
{{- if hasKey ($scaling.keda.prometheusMetadata | default dict) $key -}}
{{- fail (printf "autoscaling.keda.prometheusMetadata sets %s, which the chart sets on its triggers itself, from keda.prometheusAddress, targetBusy and targetStaticTargetsPerPod; write a trigger of your own in autoscaling.keda.triggers" $key) -}}
{{- end -}}
{{- end -}}
{{- if not (or $own $scaling.keda.triggers) -}}
{{- fail "autoscaling.enabled needs something to scale on: targetCPUUtilizationPercentage, targetMemoryUtilizationPercentage, targetBusy, targetStaticTargetsPerPod or keda.triggers" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* A regular expression for the names of the Deployment's pods: its name,
       the ReplicaSet's hash of up to 10 characters and 5 more, so the pods
       of a release whose name goes on after this one's are not taken. The
       pod's name is cut to 63 characters, which cuts into a Deployment's name of more
       than 46; what is left of one is matched as a prefix. */ -}}
{{- define "prometheus-universal-exporter.podNamePattern" -}}
{{- $name := include "prometheus-universal-exporter.fullname" . -}}
{{- if le (len $name) 46 -}}
{{- $name }}-[a-z0-9]+-[a-z0-9]{5}
{{- else -}}
{{- $name | trunc 46 }}.*
{{- end -}}
{{- end }}
{{- /* A prometheus trigger of a ScaledObject, from (list keda name query
       threshold). ignoreNullValues is KEDA's reading of no answer as 0,
       which would scale the exporter down to its minimum whenever
       Prometheus or a monitor stops working; with false KEDA reports an
       error, and the replica count stays. */ -}}
{{- define "prometheus-universal-exporter.kedaPrometheusTrigger" -}}
{{- $keda := index . 0 -}}
{{- $metadata := dict "ignoreNullValues" "false" -}}
{{- range $key, $value := $keda.prometheusMetadata -}}
{{- $_ := set $metadata $key (include "prometheus-universal-exporter.text" $value) -}}
{{- end -}}
{{- $_ := set $metadata "serverAddress" $keda.prometheusAddress -}}
{{- $_ := set $metadata "query" (index . 2) -}}
{{- $_ := set $metadata "threshold" (index . 3) -}}
{{- $trigger := dict "type" "prometheus" "name" (index . 1) "metadata" $metadata -}}
{{- with $keda.prometheusAuthenticationRef -}}
{{- $_ := set $trigger "authenticationRef" . -}}
{{- end -}}
{{- toYaml (list $trigger) -}}
{{- end }}
{{- /* A disruption budget's count, from (list name value): a string, which
       is how a percentage is written, as it is, and a number as the whole
       number it is. The string is rendered bare, so a string of digits
       becomes the number, and one with a zero first YAML's octal number,
       010 as eight; one past 2147483647, and a percentage past 100%, which
       Kubernetes refuses on a budget, would fail only when applied. So the
       string is held to the values schema's pattern, which spells the range
       out digit by digit. */ -}}
{{- define "prometheus-universal-exporter.budgetCount" -}}
{{- if kindIs "string" (index . 1) -}}
{{- if not (regexMatch "^(0|[1-9][0-9]{0,8}|1[0-9]{9}|20[0-9]{8}|21[0-3][0-9]{7}|214[0-6][0-9]{6}|2147[0-3][0-9]{5}|21474[0-7][0-9]{4}|214748[0-2][0-9]{3}|2147483[0-5][0-9]{2}|21474836[0-3][0-9]|214748364[0-7]|(0|[1-9][0-9]?|100)%)$" (index . 1)) -}}
{{- fail (printf "%s %q must be a whole number from 0 to 2147483647, or a percentage from 0%% to 100%%, written with no zero before another digit" (index . 0) (index . 1)) -}}
{{- end -}}
{{- index . 1 -}}
{{- else -}}
{{- include "prometheus-universal-exporter.wholeNumber" (list (index . 0) (index . 1) 0 2147483647) -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.servicePort" -}}
{{- include "prometheus-universal-exporter.wholeNumber" (list "service.port" .Values.service.port 1 65535) -}}
{{- end }}
{{- /* The exporter's Service as Prometheus reaches it from any namespace. A
       port set to null prints as it did, <nil>; the Service is then
       Kubernetes' to refuse. */ -}}
{{- define "prometheus-universal-exporter.serviceAddress" -}}
{{- printf "%s.%s.svc:%s" (include "prometheus-universal-exporter.fullname" .) (include "prometheus-universal-exporter.namespace" .) (include "prometheus-universal-exporter.servicePort" . | default "<nil>") -}}
{{- end }}
{{- /* Probe monitors send Prometheus to the exporter's Service, whatever
       their type, and so do the Probes, whose prober is the Service, so they
       need it. */ -}}
{{- define "prometheus-universal-exporter.requireServiceForProbes" -}}
{{- range .Values.monitors }}
{{- if and .enabled (not $.Values.service.enabled) }}
{{- fail (printf "monitors entry %q probes through the exporter's Service, which service.enabled=false leaves out; enable the Service" (toString (.name | default "unnamed"))) }}
{{- end }}
{{- end }}
{{- range .Values.probes }}
{{- if not $.Values.service.enabled }}
{{- fail (printf "probes entry %q probes through the exporter's Service, its prober, which service.enabled=false leaves out; enable the Service" (toString (.name | default "unnamed"))) }}
{{- end }}
{{- end }}
{{- end }}
{{- /* The exporter's /probe sends requests on its caller's behalf, to any
       target allowed_targets and denied_targets let through, and answers with
       what the collectors read. Reachable from outside the cluster with no
       credential, it is an open proxy into wherever the pod can reach. The
       chart sees the exporter authenticate its callers only through webAuth;
       a web.basic_auth written into the configuration, or authentication at
       an ingress controller, it cannot see, so the operator says so with
       exposure.allowWithoutWebAuth. Takes (list $root setting), setting the
       value that exposes the exporter, for the message. */ -}}
{{- define "prometheus-universal-exporter.requireAuthForExposure" -}}
{{- $root := index . 0 -}}
{{- $setting := index . 1 -}}
{{- $webAuth := and $root.Values.webAuth $root.Values.webAuth.enabled -}}
{{- $allowed := and $root.Values.exposure $root.Values.exposure.allowWithoutWebAuth -}}
{{- if not (or $webAuth $allowed) }}
{{- fail (printf "%s exposes the exporter outside the cluster, and webAuth is not enabled: /probe sends requests on its caller's behalf, so without authentication anyone who reaches it has an open proxy to every target allowed_targets and denied_targets let through, and reads what the collectors read. Enable webAuth and point the configuration's web.basic_auth at its files, or, when callers are authenticated elsewhere, at the ingress controller or by web.basic_auth written into the configuration, set exposure.allowWithoutWebAuth=true" $setting) }}
{{- end }}
{{- /* webAuth only mounts the Secret: the exporter authenticates with it
       when the configuration's web.basic_auth reads its files, and a
       configuration that never does serves /probe to anyone. When the chart
       renders the configuration it can see that, in config.yaml, the one
       file web: is read from; an external ConfigMap it cannot see, nor a
       config.yaml that is not YAML, which the exporter refuses itself. */ -}}
{{- if and $webAuth (not $allowed) $root.Values.config.enabled }}
{{- $config := fromYaml (toString (index ($root.Values.config.data | default dict) "config.yaml" | default "")) -}}
{{- if not (hasKey $config "Error") }}
{{- $dir := clean $root.Values.webAuth.mountPath -}}
{{- $want := printf "%s/password" $dir -}}
{{- $web := get $config "web" -}}
{{- $basic := ternary (get (ternary $web dict (kindIs "map" $web)) "basic_auth") dict (kindIs "map" $web) -}}
{{- $basic = ternary $basic dict (kindIs "map" $basic) -}}
{{- $file := toString (get $basic "password_file" | default "") -}}
{{- if not (and (eq (toString (get $basic "enabled")) "true") $file (eq (clean $file) $want)) }}
{{- fail (printf "%s exposes the exporter outside the cluster, and webAuth is enabled, but config.data.\"config.yaml\" does not authenticate with its files: webAuth only mounts the Secret, and without web.basic_auth enabled and its password_file at %s the exporter serves /probe to anyone who reaches it, an open proxy to every target allowed_targets and denied_targets let through. Write web.basic_auth with enabled: true, username_file: %s/username and password_file: %s, or, when callers are authenticated elsewhere, set exposure.allowWithoutWebAuth=true" $setting $want $dir $want) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- /* Whether the chart renders the self-metrics monitor: with
       selfMetrics.enabled, when the chart renders another monitor, which
       says the Prometheus Operator's resources exist, or the cluster
       serves that monitor's kind. */ -}}
{{- define "prometheus-universal-exporter.selfMonitor" -}}
{{- if .Values.selfMetrics.enabled }}
{{- $kind := ternary "PodMonitor" "ServiceMonitor" (eq (.Values.selfMetrics.type | default "service") "pod") }}
{{- $other := false }}
{{- range .Values.monitors }}{{- if .enabled }}{{- $other = true }}{{- end }}{{- end }}
{{- if include "prometheus-universal-exporter.staticTargetsMonitor" . }}{{- $other = true }}{{- end }}
{{- if include "prometheus-universal-exporter.scrapeConfigs" . }}{{- $other = true }}{{- end }}
{{- if include "prometheus-universal-exporter.allocatorServiceMonitor" . }}{{- $other = true }}{{- end }}
{{- if .Values.probes }}{{- $other = true }}{{- end }}
{{- if or $other (.Capabilities.APIVersions.Has (printf "monitoring.coreos.com/v1/%s" $kind)) }}{{ $kind }}{{- end }}
{{- end }}
{{- end }}
{{- define "prometheus-universal-exporter.labels" -}}
helm.sh/chart: "{{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}"
app.kubernetes.io/name: {{ include "prometheus-universal-exporter.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
{{- end }}
{{- define "prometheus-universal-exporter.metadataLabels" -}}
{{- $root := index . 0 -}}
{{- $labels := dict -}}
{{- range $key, $value := $root.Values.defaultLabels }}{{- $_ := set $labels $key $value -}}{{- end -}}
{{- if gt (len .) 1 }}{{- range $key, $value := index . 1 }}{{- $_ := set $labels $key $value -}}{{- end -}}{{- end -}}
{{- range $key, $value := (include "prometheus-universal-exporter.labels" $root | fromYaml) }}{{- $_ := set $labels $key $value -}}{{- end -}}
{{- toYaml $labels -}}
{{- end }}
{{- define "prometheus-universal-exporter.metadataAnnotations" -}}
{{- $root := index . 0 -}}
{{- $annotations := dict -}}
{{- range $key, $value := $root.Values.defaultAnnotations }}{{- $_ := set $annotations $key $value -}}{{- end -}}
{{- if gt (len .) 1 }}{{- range $key, $value := index . 1 }}{{- $_ := set $annotations $key $value -}}{{- end -}}{{- end -}}
{{- toYaml $annotations -}}
{{- end }}
{{- define "prometheus-universal-exporter.listenAddress" -}}
{{- $address := default ":8080" .Values.server.listenAddress -}}
{{- /* Go's net.Listen wants host:port. A bare port such as "9115" renders
       perfectly well here and then makes the container exit at once with
       "listen tcp: address 9115: missing port in address", so it is rejected
       while the chart is still being rendered. The host may be empty, a name or
       IPv4 address, or a bracketed IPv6 address. */ -}}
{{- if not (regexMatch "^([^:]*|\\[[0-9A-Fa-f:.]+\\]):[0-9]+$" $address) -}}
{{- fail (printf "server.listenAddress %q must be host:port with the port after a colon, for example \":8080\", \"0.0.0.0:8080\" or \"[::]:8080\"" $address) -}}
{{- end -}}
{{- /* A loopback host renders and starts, and then nothing outside the pod
       reaches the exporter: the kubelet's probes fail, the pod restarts for
       ever, and the Service has no endpoint to send Prometheus to. */ -}}
{{- $host := $address | splitList ":" | initial | join ":" | lower -}}
{{- if regexMatch "^(127\\.[0-9]+\\.[0-9]+\\.[0-9]+|localhost|\\[::1\\])$" $host -}}
{{- fail (printf "server.listenAddress %q listens on a loopback address, which neither the kubelet's probes nor the Service reach; leave the host empty, as in \":8080\", or use \"0.0.0.0:8080\" or \"[::]:8080\"" $address) -}}
{{- end -}}
{{- $port := $address | splitList ":" | last | int -}}
{{- if or (lt $port 1) (gt $port 65535) -}}
{{- fail (printf "server.listenAddress %q must end in a TCP port between 1 and 65535" $address) -}}
{{- end -}}
{{- $address -}}
{{- end }}
{{- define "prometheus-universal-exporter.containerPort" -}}
{{- /* listenAddress has already validated the shape and the range. */ -}}
{{- include "prometheus-universal-exporter.listenAddress" . | splitList ":" | last | int -}}
{{- end }}
{{- define "prometheus-universal-exporter.configWatchInterval" -}}
{{- /* Empty leaves the flag out, and the files unwatched, as 0 does. Anything
       the exporter would refuse at its start fails rendering here instead. */ -}}
{{- $interval := include "prometheus-universal-exporter.optionalDuration" .Values.server.configWatchInterval -}}
{{- if and $interval (or (not (regexMatch "^(0|([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+)$" $interval)) (gt (include "prometheus-universal-exporter.goDurationMilliseconds" $interval | float64) 86400000.0)) -}}
{{- fail (printf "server.configWatchInterval %q must be a Go duration from 0 to 24h, for example \"60s\" or \"1m30s\"; 0 does not watch the files" $interval) -}}
{{- end -}}
{{- $interval -}}
{{- end }}
{{- define "prometheus-universal-exporter.logLevel" -}}
{{- $level := default "info" .Values.server.logLevel -}}
{{- if not (has $level (list "debug" "info" "warn" "error")) -}}
{{- fail (printf "server.logLevel %q must be debug, info, warn or error" $level) -}}
{{- end -}}
{{- $level -}}
{{- end }}
{{- define "prometheus-universal-exporter.debug" -}}
{{- /* Empty and off leave the flag out: debugging is off by default. Off
       that is not quoted is false to YAML, which is left out as empty is. */ -}}
{{- $level := .Values.server.debug | default "" | toString -}}
{{- if not (has $level (list "" "off" "edit" "full" "dangerous")) -}}
{{- fail (printf "server.debug %q must be off, edit, full or dangerous" $level) -}}
{{- end -}}
{{- if has $level (list "edit" "full" "dangerous") -}}
{{- $level -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.gzipLevel" -}}
{{- /* Empty or null leaves the flag out, and the exporter's default, 1,
       applies; 0, which answers uncompressed, is rendered like the levels
       1 to 9. Anything else would stop the exporter at startup, so it fails
       rendering here instead. */ -}}
{{- $value := .Values.server.gzipLevel -}}
{{- if not (or (kindIs "invalid" $value) (eq (toString $value) "")) -}}
{{- $text := include "prometheus-universal-exporter.text" $value -}}
{{- if not (regexMatch "^[0-9]$" $text) -}}
{{- fail (printf "server.gzipLevel %q must be a whole number from 0, which answers uncompressed, to 9, or empty to keep the exporter's default, 1" $text) -}}
{{- end -}}
{{- $text -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.allocatorCapacity" -}}
{{- /* Empty or null leaves the flag out, and the exporter's default, 1,
       applies. The exporter takes the flag only in allocator mode, and
       refuses a capacity outside 0.1 to 100 or of more than three
       decimals, so either fails rendering here instead. */ -}}
{{- $value := .Values.server.allocatorCapacity -}}
{{- if not (or (kindIs "invalid" $value) (eq (toString $value) "")) -}}
{{- if not (and .Values.allocator .Values.allocator.enabled) -}}
{{- fail "server.allocatorCapacity is set without allocator.enabled; the capacity is a share of the allocator's targets, which only an exporter of the allocator has" -}}
{{- end -}}
{{- $text := include "prometheus-universal-exporter.text" $value -}}
{{- if or (not (regexMatch "^(0|[1-9][0-9]{0,2})(\\.[0-9]{1,3})?$" $text)) (lt (float64 $text) 0.1) (gt (float64 $text) 100.0) -}}
{{- fail (printf "server.allocatorCapacity %s must be a number from 0.1 to 100 with at most three decimals, such as 2 or 0.5, or empty to keep the exporter's default, 1" $text) -}}
{{- end -}}
{{- $text -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.allocatorBalanceFactor" -}}
{{- /* Empty or null leaves the flag out, and the allocator's default,
       1.25, applies. The allocator refuses a factor outside 1 to 10 or of
       more than three decimals, so either fails rendering here instead. */ -}}
{{- $value := .Values.allocator.balanceFactor -}}
{{- if not (or (kindIs "invalid" $value) (eq (toString $value) "")) -}}
{{- $text := include "prometheus-universal-exporter.text" $value -}}
{{- if or (not (regexMatch "^[1-9][0-9]?(\\.[0-9]{1,3})?$" $text)) (lt (float64 $text) 1.0) (gt (float64 $text) 10.0) -}}
{{- fail (printf "allocator.balanceFactor %s must be a number from 1 to 10 with at most three decimals, such as 1.5, or empty to keep the allocator's default, 1.25" $text) -}}
{{- end -}}
{{- $text -}}
{{- end -}}
{{- end }}
{{- /* --web.allowed-hosts: server.allowedHosts and, with ingress.enabled,
       the names of ingress.hosts, which a browser reaches the exporter by
       through the ingress, each once, in order; empty for none. Without Basic
       Auth the exporter refuses a public name it does not list (DNS
       rebinding), and a name the ingress routes to it cannot be rebound. */ -}}
{{- define "prometheus-universal-exporter.allowedHosts" -}}
{{- $hosts := list -}}
{{- range (.Values.server.allowedHosts | default list) -}}
{{- $hosts = append $hosts (toString .) -}}
{{- end -}}
{{- if .Values.ingress.enabled -}}
{{- range .Values.ingress.hosts -}}
{{- with .host -}}
{{- $hosts = append $hosts (toString .) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $hosts | uniq | join "," -}}
{{- end }}
{{- define "prometheus-universal-exporter.statusRefresh" -}}
{{- /* Empty leaves the flag out, and the exporter's default, off, applies.
       Whole hours, minutes and seconds, so the chart can hold it to the
       exporter's bounds, 30s to 24h: anything else would stop the exporter
       at startup, so it fails rendering here instead. */ -}}
{{- $refresh := .Values.server.statusRefresh | default "" | toString -}}
{{- /* Off that is not quoted is false to YAML. */ -}}
{{- if and (kindIs "bool" .Values.server.statusRefresh) (not .Values.server.statusRefresh) -}}
{{- $refresh = "off" -}}
{{- end -}}
{{- if and $refresh (ne $refresh "off") -}}
{{- $seconds := 0 -}}
{{- if regexMatch "^([0-9]+h)?([0-9]+m)?([0-9]+s)?$" $refresh -}}
{{- $seconds = include "prometheus-universal-exporter.durationSeconds" $refresh | atoi -}}
{{- end -}}
{{- if or (lt $seconds 30) (gt $seconds 86400) -}}
{{- fail (printf "server.statusRefresh %q must be off or whole hours, minutes and seconds from 30s to 24h, for example \"30s\" or \"5m\"" $refresh) -}}
{{- end -}}
{{- end -}}
{{- $refresh -}}
{{- end }}
{{- define "prometheus-universal-exporter.probeTimeoutOffset" -}}
{{- /* Empty leaves the flag out: the exporter's default applies, and an image
       from before the flag existed still starts. */ -}}
{{- $offset := include "prometheus-universal-exporter.optionalDuration" .Values.server.probeTimeoutOffset -}}
{{- if $offset -}}
{{- if not (regexMatch "^(0|([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+)$" $offset) -}}
{{- fail (printf "server.probeTimeoutOffset %q must be a Go duration of zero or more, for example \"500ms\" or \"1s\"" $offset) -}}
{{- end -}}
{{- $offset -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.probeDefaultTimeout" -}}
{{- /* Empty leaves the flag out, as for probeTimeoutOffset. */ -}}
{{- $timeout := include "prometheus-universal-exporter.optionalDuration" .Values.server.probeDefaultTimeout -}}
{{- if $timeout -}}
{{- if not (regexMatch "^(0|([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+)$" $timeout) -}}
{{- fail (printf "server.probeDefaultTimeout %q must be a Go duration of zero or more, for example \"30s\" or \"1m\"; 0 leaves a probe without a deadline unbounded" $timeout) -}}
{{- end -}}
{{- /* The exporter refuses at startup a default longer than the longest
       timeout a probe is given: server.probeMaxTimeout, or its own 5m. */ -}}
{{- $max := include "prometheus-universal-exporter.probeMaxTimeout" . -}}
{{- $maxName := printf "server.probeMaxTimeout %s" $max -}}
{{- if not $max -}}
{{- $max = "5m" -}}
{{- $maxName = "5m, the exporter's default when server.probeMaxTimeout is left out" -}}
{{- end -}}
{{- if gt (include "prometheus-universal-exporter.goDurationMilliseconds" $timeout | float64) (include "prometheus-universal-exporter.goDurationMilliseconds" $max | float64) -}}
{{- fail (printf "server.probeDefaultTimeout %s is longer than %s; the exporter refuses at startup a default longer than the longest a probe may take, so lower probeDefaultTimeout or raise server.probeMaxTimeout" $timeout $maxName) -}}
{{- end -}}
{{- $timeout -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.probeMaxTimeout" -}}
{{- /* Empty leaves the flag out, as for probeTimeoutOffset. */ -}}
{{- $timeout := .Values.server.probeMaxTimeout | default "" | toString -}}
{{- if $timeout -}}
{{- if or (not (regexMatch "^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$" $timeout)) (regexMatch "^(0+(\\.0+)?(ns|us|ms|s|m|h))+$" $timeout) -}}
{{- fail (printf "server.probeMaxTimeout %q must be a positive Go duration, for example \"5m\" or \"15m\"" $timeout) -}}
{{- end -}}
{{- $timeout -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.countFlag" -}}
{{- /* A count flag's value, from (list name value), or (list name value
       zero) where 0 means something other than no limit, zero saying what:
       empty or null leaves the flag out; otherwise a whole number from 0 to
       2147483647, as a number or as a string of digits with no zero before
       another digit: the exporter's flag reads 010 as eight and refuses 08,
       so the chart takes neither. The pattern is the values schema's, and
       spells the range out digit by digit, since it has to hold for a string
       of any length. */ -}}
{{- $name := index . 0 -}}
{{- $value := index . 1 -}}
{{- $zero := "0 for no limit" -}}
{{- if gt (len .) 2 -}}{{- $zero = index . 2 -}}{{- end -}}
{{- if not (or (kindIs "invalid" $value) (eq (toString $value) "")) -}}
{{- $text := include "prometheus-universal-exporter.text" $value -}}
{{- if not (regexMatch "^(0|[1-9][0-9]{0,8}|1[0-9]{9}|20[0-9]{8}|21[0-3][0-9]{7}|214[0-6][0-9]{6}|2147[0-3][0-9]{5}|21474[0-7][0-9]{4}|214748[0-2][0-9]{3}|2147483[0-5][0-9]{2}|21474836[0-3][0-9]|214748364[0-7])$" $text) -}}
{{- fail (printf "%s %q must be a whole number from 0 to 2147483647, %s, or empty to keep the exporter's default" $name $text $zero) -}}
{{- end -}}
{{- $text -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.pythonIdleTimeout" -}}
{{- /* Empty leaves the flag out, as for probeTimeoutOffset. Only whole hours,
       minutes and seconds, so the chart can hold it to the exporter's least,
       1s, which would otherwise stop the exporter at startup. */ -}}
{{- $timeout := .Values.server.pythonIdleTimeout | default "" | toString -}}
{{- if $timeout -}}
{{- if or (not (regexMatch "^([0-9]+h)?([0-9]+m)?([0-9]+s)?$" $timeout)) (eq (include "prometheus-universal-exporter.durationSeconds" $timeout) "0") -}}
{{- fail (printf "server.pythonIdleTimeout %q must be whole hours, minutes and seconds of at least 1s, for example \"2m\" or \"10m\"; set server.pythonMaxIdleWorkers to 0 to keep no worker idle" $timeout) -}}
{{- end -}}
{{- $timeout -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.shutdownTimeout" -}}
{{- /* Empty leaves the flag out, as for probeTimeoutOffset. Only whole hours,
       minutes and seconds, so the chart can work out the grace period. */ -}}
{{- $timeout := .Values.server.shutdownTimeout | default "" | toString -}}
{{- if $timeout -}}
{{- if not (regexMatch "^([0-9]+h)?([0-9]+m)?([0-9]+s)?$" $timeout) -}}
{{- fail (printf "server.shutdownTimeout %q must be whole hours, minutes and seconds, for example \"30s\" or \"1m30s\"" $timeout) -}}
{{- end -}}
{{- if eq (include "prometheus-universal-exporter.durationSeconds" $timeout) "0" -}}
{{- fail (printf "server.shutdownTimeout %q must be positive" $timeout) -}}
{{- end -}}
{{- $timeout -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.shutdownDelay" -}}
{{- /* 0s is rendered and turns the delay off. Only whole hours, minutes and
       seconds, so the chart can work out the grace period.
       Empty is 5s, by when a terminating pod has left its Service. With the
       allocator, Prometheus reaches a stopping pod by its address for longer,
       so empty is then what the longer of these needs, at most a minute:
       - The probe jobs' ScrapeConfigs: Prometheus probes the pod that an
         answer of the allocator named until it asks again, a refreshInterval
         later, and takes up to 10 seconds to act on the new answer.
       - The static targets' PodMonitor: the replicas that take the pod's
         targets over scrape them within 10 seconds and some for the scrape,
         and Prometheus reads those results within the monitor's interval.
       A setting left out is Prometheus's own 1m. */ -}}
{{- $delay := .Values.server.shutdownDelay | default "" | toString -}}
{{- if $delay -}}
{{- if not (regexMatch "^([0-9]+h)?([0-9]+m)?([0-9]+s)?$" $delay) -}}
{{- fail (printf "server.shutdownDelay %q must be whole hours, minutes and seconds, for example \"5s\" or \"0s\"" $delay) -}}
{{- end -}}
{{- $delay -}}
{{- else -}}
{{- $seconds := 5 -}}
{{- if include "prometheus-universal-exporter.scrapeConfigs" . -}}
{{- $seconds = max $seconds (add 10 (include "prometheus-universal-exporter.wholeSecondsUp" (.Values.allocator.scrapeConfig.refreshInterval | default "1m"))) -}}
{{- end -}}
{{- if and (include "prometheus-universal-exporter.allocatorStaticTargets" .) (include "prometheus-universal-exporter.staticTargetsMonitor" .) (eq (include "prometheus-universal-exporter.staticTargetsMonitorType" .) "pod") -}}
{{- $seconds = max $seconds (add 15 (include "prometheus-universal-exporter.wholeSecondsUp" (.Values.staticTargets.monitor.interval | default "1m"))) -}}
{{- end -}}
{{- printf "%ds" (min 60 $seconds) -}}
{{- end -}}
{{- end }}
{{- /* A Prometheus duration in seconds, a part of one counted as one. */ -}}
{{- define "prometheus-universal-exporter.wholeSecondsUp" -}}
{{- div (add 999 (include "prometheus-universal-exporter.durationMilliseconds" . | int64)) 1000 -}}
{{- end }}
{{- define "prometheus-universal-exporter.durationMilliseconds" -}}
{{- /* A duration of whole numbers in milliseconds: Go's h, m and s, and the
       ms, d, w and y a Prometheus duration adds, a year being 365 days as
       Prometheus counts it. */ -}}
{{- $seconds := dict "y" 31536000 "w" 604800 "d" 86400 "h" 3600 "m" 60 "s" 1 -}}
{{- $milliseconds := 0 -}}
{{- range $part := regexFindAll "[0-9]+(ms|[ywdhms])" (toString .) -1 -}}
{{- $unit := regexFind "[a-z]+$" $part -}}
{{- $n := trimSuffix $unit $part | atoi -}}
{{- if eq $unit "ms" -}}{{- $milliseconds = add $milliseconds $n -}}
{{- else -}}{{- $milliseconds = add $milliseconds (mul $n (get $seconds $unit) 1000) -}}{{- end -}}
{{- end -}}
{{- $milliseconds -}}
{{- end }}
{{- define "prometheus-universal-exporter.durationSeconds" -}}
{{- div (include "prometheus-universal-exporter.durationMilliseconds" . | int64) 1000 -}}
{{- end }}
{{- define "prometheus-universal-exporter.validateScrapeTiming" -}}
{{- /* Prometheus refuses a scrape whose timeout is longer than its interval,
       so the Prometheus Operator leaves such a monitor out of the
       configuration and its targets are never scraped, with nothing said
       where the values were written. From (list name interval
       scrapeTimeout); one left unset, or 0, takes Prometheus's own default,
       which the chart does not know, and is not compared. */ -}}
{{- $interval := index . 1 | default "" | toString -}}
{{- $timeout := index . 2 | default "" | toString -}}
{{- $every := include "prometheus-universal-exporter.durationMilliseconds" $interval | int64 -}}
{{- $limit := include "prometheus-universal-exporter.durationMilliseconds" $timeout | int64 -}}
{{- if and (gt $every 0) (gt $limit $every) -}}
{{- fail (printf "%s has scrapeTimeout %s, longer than its interval %s; Prometheus refuses a scrape timeout longer than the scrape interval, so lower scrapeTimeout or raise interval" (index . 0) $timeout $interval) -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.terminationGracePeriodSeconds" -}}
{{- /* A stopping pod needs the shutdown delay, the shutdown timeout, then
       time for the last OTLP export and exit. Kubernetes kills it after 30
       seconds unless told otherwise, which would cut them short. */ -}}
{{- $delay := include "prometheus-universal-exporter.shutdownDelay" . | default "0s" -}}
{{- $shutdown := include "prometheus-universal-exporter.shutdownTimeout" . | default "15s" -}}
{{- /* A preStop hook runs before the exporter is told to stop, within
       the same grace period: its sleep counts first. */ -}}
{{- $sleep := include "prometheus-universal-exporter.preStopSeconds" (list "preStop" .Values.preStop) | int64 -}}
{{- $needed := add $sleep (include "prometheus-universal-exporter.durationSeconds" $delay | atoi) (include "prometheus-universal-exporter.durationSeconds" $shutdown | atoi) 10 -}}
{{- $explicit := .Values.terminationGracePeriodSeconds -}}
{{- if not (kindIs "invalid" $explicit) -}}
{{- $seconds := include "prometheus-universal-exporter.wholeNumber" (list "terminationGracePeriodSeconds" $explicit 0 2147483647) | int64 -}}
{{- if lt $seconds (int64 $needed) -}}
{{- fail (printf "terminationGracePeriodSeconds %d is shorter than the %d seconds a stopping pod needs: preStop's sleep (%ds), server.shutdownDelay (%s), server.shutdownTimeout (%s) and 10 seconds for the last OTLP export and exit; raise it or lower one of them" $seconds $needed $sleep $delay $shutdown) -}}
{{- end -}}
{{- $seconds -}}
{{- else if gt (int $needed) 30 -}}
{{- $needed -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.pythonPath" -}}
{{- default "/usr/local/bin/python3" .Values.server.pythonPath -}}
{{- end }}
{{- define "prometheus-universal-exporter.staticTargetsFile" -}}
{{- default "static-targets.yaml" .Values.staticTargets.fileName -}}
{{- end }}
{{- /* The static target document is a ConfigMap of its own, mounted in a
       directory of its own: in the configuration directory a collector_files
       pattern such as *.yaml would match it, and the exporter would read it
       as a collector file and refuse to start. validateMounts names this
       directory too. */ -}}
{{- define "prometheus-universal-exporter.staticTargetsDir" -}}
/etc/prometheus-universal-exporter-static-targets
{{- end }}
{{- define "prometheus-universal-exporter.staticTargetsName" -}}
{{- printf "%s-static-targets" (include "prometheus-universal-exporter.fullname" .) -}}
{{- end }}
{{- /* A key of config.data is a file of the configuration ConfigMap, which
       Kubernetes refuses unless the key is one: letters, digits, -, _ and
       ., at most 253 characters, not . or .. — so a key such as
       collectors/payments.yaml fails only when the release is applied. The
       values schema says the same; this stands where it is skipped. A
       ConfigMap volume is one flat directory, so there is no subdirectory to
       name. */ -}}
{{- define "prometheus-universal-exporter.validateConfigData" -}}
{{- range $key, $_ := .Values.config.data -}}
{{- if or (not (regexMatch "^[-._a-zA-Z0-9]+$" $key)) (gt (len $key) 253) (eq $key ".") (eq $key "..") -}}
{{- fail (printf "config.data key %q is not a ConfigMap key, which Kubernetes refuses: a key holds only letters, digits, -, _ and ., at most 253 characters, and is not . or ..; the configuration directory is flat, with no subdirectories, so name the file without a / (such as collectors-payments.yaml, listed under collector_files as it is), or mount a directory of collector files through extraVolumes and extraVolumeMounts and list them under collector_files by absolute path" $key) -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.staticTargetsPath" -}}
{{- $path := default "/static-targets" .Values.staticTargets.path -}}
{{- if eq $path .Values.selfMetrics.path -}}
{{- fail (printf "staticTargets.path %q is also selfMetrics.path; the two endpoints need paths of their own" $path) -}}
{{- end -}}
{{- /* The exporter serves the static targets' status page at the static
       targets path followed by /status, and refuses to start with the
       self-metrics there. */ -}}
{{- if eq (printf "%s/status" $path) .Values.selfMetrics.path -}}
{{- fail (printf "selfMetrics.path %q is where the exporter serves the static targets' status page, staticTargets.path %q followed by /status; the two endpoints need paths of their own" .Values.selfMetrics.path $path) -}}
{{- end -}}
{{- $path -}}
{{- end }}
{{- define "prometheus-universal-exporter.validateTargets" -}}
{{- if .Values.staticTargets.enabled -}}
{{- /* The file is the one key of the static target ConfigMap, so its name
       must be a ConfigMap key. That ConfigMap is the chart's whether or not
       config.enabled is, so the document is always required. */ -}}
{{- $fileName := include "prometheus-universal-exporter.staticTargetsFile" . -}}
{{- if or (not (regexMatch "^[-._a-zA-Z0-9]+$" $fileName)) (eq $fileName ".") (eq $fileName "..") -}}
{{- fail (printf "staticTargets.fileName %q must be a ConfigMap key: letters, digits, -, _ and ., with no /" $fileName) -}}
{{- end -}}
{{- $data := trim (.Values.staticTargets.data | default "") -}}
{{- if not $data -}}
{{- fail "staticTargets.enabled requires staticTargets.data to hold the static target document" -}}
{{- end -}}
{{- /* The monitor may read only some targets. A name the document does not
       have would make every scrape of the endpoint fail with 400, so
       rendering fails first. A target without a name is called
       <collector>_<index>, as the exporter calls it. */ -}}
{{- $wanted := .Values.staticTargets.monitor.targets | default list -}}
{{- if and .Values.staticTargets.monitor.enabled $wanted $data -}}
{{- $names := dict -}}
{{- range $index, $target := (get (fromYaml .Values.staticTargets.data) "targets" | default list) -}}
{{- if kindIs "map" $target -}}
{{- $_ := set $names (get $target "name" | default (printf "%v_%d" (get $target "collector") $index) | toString) true -}}
{{- end -}}
{{- end -}}
{{- range $wanted -}}
{{- if not (hasKey $names (toString .)) -}}
{{- fail (printf "staticTargets.monitor.targets names %q, but staticTargets.data has no target of that name; the endpoint would answer every scrape with 400" (toString .)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if .Values.config.enabled -}}
{{- $raw := index .Values.config.data "config.yaml" | default "" -}}
{{- if not (trim $raw) -}}
{{- fail "config.data must contain a config.yaml entry, which is the file the exporter reads. When supplying it with --set-file, quote the whole argument so the escaped dot reaches helm instead of being consumed by the shell." -}}
{{- end -}}
{{- $config := fromYaml $raw -}}
{{- $targets := fromYaml .Values.staticTargets.data -}}
{{- /* A target exported over OTLP needs OTLP export; the exporter refuses to
       start without it, so rendering fails first. */ -}}
{{- if not (dig "otlp" "enabled" false $config) -}}
{{- range (get $targets "targets" | default list) -}}
{{- if and (kindIs "map" .) (get . "export_via_otlp") -}}
{{- fail (printf "static target %v sets export_via_otlp, which needs otlp.enabled: true in config.data.config.yaml; the exporter refuses to start without it" (get . "name" | default "(unnamed)")) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* Every probe monitor names a collector, and, when the chart holds the
       configuration, one it defines: a probe of none is answered 400 on
       every scrape. The collectors are those of config.yaml and of the
       collector files among config.data's keys; when config.yaml also lists
       collector files by absolute path, which may lie outside the
       ConfigMap, a name not found here is left to the exporter. */ -}}
{{- define "prometheus-universal-exporter.validateMonitors" -}}
{{- $names := dict -}}
{{- $complete := false -}}
{{- if .Values.config.enabled -}}
{{- $complete = true -}}
{{- range $key, $raw := .Values.config.data -}}
{{- $doc := fromYaml (toString $raw) -}}
{{- if kindIs "map" $doc -}}
{{- range (get $doc "collectors" | default list) -}}
{{- if kindIs "map" . }}{{- $_ := set $names (toString (get . "name")) true }}{{- end -}}
{{- end -}}
{{- if eq $key "config.yaml" -}}
{{- range (get $doc "collector_files" | default list) -}}
{{- if hasPrefix "/" (toString .) }}{{- $complete = false }}{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* A monitor is named <fullname>-<name>, so two entries of one name, or
       one named after a monitor the chart renders itself, would render two
       objects of one name, and the second would replace the first. */ -}}
{{- $reserved := dict "self" "the self-metrics monitor" "static-targets" "the static targets monitor" -}}
{{- $seen := dict -}}
{{- range $index, $monitor := .Values.monitors -}}
{{- $name := toString ($monitor.name | default "") -}}
{{- if $name -}}
{{- if hasKey $reserved $name -}}
{{- fail (printf "monitors entry %q has the name of %s, <fullname>-%s, which the chart renders itself; choose another name" $name (get $reserved $name) $name) -}}
{{- end -}}
{{- if hasKey $seen $name -}}
{{- fail (printf "monitors entries #%v and #%d are both named %q; each entry renders <fullname>-<name>, so names must be unique" (get $seen $name) $index $name) -}}
{{- end -}}
{{- $_ := set $seen $name $index -}}
{{- end -}}
{{- end -}}
{{- range $index, $monitor := .Values.monitors -}}
{{- if $monitor.enabled -}}
{{- $label := $monitor.name | default (printf "#%d" $index) -}}
{{- /* The chart renders the collector parameter from .collector and the
       target parameter from each discovered target's address, so a params
       entry of either would render a second key of that name, and skip the
       collector check above. */ -}}
{{- range $key := list "collector" "target" -}}
{{- if hasKey ($monitor.params | default dict) $key -}}
{{- if eq $key "collector" -}}
{{- fail (printf "monitors entry %s sets params.collector; the chart renders the collector parameter itself, so set the entry's .collector instead" $label) -}}
{{- else -}}
{{- fail (printf "monitors entry %s sets params.target; the chart sets the target parameter from each discovered target's address, so select the targets with .targetSelector and name the collector with .collector instead" $label) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if not $monitor.collector -}}
{{- fail (printf "monitors entry %s names no collector; every probe it sends would be answered 400" $label) -}}
{{- end -}}
{{- if and $complete (not (hasKey $names $monitor.collector)) (not (contains "${" $monitor.collector)) -}}
{{- fail (printf "monitors entry %s names collector %q, which config.data does not define; every probe it sends would be answered 400" $label $monitor.collector) -}}
{{- end -}}
{{- include "prometheus-universal-exporter.validateScrapeTiming" (list (printf "monitors entry %s" $label) $monitor.interval $monitor.scrapeTimeout) -}}
{{- end -}}
{{- end -}}
{{- /* A probes entry renders a Probe named <fullname>-<name>, the kind
       of no other object of the chart, so its name is unique among the
       probes entries only. Its collector is checked as a monitor's is, and
       its params may not set collector or target, which the Probe renders
       itself: the collector from .collector, the target from each target
       through the Prometheus Operator's relabeling. The schema says all of
       this too; these checks hold when it is skipped. */ -}}
{{- $probeNames := dict -}}
{{- range $index, $probe := .Values.probes -}}
{{- if not (kindIs "map" $probe) -}}
{{- fail (printf "probes entry #%d is not a mapping; give it a name, a collector and its targets or ingress" $index) -}}
{{- end -}}
{{- $name := toString ($probe.name | default "") -}}
{{- if not (and (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $name) (le (len $name) 63)) -}}
{{- fail (printf "probes entry #%d has the name %q; the Probe is named <fullname>-<name>, so the name must be a DNS-1123 label: 1 to 63 lower-case letters, digits and hyphens, with no hyphen first or last" $index $name) -}}
{{- end -}}
{{- if hasKey $probeNames $name -}}
{{- fail (printf "probes entries #%v and #%d are both named %q; each entry renders the Probe <fullname>-<name>, so names must be unique" (get $probeNames $name) $index $name) -}}
{{- end -}}
{{- $_ := set $probeNames $name $index -}}
{{- if hasKey ($probe.params | default dict) "collector" -}}
{{- fail (printf "probes entry %q sets params.collector; the chart renders the collector parameter itself, so set the entry's .collector instead" $name) -}}
{{- end -}}
{{- if hasKey ($probe.params | default dict) "target" -}}
{{- fail (printf "probes entry %q sets params.target; the Prometheus Operator sets the target parameter from each target, so list the targets in .targets or select Ingresses with .ingress instead" $name) -}}
{{- end -}}
{{- if not $probe.collector -}}
{{- fail (printf "probes entry %q names no collector; every probe it sends would be answered 400" $name) -}}
{{- end -}}
{{- if and $complete (not (hasKey $names (toString $probe.collector))) (not (contains "${" (toString $probe.collector))) -}}
{{- fail (printf "probes entry %q names collector %q, which config.data does not define; every probe it sends would be answered 400" $name (toString $probe.collector)) -}}
{{- end -}}
{{- /* The Prometheus Operator takes the static targets over the Ingresses
       when a Probe has both, so the second would be ignored without a
       word; and a Probe with neither probes nothing. */ -}}
{{- if and $probe.targets $probe.ingress -}}
{{- fail (printf "probes entry %q has both targets and ingress; the Prometheus Operator would probe the targets and ignore the Ingresses, so give one of them, and a second entry for the other" $name) -}}
{{- end -}}
{{- if not (or $probe.targets $probe.ingress) -}}
{{- fail (printf "probes entry %q has neither targets nor ingress; list the URLs to probe in targets, or select Ingresses with ingress.selector" $name) -}}
{{- end -}}
{{- /* The Probe's Ingress targets have no labels field, so labels given
       for them would be dropped without a word: relabelings can add them. */ -}}
{{- if and $probe.targetLabels (not $probe.targets) -}}
{{- fail (printf "probes entry %q has targetLabels without targets; the Probe's ingress targets take no labels, so the Prometheus Operator would drop them: add the labels with relabelings (action: replace, targetLabel and replacement) instead" $name) -}}
{{- end -}}
{{- if and $probe.ingress (not (hasKey $probe.ingress "selector")) -}}
{{- fail (printf "probes entry %q has ingress without a selector; an empty selector would probe every Ingress, so give ingress.selector, {} to mean every one" $name) -}}
{{- end -}}
{{- include "prometheus-universal-exporter.validateScrapeTiming" (list (printf "probes entry %q" $name) $probe.interval $probe.scrapeTimeout) -}}
{{- end -}}
{{- /* A probe job of the allocator names a collector as a monitor does,
       and is checked the same way. */ -}}
{{- if and .Values.allocator .Values.allocator.enabled -}}
{{- range $job := .Values.allocator.probeJobs -}}
{{- $collector := (kindIs "map" $job) | ternary (get $job "collector") "" | default "" | toString -}}
{{- if and $complete $collector (not (hasKey $names $collector)) (not (contains "${" $collector)) -}}
{{- fail (printf "allocator.probeJobs entry %v names collector %q, which config.data does not define; every probe of it would be answered 400" (get $job "name") $collector) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* The chart's own monitors, while their values say to render them. */ -}}
{{- if .Values.selfMetrics.enabled -}}
{{- include "prometheus-universal-exporter.validateScrapeTiming" (list "selfMetrics" .Values.selfMetrics.interval .Values.selfMetrics.scrapeTimeout) -}}
{{- end -}}
{{- if include "prometheus-universal-exporter.staticTargetsMonitor" . -}}
{{- include "prometheus-universal-exporter.validateScrapeTiming" (list "staticTargets.monitor" .Values.staticTargets.monitor.interval .Values.staticTargets.monitor.scrapeTimeout) -}}
{{- end -}}
{{- end }}
{{- /* The credential a probe monitor's endpoint presents, from (list root
       monitor): the entry's own auth when it is enabled, else the webAuth
       Secret's while webAuth is enabled, else none. An enabled auth says
       which kind it is and which Secret holds it: without a type no
       credential would be rendered, or the exporter's own instead of the
       entry's, and without a Secret a selector naming none, so Prometheus
       would scrape with the wrong credential or with none and nothing would
       say why. */ -}}
{{- define "prometheus-universal-exporter.monitorAuth" -}}
{{- $root := index . 0 -}}
{{- $monitor := index . 1 -}}
{{- /* The values key the entry is in, for the messages: monitors, or
       probes, whose Probe takes the credential in the same fields. */ -}}
{{- $key := "monitors" -}}
{{- if gt (len .) 2 }}{{- $key = index . 2 -}}{{- end -}}
{{- $auth := $monitor.auth | default dict -}}
{{- if $auth.enabled -}}
{{- if not (has $auth.type (list "bearer" "basic")) -}}
{{- fail (printf "%s entry %q enables auth without a type; set its auth.type to bearer or basic" $key (toString $monitor.name)) -}}
{{- end -}}
{{- if not $auth.secretName -}}
{{- fail (printf "%s entry %q enables auth without a Secret; set its auth.secretName to the Secret holding the %s credential" $key (toString $monitor.name) $auth.type) -}}
{{- end -}}
{{- if eq $auth.type "bearer" -}}
authorization:
  type: Bearer
  credentials:
    name: {{ $auth.secretName | quote }}
    key: {{ $auth.secretKey | default "token" | quote }}
    optional: {{ $auth.optional | default false }}
{{- else -}}
basicAuth:
  username:
    name: {{ $auth.secretName | quote }}
    key: {{ $auth.usernameKey | default "username" | quote }}
    optional: {{ $auth.optional | default false }}
  password:
    name: {{ $auth.secretName | quote }}
    key: {{ $auth.passwordKey | default "password" | quote }}
    optional: {{ $auth.optional | default false }}
{{- end -}}
{{- else if and $root.Values.webAuth $root.Values.webAuth.enabled -}}
{{- /* The exporter's own Basic Auth protects /probe too, so a monitor
       without a credential of its own presents the exporter's, as the
       self-metrics monitor does; without it every scrape is a 401. */ -}}
basicAuth:
  username:
    name: {{ $root.Values.webAuth.secretName | quote }}
    key: {{ $root.Values.webAuth.usernameKey | quote }}
  password:
    name: {{ $root.Values.webAuth.secretName | quote }}
    key: {{ $root.Values.webAuth.passwordKey | quote }}
{{- end -}}
{{- end }}
{{- /* The port of a probe monitor's endpoint, from its monitors entry: http
       unless the entry names another. It is a port's name, which is what the
       Prometheus Operator's port field takes: of a Service port for type
       service, a DNS label of up to 63 characters, and of a container port
       for type pod, up to 15 with no two hyphens in a row. A number, 9115 or
       "9115", would be rendered as a name and looked for among the ports'
       names, so the monitor would find no target and nothing would say why;
       it is refused here, as the values schema refuses it, and so is any
       other text no port is named. A name needs a letter: Kubernetes lets a
       Service port be named in digits alone, which the chart does not take,
       since it cannot tell such a name from a number given by mistake. */ -}}
{{- define "prometheus-universal-exporter.monitorPort" -}}
{{- if or (not (hasKey . "port")) (kindIs "invalid" .port) -}}
http
{{- else -}}
{{- $text := include "prometheus-universal-exporter.text" .port -}}
{{- $name := toString .name -}}
{{- $pod := eq (toString .type) "pod" -}}
{{- if regexMatch "^[0-9]+$" $text -}}
{{- if $pod -}}
{{- fail (printf "monitors entry %q has port %s, a port number; a monitor of type pod takes the name of a container port, so name the port in the selected pods' spec.containers[].ports and set port to that name" $name $text) -}}
{{- end -}}
{{- fail (printf "monitors entry %q has port %s, a port number; a monitor of type service takes the name of a Service port, so name the port in the selected Services' spec.ports and set port to that name" $name $text) -}}
{{- end -}}
{{- $named := and (kindIs "string" .port) (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $text) (regexMatch "[a-z]" $text) -}}
{{- if $pod -}}
{{- if not (and $named (le (len $text) 15) (not (contains "--" $text))) -}}
{{- fail (printf "monitors entry %q has port %q; a monitor of type pod takes the name of a container port: 1 to 15 lower-case letters, digits and hyphens, at least one of them a letter, with no hyphen first or last and no two in a row" $name $text) -}}
{{- end -}}
{{- else if not (and $named (le (len $text) 63)) -}}
{{- fail (printf "monitors entry %q has port %q; a monitor of type service takes the name of a Service port: 1 to 63 lower-case letters, digits and hyphens, with no hyphen first or last, and, by this chart's own rule, at least one letter, since it takes digits alone for a port number" $name $text) -}}
{{- end -}}
{{- $text -}}
{{- end -}}
{{- end }}
{{- /* Whether a file of the configuration ConfigMap can be written as a
       block scalar and read back as the same bytes: "true", or empty. It
       cannot with control characters, carriage returns and the other line
       breaks YAML would rewrite, a byte order mark, bytes that are not
       UTF-8, or anything but one line break or none after its last visible
       character, since what ends a manifest in white space is helm's to
       trim; such a file goes into binaryData instead, which the pod mounts
       as the same file. */ -}}
{{- define "prometheus-universal-exporter.textFile" -}}
{{- if and (regexMatch "[^\\s\\p{Z}]\\n?$" .) (not (regexMatch "[^\\t\\n\\x20-\\x7e\\x{a0}-\\x{2027}\\x{202a}-\\x{d7ff}\\x{e000}-\\x{fefe}\\x{ff00}-\\x{fffc}\\x{10000}-\\x{10ffff}]" .)) -}}
true
{{- end -}}
{{- end }}
{{- /* "true" when kubernetesAccess is enabled, "" otherwise: whether the
       exporter's pods mount their service account's token and the chart
       lets that account list what kubernetesAccess.rules name. Read through
       a default, so a parent chart's values without the key render as
       before. */ -}}
{{- define "prometheus-universal-exporter.kubernetesAccess" -}}
{{- if (.Values.kubernetesAccess | default dict).enabled -}}true{{- end -}}
{{- end -}}
{{- /* What kubernetesAccess is held to, beside its schema, so that values
       rendered without the schema fail the same way: rules that grant
       something, each naming API groups and resources; never a wildcard,
       nor the core group's secrets, whose list would let the account read
       their values, which a kubernetes collector, of their metadata alone,
       never asks for (the exporter refuses one of them whole at load);
       namespaces or clusterWide, not both; and kubelet stats, proxy or
       empty, and with clusterWide. */ -}}
{{- define "prometheus-universal-exporter.validateKubernetesAccess" -}}
{{- $access := .Values.kubernetesAccess -}}
{{- if and (not $access.rules) (not $access.extraRules) -}}
{{- fail "kubernetesAccess.enabled is true and kubernetesAccess.rules lists nothing; name the apiGroups and resources the kubernetes collectors list" -}}
{{- end -}}
{{- range $i, $rule := $access.extraRules | default list -}}
{{- if or (not $rule.apiGroups) (not $rule.resources) (not $rule.verbs) -}}
{{- fail (printf "kubernetesAccess.extraRules[%d] needs apiGroups, \"\" for the core group, resources and verbs" $i) -}}
{{- end -}}
{{- if not $access.allowBroadExtraRules -}}
{{- range $field := list "apiGroups" "resources" "verbs" -}}
{{- if has "*" (index $rule $field) -}}
{{- fail (printf "kubernetesAccess.extraRules[%d].%s has \"*\", which grants more than any rule can name; name each one, or set kubernetesAccess.allowBroadExtraRules to grant it as written" $i $field) -}}
{{- end -}}
{{- end -}}
{{- if and (has "" $rule.apiGroups) (has "secrets" $rule.resources) -}}
{{- fail (printf "kubernetesAccess.extraRules[%d] grants secrets of the core group, which lets the account read their values; set kubernetesAccess.allowBroadExtraRules to grant it as written" $i) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if and $access.clusterWide $access.namespaces -}}
{{- fail "kubernetesAccess sets both clusterWide and namespaces; clusterWide grants every namespace's objects, so list namespaces or set clusterWide, not both" -}}
{{- end -}}
{{- $kubelet := $access.kubelet | default "" -}}
{{- if not (has $kubelet (list "" "stats" "proxy")) -}}
{{- fail (printf "kubernetesAccess.kubelet is %q; it is stats, for get on nodes/stats, proxy, for get on nodes/proxy with kubelet_via_api_server, or empty" $kubelet) -}}
{{- end -}}
{{- if and $kubelet (not $access.clusterWide) -}}
{{- fail "kubernetesAccess.kubelet needs kubernetesAccess.clusterWide: nodes, and their kubelets, are of no namespace, so only a ClusterRole grants them" -}}
{{- end -}}
{{- range $i, $rule := $access.rules -}}
{{- if or (not $rule.apiGroups) (not $rule.resources) -}}
{{- fail (printf "kubernetesAccess.rules[%d] needs apiGroups, \"\" for the core group, and resources" $i) -}}
{{- end -}}
{{- range $field := list "apiGroups" "resources" -}}
{{- if has "*" (index $rule $field) -}}
{{- fail (printf "kubernetesAccess.rules[%d].%s has \"*\", which would let the exporter read secrets too; name each one" $i $field) -}}
{{- end -}}
{{- end -}}
{{- if and (has "" $rule.apiGroups) (has "secrets" $rule.resources) -}}
{{- fail (printf "kubernetesAccess.rules[%d] grants secrets of the core group, whose list lets the account read their values, which a kubernetes collector, of their metadata alone, never asks for; take secrets out, and grant a collector of metadata_only its list with a Role of your own" $i) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* The account the exporter's pods run as, and the kubernetesAccess
       bindings name. An existing account is named, never assumed: an empty
       name would run the pods as the namespace's default account, which
       other workloads share and kubernetesAccess would grant to all of
       them, so it fails; "default" written out is the operator's choice.
       Annotations are metadata of an object the chart renders, so beside an
       existing account, which the chart never touches, they would be
       silently dropped, an IRSA role among them. */ -}}
{{- define "prometheus-universal-exporter.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "prometheus-universal-exporter.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- if not .Values.serviceAccount.name -}}
{{- fail "serviceAccount.create is false but serviceAccount.name is empty; name the existing ServiceAccount the pods run as, or write name: default to run them as the namespace's default account" -}}
{{- end -}}
{{- if .Values.serviceAccount.annotations -}}
{{- fail (printf "serviceAccount.annotations is set but serviceAccount.create is false; annotations apply only to a ServiceAccount the chart creates, so put them, an IRSA role or a Workload Identity binding among them, on the existing ServiceAccount %s itself" (toString .Values.serviceAccount.name)) -}}
{{- end -}}
{{- .Values.serviceAccount.name -}}
{{- end -}}
{{- end }}
{{- /* The account the allocator's pods run as: allocator.serviceAccount.name
       when set, which the chart then never creates, so an operator can run
       it as an account of theirs whatever its sources; otherwise its own
       <fullname>-allocator with a kubernetes discovery source, and the
       exporter's without, since it then calls no API. */ -}}
{{- define "prometheus-universal-exporter.allocatorServiceAccountName" -}}
{{- $named := ((.Values.allocator | default dict).serviceAccount | default dict).name -}}
{{- if $named -}}
{{- $named -}}
{{- else if include "prometheus-universal-exporter.allocatorUsesKubernetes" . -}}
{{- include "prometheus-universal-exporter.allocatorFullname" . -}}
{{- else -}}
{{- include "prometheus-universal-exporter.serviceAccountName" . -}}
{{- end -}}
{{- end }}

{{- define "prometheus-universal-exporter.rollingUpdateCheck" -}}
{{- /* Kubernetes refuses a rolling update whose maxSurge and maxUnavailable
       are both 0, as a number or as 0%, since it could then neither add a
       pod nor take one away. Only what is rendered counts: a count left out
       is Kubernetes' default, 25%, which is not 0. */ -}}
{{- if and (kindIs "map" .) (include "prometheus-universal-exporter.zeroCount" .maxSurge) (include "prometheus-universal-exporter.zeroCount" .maxUnavailable) -}}
{{- fail (printf "strategy.rollingUpdate.maxSurge %v and strategy.rollingUpdate.maxUnavailable %v are both 0, which Kubernetes refuses, since the rolling update could then neither add a pod nor take one away; set one of them above 0, such as maxSurge: 1, or set strategy.type: Recreate" .maxSurge .maxUnavailable) -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.zeroCount" -}}
{{- /* Whether a rolling update's count is 0: a number of 0, or a percentage
       of 0, which Kubernetes reads with any zeros before it. */ -}}
{{- if kindIs "string" . -}}
{{- if regexMatch "^0+%$" . }}true{{ end -}}
{{- else if and (not (kindIs "invalid" .)) (not (kindIs "bool" .)) (regexMatch "^-?0+(\\.0*)?$" (toString .)) -}}
true
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.memoryLimitRatio" -}}
{{- /* --runtime.memory-limit-ratio from goMemLimit: empty, leaving the flag
       out, when it is off. The exporter reads the container's memory limit
       from its cgroup, so no limit is needed here; without one it keeps the
       Go default. A number of a values file is floating point, which a
       template prints with an exponent below 0.0001, and toJson below
       0.000001. So the number is written out with the digits toJson gives
       it, 1.5e-7 as 0.00000015, and the message refusing it below 0.1 says
       the value as it reads; a string is checked as written. */ -}}
{{- if .Values.goMemLimit.enabled -}}
{{- $ratio := .Values.goMemLimit.ratio | toString -}}
{{- if kindIs "float64" .Values.goMemLimit.ratio -}}
{{- $ratio = toJson .Values.goMemLimit.ratio -}}
{{- $exponent := "^([1-9])\\.?([0-9]*)e-0*([1-9][0-9]*)$" -}}
{{- if regexMatch $exponent $ratio -}}
{{- $zeros := regexReplaceAll $exponent $ratio "${3}" | atoi | add -1 | int -}}
{{- $ratio = printf "0.%s%s" (repeat $zeros "0") (regexReplaceAll $exponent $ratio "${1}${2}") -}}
{{- end -}}
{{- end -}}
{{- if not (regexMatch "^(0?\\.[0-9]*[1-9][0-9]*|1(\\.0*)?)$" $ratio) -}}
{{- fail (printf "goMemLimit.ratio %s must be more than 0 and at most 1, such as 0.8" $ratio) -}}
{{- end -}}
{{- /* Below 0.1 the Go memory limit leaves the heap almost nothing, and the
       runtime would spend its time collecting garbage; the exporter refuses
       it too. The ratio is written out by now, so a first decimal of 0 is
       exactly a ratio below 0.1. */ -}}
{{- if regexMatch "^0?\\.0" $ratio -}}
{{- fail (printf "goMemLimit.ratio %s must be at least 0.1, since below it the Go memory limit leaves the heap almost nothing and the Go runtime spends its time collecting garbage; use 0.5 to 0.95, or set goMemLimit.enabled to false" $ratio) -}}
{{- end -}}
{{- $ratio -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.goGC" -}}
{{- /* The GOGC environment variable from goGC.percent: empty, leaving the
       variable out and Go's default of 100 in place, when it is empty or
       null. The Go runtime reads the variable itself, so the exporter has no
       flag for it. A whole number from 1 to 10000, or off. */ -}}
{{- $percent := (.Values.goGC | default dict).percent -}}
{{- if not (or (kindIs "invalid" $percent) (eq (toString $percent) "")) -}}
{{- $text := include "prometheus-universal-exporter.text" $percent -}}
{{- if not (regexMatch "^([1-9][0-9]{0,3}|10000|off)$" $text) -}}
{{- fail (printf "goGC.percent %q must be a whole number from 1 to 10000, or \"off\" — in quotes in a values file, since YAML reads a bare off as false — or empty to keep Go's default of 100" $text) -}}
{{- end -}}
{{- /* The variable has one source. Kubernetes accepts a name twice in env
       and keeps the last, so a GOGC entry there would replace this one
       without a word, or be replaced by it. An entry on its own, with no
       percent here, is rendered as it always was. */ -}}
{{- $memoryLimit := "" -}}
{{- range $entry := .Values.env -}}
{{- if eq (toString $entry.name) "GOGC" -}}
{{- fail (printf "goGC.percent is %s and env has a GOGC entry too: the container would get the variable from both, and Kubernetes keeps the last; remove the env entry, or leave goGC.percent empty" $text) -}}
{{- end -}}
{{- if eq (toString $entry.name) "GOMEMLIMIT" -}}
{{- $value := get $entry "value" | default "" | toString -}}
{{- if eq $value "off" -}}
{{- $memoryLimit = "off" -}}
{{- else if or $value (hasKey $entry "valueFrom") -}}
{{- $memoryLimit = "set" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* With off, nothing collects until the Go memory limit is near, so
       without one the heap grows until the node or the container's limit
       kills the pod. The limit is in force as memoryLimitRatio above gives
       it: goMemLimit.enabled renders the ratio, and the exporter then takes
       that share of the container's memory limit, which is there only with
       resources.limits.memory. GOMEMLIMIT in env wins over the ratio in the
       exporter, so it does here: an entry is the operator's own limit,
       unless it says off; an empty one the exporter takes as unset. A
       number needs no limit: the heap then stays within its multiple of the
       live data. */ -}}
{{- if eq $text "off" -}}
{{- $why := "" -}}
{{- $remedy := "" -}}
{{- if eq $memoryLimit "off" -}}
{{- $why = "env sets GOMEMLIMIT to off" -}}
{{- $remedy = "remove that env entry or give it a limit" -}}
{{- else if not $memoryLimit -}}
{{- if not .Values.goMemLimit.enabled -}}
{{- $why = "goMemLimit.enabled is false" -}}
{{- $remedy = "enable goMemLimit, with resources.limits.memory set" -}}
{{- else if not (dig "limits" "memory" "" (.Values.resources | default dict)) -}}
{{- $why = "resources.limits.memory is not set" -}}
{{- $remedy = "set resources.limits.memory" -}}
{{- end -}}
{{- end -}}
{{- if $why -}}
{{- fail (printf "goGC.percent is off, which leaves garbage collection to the Go memory limit alone, and %s, so no Go memory limit is in force and the heap would grow without bound; %s, or set goGC.percent to a number such as 400" $why $remedy) -}}
{{- end -}}
{{- end -}}
{{- $text -}}
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.healthProbesMode" -}}
{{- /* How the kubelet runs the liveness and readiness probes: http, a GET on
       the http port, or exec, the exporter's --healthcheck in the container.
       Checked here as well as by the values schema, which helm can skip. */ -}}
{{- $mode := (.Values.healthProbes | default dict).mode | default "http" | toString -}}
{{- if not (has $mode (list "http" "exec")) -}}
{{- fail (printf "healthProbes.mode %q must be http or exec" $mode) -}}
{{- end -}}
{{- $mode -}}
{{- end }}
{{- define "prometheus-universal-exporter.validateProbe" -}}
{{- /* A probe's settings must not replace the check itself: the chart owns
       the path and port. (list name probe) */ -}}
{{- $name := index . 0 -}}
{{- range $key := list "httpGet" "exec" "tcpSocket" "grpc" -}}
{{- if hasKey (index $ 1 | default dict) $key -}}
{{- fail (printf "%s.%s is set by the chart, which checks /health and /ready, on the http port or with healthProbes.mode exec; set only timings such as timeoutSeconds and failureThreshold" $name $key) -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* The target allocator's objects are named <fullname>-allocator, cut so
       the name stays a DNS label, as a Service's must. */ -}}
{{- /* The discovery sources of the allocator's inputs: those of the probe
       jobs and of the static target document's discovered_targets entries,
       each as written, as JSON under "sources". A document that is no YAML
       has none here; the allocator says what is wrong with it. */ -}}
{{- define "prometheus-universal-exporter.allocatorDiscoverySources" -}}
{{- $allocator := .Values.allocator | default dict -}}
{{- include "prometheus-universal-exporter.discoverySourcesOf" (dict "data" ($allocator.staticTargets | default dict).data "probeJobs" $allocator.probeJobs "observers" $allocator.observers) -}}
{{- end }}
{{- /* The discovery sources of a static target document, data, and of
       probeJobs and observers beside it, as JSON under "sources": each
       entry's and job's discovery sources, and the observers of the
       document and of observers. */ -}}
{{- define "prometheus-universal-exporter.discoverySourcesOf" -}}
{{- $sources := list -}}
{{- $owners := list -}}
{{- range $job := .probeJobs | default list -}}
{{- if kindIs "map" $job -}}{{- $owners = append $owners $job -}}{{- end -}}
{{- end -}}
{{- $static := (.data | default "" | toString | fromYaml) | default dict -}}
{{- $entries := get $static "discovered_targets" -}}
{{- if kindIs "slice" $entries -}}
{{- range $entry := $entries -}}
{{- if kindIs "map" $entry -}}{{- $owners = append $owners $entry -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- range $owner := $owners -}}
{{- $list := get $owner "discovery" -}}
{{- if kindIs "slice" $list -}}
{{- range $source := $list -}}
{{- if kindIs "map" $source -}}
{{- $sources = append $sources $source -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* The observers of the static target file and of observers, which an
       image built with the discovery_rules tag reads
       (docs/DISCOVERY-RULES.md), are sources too. */ -}}
{{- range $observers := list (get $static "observers") .observers -}}
{{- if kindIs "slice" $observers -}}
{{- range $observer := $observers -}}
{{- if kindIs "map" $observer -}}{{- $sources = append $sources $observer -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson (dict "sources" $sources) -}}
{{- end }}
{{- /* The kubernetes discovery sources of the allocator's inputs, each the
       source's kubernetes block, as JSON under "sources". */ -}}
{{- define "prometheus-universal-exporter.allocatorKubernetesSources" -}}
{{- include "prometheus-universal-exporter.kubernetesSourcesOf" (include "prometheus-universal-exporter.allocatorDiscoverySources" . | fromJson).sources -}}
{{- end }}
{{- /* The kubernetes blocks of a list of discovery sources, as JSON under
       "sources". */ -}}
{{- define "prometheus-universal-exporter.kubernetesSourcesOf" -}}
{{- $sources := list -}}
{{- range $source := . -}}
{{- if hasKey $source "kubernetes" -}}
{{- $sources = append $sources ((get $source "kubernetes") | default dict) -}}
{{- end -}}
{{- end -}}
{{- toJson (dict "sources" $sources) -}}
{{- end }}
{{- /* The kubernetes discovery sources and observers the exporter asks
       itself, of staticTargets.data, as JSON under "sources": none in
       allocator mode, where the allocator asks them. */ -}}
{{- define "prometheus-universal-exporter.exporterKubernetesSources" -}}
{{- if and .Values.staticTargets.enabled (not (and .Values.allocator .Values.allocator.enabled)) -}}
{{- include "prometheus-universal-exporter.kubernetesSourcesOf" (include "prometheus-universal-exporter.discoverySourcesOf" (dict "data" .Values.staticTargets.data) | fromJson).sources -}}
{{- else -}}
{{- toJson (dict "sources" (list)) -}}
{{- end -}}
{{- end }}
{{- /* Whether the exporter lists Kubernetes objects for its discovery, and
       so mounts its ServiceAccount's token. */ -}}
{{- define "prometheus-universal-exporter.exporterUsesKubernetes" -}}
{{- if (include "prometheus-universal-exporter.exporterKubernetesSources" . | fromJson).sources -}}
true
{{- end -}}
{{- end }}
{{- /* Whether the exporter's pods mount their ServiceAccount's token:
       serviceAccount.automount, kubernetesAccess, or a kubernetes discovery
       source or observer of its own. */ -}}
{{- define "prometheus-universal-exporter.exporterToken" -}}
{{- if or .Values.serviceAccount.automount (include "prometheus-universal-exporter.kubernetesAccess" .) (include "prometheus-universal-exporter.exporterUsesKubernetes" .) -}}
true
{{- end -}}
{{- end }}
{{- /* The RBAC objects that let account list what the kubernetes sources
       list where they list them, and no more: discovery polls with list
       requests, never getting one object nor watching. A source lists
       EndpointSlices, and a kubernetes observer the objects of its role:
       pods, EndpointSlices, Services, or nodes, which are of no namespace
       and take a ClusterRole. A source without namespaces lists its own
       pod's namespace; one with all_namespaces lists the cluster's, which
       takes a ClusterRole. From a dict: root, sources (kubernetes blocks),
       name, account and labels (the objects' labels, as YAML). */ -}}
{{- define "prometheus-universal-exporter.discoveryRBAC" -}}
{{- $root := .root -}}
{{- $name := .name -}}
{{- $account := .account -}}
{{- $labels := .labels -}}
{{- $namespace := include "prometheus-universal-exporter.namespace" $root -}}
{{- $clusterResources := dict -}}
{{- $resources := dict -}}
{{- $namespaces := list -}}
{{- range $source := .sources -}}
{{- $role := get $source "role" | default "endpointslice" | toString -}}
{{- $resource := get (dict "pod" "pods" "endpointslice" "endpointslices" "service" "services" "node" "nodes") $role | default "endpointslices" -}}
{{- if eq $role "node" -}}
{{- $_ := set $clusterResources $resource true -}}
{{- else if get $source "all_namespaces" -}}
{{- $_ := set $clusterResources $resource true -}}
{{- else if get $source "namespaces" -}}
{{- $_ := set $resources $resource true -}}
{{- range $ns := get $source "namespaces" }}{{ $namespaces = append $namespaces (toString $ns) }}{{ end -}}
{{- else -}}
{{- $_ := set $resources $resource true -}}
{{- $namespaces = append $namespaces $namespace -}}
{{- end -}}
{{- end -}}
{{- /* A rule of each API group, its resources in order. */ -}}
{{- $rulesOf := dict -}}
{{- range $scope := list (dict "name" "cluster" "set" $clusterResources) (dict "name" "namespaced" "set" $resources) -}}
{{- $rules := list -}}
{{- $core := list -}}
{{- range $r := list "nodes" "pods" "services" }}{{ if hasKey $scope.set $r }}{{ $core = append $core $r }}{{ end }}{{ end -}}
{{- if $core }}{{ $rules = append $rules (dict "apiGroups" (list "") "resources" $core "verbs" (list "list")) }}{{ end -}}
{{- if hasKey $scope.set "endpointslices" }}{{ $rules = append $rules (dict "apiGroups" (list "discovery.k8s.io") "resources" (list "endpointslices") "verbs" (list "list")) }}{{ end -}}
{{- $_ := set $rulesOf $scope.name $rules -}}
{{- end -}}
{{- if $clusterResources }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: {{ printf "%s-%s" $namespace $name | trunc 253 | quote }}
  labels:
    {{- $labels | nindent 4 }}
  annotations:
    {{- include "prometheus-universal-exporter.metadataAnnotations" (list $root) | nindent 4 }}
rules:
  {{- toYaml (get $rulesOf "cluster") | nindent 2 }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: {{ printf "%s-%s" $namespace $name | trunc 253 | quote }}
  labels:
    {{- $labels | nindent 4 }}
  annotations:
    {{- include "prometheus-universal-exporter.metadataAnnotations" (list $root) | nindent 4 }}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: {{ printf "%s-%s" $namespace $name | trunc 253 | quote }}
subjects:
  - kind: ServiceAccount
    name: {{ $account | quote }}
    namespace: {{ $namespace | quote }}
{{- end }}
{{- range $ns := $namespaces | uniq | sortAlpha }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: {{ $name | quote }}
  namespace: {{ $ns | quote }}
  labels:
    {{- $labels | nindent 4 }}
  annotations:
    {{- include "prometheus-universal-exporter.metadataAnnotations" (list $root) | nindent 4 }}
rules:
  {{- toYaml (get $rulesOf "namespaced") | nindent 2 }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: {{ $name | quote }}
  namespace: {{ $ns | quote }}
  labels:
    {{- $labels | nindent 4 }}
  annotations:
    {{- include "prometheus-universal-exporter.metadataAnnotations" (list $root) | nindent 4 }}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: {{ $name | quote }}
subjects:
  - kind: ServiceAccount
    name: {{ $account | quote }}
    namespace: {{ $namespace | quote }}
{{- end }}
{{- end }}
{{- /* Whether the allocator has a discovery source, and so runs its
       instances as peers (--peers): only the leader asks the sources, and the
       others take what it found, so the exporter pods, which heartbeat and
       fetch from every instance, get the same bundles from each. */ -}}
{{- define "prometheus-universal-exporter.allocatorDiscovers" -}}
{{- if and .Values.allocator .Values.allocator.enabled (include "prometheus-universal-exporter.allocatorDiscoverySources" . | fromJson).sources -}}
true
{{- end -}}
{{- end }}
{{- /* Whether the allocator lists EndpointSlices, and so runs as a
       ServiceAccount of its own with its token mounted. */ -}}
{{- define "prometheus-universal-exporter.allocatorUsesKubernetes" -}}
{{- if and .Values.allocator .Values.allocator.enabled (include "prometheus-universal-exporter.allocatorKubernetesSources" . | fromJson).sources -}}
true
{{- end -}}
{{- end }}
{{- define "prometheus-universal-exporter.allocatorFullname" -}}
{{- printf "%s-allocator" (include "prometheus-universal-exporter.fullname" . | trunc 53 | trimSuffix "-") -}}
{{- end }}
{{- /* The allocator's pods and Service carry app.kubernetes.io/name
       <name>-allocator, not the exporter's: every selector of the exporter's
       — its Service, the self-metrics and static targets monitors, its
       PodDisruptionBudget and NetworkPolicy — picks by app.kubernetes.io/name
       and app.kubernetes.io/instance, and would otherwise take the allocator
       for an exporter pod. */ -}}
{{- define "prometheus-universal-exporter.allocatorSelectorLabels" -}}
app.kubernetes.io/name: {{ printf "%s-allocator" (include "prometheus-universal-exporter.name" . | trunc 53 | trimSuffix "-") | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}
{{- /* An allocator object's labels, from (list root extra): the chart's,
       with the allocator's name and the component allocator. */ -}}
{{- define "prometheus-universal-exporter.allocatorLabels" -}}
{{- $root := index . 0 -}}
{{- $labels := include "prometheus-universal-exporter.metadataLabels" . | fromYaml -}}
{{- range $key, $value := (include "prometheus-universal-exporter.allocatorSelectorLabels" $root | fromYaml) }}{{- $_ := set $labels $key $value -}}{{- end -}}
{{- $_ := set $labels "app.kubernetes.io/component" "allocator" -}}
{{- toYaml $labels -}}
{{- end }}
{{- /* The allocator's address as the exporter pods reach it: its headless
       Service, whose name resolves to every allocator pod, so a pod's
       heartbeats reach each of them. */ -}}
{{- define "prometheus-universal-exporter.allocatorURL" -}}
{{- printf "http://%s.%s.svc:%s" (include "prometheus-universal-exporter.allocatorFullname" .) (include "prometheus-universal-exporter.namespace" .) (include "prometheus-universal-exporter.allocatorPort" .) -}}
{{- end }}
{{- /* The port the allocator listens on, its Service serves and its peers
       and the exporter pods reach it at. */ -}}
{{- define "prometheus-universal-exporter.allocatorPort" -}}9116{{- end }}
{{- /* Where an exporter pod in allocator mode keeps its last bundle, and
       where it reads the allocator's token. */ -}}
{{- define "prometheus-universal-exporter.allocatorCacheDir" -}}
/var/cache/prometheus-universal-exporter
{{- end }}
{{- define "prometheus-universal-exporter.allocatorTokenDir" -}}
/var/run/prometheus-universal-exporter/allocator-token
{{- end }}
{{- /* The Secret holding the allocator's token, which the allocator always
       requires: allocator.tokenSecret.name, or the one the chart generates
       when that is empty (allocator-token-secret.yaml). Without a token any
       pod the NetworkPolicy admits could heartbeat as a member and be
       handed targets, which Prometheus would then probe on it, with the
       exporter's credential. */ -}}
{{- define "prometheus-universal-exporter.allocatorTokenSecretName" -}}
{{- .Values.allocator.tokenSecret.name | default (printf "%s-token" (include "prometheus-universal-exporter.allocatorFullname" .)) -}}
{{- end }}
{{- /* Whether the allocator serves static targets: the static targets
       monitor then reads every exporter pod's share. */ -}}
{{- define "prometheus-universal-exporter.allocatorStaticTargets" -}}
{{- if and .Values.allocator .Values.allocator.enabled (trim (.Values.allocator.staticTargets.data | default "" | toString)) -}}
true
{{- end -}}
{{- end }}
{{- /* Whether the chart renders the static targets monitor: with
       staticTargets.enabled, or with static targets the allocator serves. */ -}}
{{- define "prometheus-universal-exporter.staticTargetsMonitor" -}}
{{- if and .Values.staticTargets.monitor.enabled (or .Values.staticTargets.enabled (include "prometheus-universal-exporter.allocatorStaticTargets" .)) -}}
true
{{- end -}}
{{- end }}
{{- /* The kind of the static targets monitor. Empty is pod with static targets
       the allocator serves, and service otherwise: Prometheus stops reading a
       terminating pod it finds through a Service at once, before the replica
       that took the pod's targets over has results of them, and reads one it
       finds as a pod until it is gone. */ -}}
{{- define "prometheus-universal-exporter.staticTargetsMonitorType" -}}
{{- $type := .Values.staticTargets.monitor.type | default "" | toString -}}
{{- if not (has $type (list "" "service" "pod")) -}}
{{- fail (printf "staticTargets.monitor.type %q must be service or pod, or empty for the chart's choice" $type) -}}
{{- end -}}
{{- if $type -}}{{- $type -}}
{{- else if include "prometheus-universal-exporter.allocatorStaticTargets" . -}}pod
{{- else -}}service
{{- end -}}
{{- end }}
{{- /* Whether the chart renders the allocator's ServiceMonitor. */ -}}
{{- define "prometheus-universal-exporter.allocatorServiceMonitor" -}}
{{- if and .Values.allocator .Values.allocator.enabled .Values.allocator.serviceMonitor .Values.allocator.serviceMonitor.enabled -}}
true
{{- end -}}
{{- end }}
{{- /* A Go duration, fractions and ms, us and ns included, in milliseconds,
       as a float; "" is 0. */ -}}
{{- define "prometheus-universal-exporter.goDurationMilliseconds" -}}
{{- $factor := dict "h" 3600000.0 "m" 60000.0 "s" 1000.0 "ms" 1.0 "us" 0.001 "ns" 0.000001 -}}
{{- $milliseconds := 0.0 -}}
{{- range $part := regexFindAll "[0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h)" (toString .) -1 -}}
{{- $unit := regexFind "(ns|us|ms|s|m|h)$" $part -}}
{{- $milliseconds = addf $milliseconds (mulf (trimSuffix $unit $part | float64) (get $factor $unit)) -}}
{{- end -}}
{{- $milliseconds -}}
{{- end }}
{{- /* The allocator Deployment's minReadySeconds. /ready answers 200 once the
       allocator has read its inputs, but its first member list takes effect
       no sooner than max(settle, its heartbeat interval) after it starts,
       nor sooner than the longest interval the exporter pods say after the
       first of them heartbeats it (internal/allocator firstSettle), and the
       exporter pods learn of it at their next heartbeat, a heartbeat
       interval later. Until then the new pod hands out no targets, so a
       rollout that took it for available sooner could replace every old pod
       before any new one allocates. The interval the exporter pods say is
       the old pods' during a rollout that changes it, which the chart
       cannot know: 2m, the most any allocator says, covers every one, so
       minReadySeconds is max(settle, 2m) plus the heartbeat interval, with
       one pod as with several, since each old pod is replaced once the new
       one before it is available. Empty settle and heartbeatInterval are the
       allocator's defaults, 15s and 10s. */ -}}
{{- define "prometheus-universal-exporter.allocatorMinReadySeconds" -}}
{{- $settle := include "prometheus-universal-exporter.optionalDuration" .Values.allocator.settle | default "15s" -}}
{{- $interval := .Values.allocator.heartbeatInterval | default "" | toString | default "10s" -}}
{{- $settleSeconds := ceil (divf (include "prometheus-universal-exporter.goDurationMilliseconds" $settle) 1000) | int64 -}}
{{- $intervalSeconds := ceil (divf (include "prometheus-universal-exporter.goDurationMilliseconds" $interval) 1000) | int64 -}}
{{- /* Among peers a new pod does not vote for a while either
       (PeerOptions.voteHold in internal/allocator): the failure threshold
       times the check interval and timeout, plus a timeout, and a tenth
       more. A rollout is to replace the next old pod only once the new one
       counts for a majority. */ -}}
{{- $hold := int64 0 -}}
{{- if include "prometheus-universal-exporter.allocatorDiscovers" . -}}
{{- $checkInterval := include "prometheus-universal-exporter.goDurationMilliseconds" (include "prometheus-universal-exporter.optionalDuration" .Values.allocator.peerCheckInterval | default "2s") -}}
{{- $checkTimeout := include "prometheus-universal-exporter.goDurationMilliseconds" (include "prometheus-universal-exporter.optionalDuration" .Values.allocator.peerCheckTimeout | default "1s") -}}
{{- $threshold := include "prometheus-universal-exporter.wholeNumber" (list "allocator.peerFailureThreshold" .Values.allocator.peerFailureThreshold 1 20) | default "3" -}}
{{- $hold = ceil (divf (mulf (addf (mulf $threshold (addf $checkInterval $checkTimeout)) $checkTimeout) 1.1) 1000) | int64 -}}
{{- end -}}
{{- add (max $settleSeconds 120 $hold) $intervalSeconds -}}
{{- end }}
{{- /* The allocator pods' grace period among peers. On SIGTERM a peer
       answers its peers that it is stopping and keeps serving for its
       shutdown delay, a check interval and two check timeouts, so every
       peer sees it go at its next check, and then stops its server within
       10 seconds; 5 seconds more cover its exit. That is 19 seconds with
       the default 2s and 1s, which Kubernetes' default of 30 covers, and up
       to 194 with the longest interval and timeout the allocator takes, so
       the grace period is the larger of 30 and that sum, the delay rounded
       up to whole seconds. */ -}}
{{- define "prometheus-universal-exporter.allocatorTerminationGracePeriodSeconds" -}}
{{- /* A stopping instance needs its preStop hook's sleep, which Kubernetes
       runs before telling it to stop, its shutdown delay, a check interval
       and two check timeouts (its peers' lookups and checks) when it has
       peers to tell, and 15 seconds for its
       10s server shutdown and its exit. Rendered when set, which must be at
       least that; unset, with peers as the larger of that and Kubernetes'
       30, and without them only when that is more than 30. */ -}}
{{- $allocator := .Values.allocator -}}
{{- $sleep := include "prometheus-universal-exporter.preStopSeconds" (list "allocator.preStop" $allocator.preStop) | int64 -}}
{{- $delay := int64 0 -}}
{{- $peers := include "prometheus-universal-exporter.allocatorDiscovers" . -}}
{{- if $peers -}}
{{- $interval := include "prometheus-universal-exporter.optionalDuration" $allocator.peerCheckInterval | default "2s" -}}
{{- $timeout := include "prometheus-universal-exporter.optionalDuration" $allocator.peerCheckTimeout | default "1s" -}}
{{- $timeoutMs := include "prometheus-universal-exporter.goDurationMilliseconds" $timeout -}}
{{- $delay = ceil (divf (addf (include "prometheus-universal-exporter.goDurationMilliseconds" $interval) $timeoutMs $timeoutMs) 1000) | int64 -}}
{{- end -}}
{{- $needed := add $sleep $delay 15 -}}
{{- $explicit := $allocator.terminationGracePeriodSeconds -}}
{{- if not (kindIs "invalid" $explicit) -}}
{{- $seconds := include "prometheus-universal-exporter.wholeNumber" (list "allocator.terminationGracePeriodSeconds" $explicit 0 2147483647) | int64 -}}
{{- if lt $seconds (int64 $needed) -}}
{{- fail (printf "allocator.terminationGracePeriodSeconds %d is shorter than the %d seconds a stopping instance needs: allocator.preStop's sleep (%ds), a peer check interval and two check timeouts (%ds) with discovery, and 15 seconds for its shutdown and exit; raise it or lower one of them" $seconds $needed $sleep $delay) -}}
{{- end -}}
{{- $seconds -}}
{{- else if $peers -}}
{{- max 30 $needed -}}
{{- else if gt (int64 $needed) 30 -}}
{{- $needed -}}
{{- end -}}
{{- end }}
{{- /* The seconds a preStop hook sleeps, from (list name hook), which it
       checks first: null for none; otherwise a mapping of exactly one of
       exec, a command of one word or more, httpGet, with its port, and
       sleep, with its seconds from 0 to 2147483647, which Kubernetes run
       before the container is told to stop. 0 but for sleep, whose time
       the chart cannot know of the others. The values schema refuses the
       same; this stands where it is skipped. */ -}}
{{- define "prometheus-universal-exporter.preStopSeconds" -}}
{{- $name := index . 0 -}}
{{- $hook := index . 1 -}}
{{- if kindIs "invalid" $hook -}}
0
{{- else -}}
{{- if not (kindIs "map" $hook) -}}
{{- fail (printf "%s must be a mapping of one of exec, httpGet and sleep, as a container's lifecycle.preStop is" $name) -}}
{{- end -}}
{{- $handlers := list -}}
{{- range $key, $_ := $hook -}}
{{- if not (has $key (list "exec" "httpGet" "sleep")) -}}
{{- fail (printf "%s has %s; it is one of exec, httpGet and sleep (tcpSocket is no preStop handler Kubernetes runs)" $name $key) -}}
{{- end -}}
{{- $handlers = append $handlers $key -}}
{{- end -}}
{{- if ne (len $handlers) 1 -}}
{{- fail (printf "%s must set exactly one of exec, httpGet and sleep, not %d" $name (len $handlers)) -}}
{{- end -}}
{{- if hasKey $hook "exec" -}}
{{- $command := (index $hook "exec" | default dict).command -}}
{{- if or (not (kindIs "slice" $command)) (eq (len $command) 0) -}}
{{- fail (printf "%s.exec.command must be the command and its arguments, a list of one word or more" $name) -}}
{{- end -}}
0
{{- else if hasKey $hook "httpGet" -}}
{{- if kindIs "invalid" (index $hook "httpGet" | default dict).port -}}
{{- fail (printf "%s.httpGet needs its port, a number or the container port's name, http" $name) -}}
{{- end -}}
0
{{- else -}}
{{- $seconds := (index $hook "sleep" | default dict).seconds -}}
{{- if kindIs "invalid" $seconds -}}
{{- fail (printf "%s.sleep needs its seconds" $name) -}}
{{- end -}}
{{- include "prometheus-universal-exporter.wholeNumber" (list (printf "%s.sleep.seconds" $name) $seconds 0 2147483647) -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- /* Whether the chart renders the probe jobs' ScrapeConfigs. */ -}}
{{- define "prometheus-universal-exporter.scrapeConfigs" -}}
{{- if and .Values.allocator .Values.allocator.enabled .Values.allocator.scrapeConfig.enabled .Values.allocator.probeJobs -}}
true
{{- end -}}
{{- end }}
{{- /* A duration setting as text: "" when unset (null), and any other value
       as written, so a 0 that is not quoted, which YAML reads as a whole
       number, is "0" and not unset. */ -}}
{{- define "prometheus-universal-exporter.optionalDuration" -}}
{{- if not (kindIs "invalid" .) -}}
{{- toString . -}}
{{- end -}}
{{- end }}
{{- /* The allocator's settings, and what the exporter cannot do beside it.
       The values schema refuses the same; this stands where it is skipped. */ -}}
{{- define "prometheus-universal-exporter.validateAllocator" -}}
{{- $allocator := .Values.allocator | default dict -}}
{{- if $allocator.enabled -}}
{{- if .Values.staticTargets.enabled -}}
{{- fail "allocator.enabled and staticTargets.enabled are both true, but with the allocator the exporter pods read no static target file: the allocator splits the static targets over them; move staticTargets.data to allocator.staticTargets.data and set staticTargets.enabled to false" -}}
{{- end -}}
{{- range $probe := .Values.probes -}}
{{- fail (printf "probes entry %q is set beside allocator.enabled, but with the allocator the probe targets come from allocator.probeJobs, which Prometheus fetches through the ScrapeConfigs the chart renders; move its targets to an allocator.probeJobs entry and remove the probes entry" (toString ((kindIs "map" $probe) | ternary (get $probe "name") "" | default "unnamed"))) -}}
{{- end -}}
{{- range $index, $monitor := .Values.monitors -}}
{{- if $monitor.enabled -}}
{{- fail (printf "monitors entry %s is enabled beside allocator.enabled, but with the allocator the probe targets come from allocator.probeJobs, which Prometheus fetches through the ScrapeConfigs the chart renders; move its targets to an allocator.probeJobs entry and disable the monitors entry" (toString ($monitor.name | default (printf "#%d" $index)))) -}}
{{- end -}}
{{- end -}}
{{- if and (include "prometheus-universal-exporter.staticTargetsMonitor" .) .Values.staticTargets.monitor.targets -}}
{{- fail "staticTargets.monitor.targets is set beside allocator.enabled, but each exporter pod then holds only its share of the static targets, so a name would be missing on most pods; leave staticTargets.monitor.targets empty" -}}
{{- end -}}
{{- /* Taken as written unless null, and at most 1h, the flag's bound, as
       the intervals below are. */ -}}
{{- $settle := include "prometheus-universal-exporter.optionalDuration" $allocator.settle -}}
{{- if and $settle (or (not (regexMatch "^(0|([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+)$" $settle)) (gt (include "prometheus-universal-exporter.goDurationMilliseconds" $settle | float64) 3600000.0)) -}}
{{- fail (printf "allocator.settle %q must be a Go duration from 0 to 1h, for example \"15s\"" $settle) -}}
{{- end -}}
{{- $interval := $allocator.heartbeatInterval | default "" | toString -}}
{{- if $interval -}}
{{- $milliseconds := include "prometheus-universal-exporter.goDurationMilliseconds" $interval | float64 -}}
{{- if or (not (regexMatch "^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$" $interval)) (lt $milliseconds 1000.0) (gt $milliseconds 120000.0) -}}
{{- fail (printf "allocator.heartbeatInterval %q must be a Go duration from 1s to 2m, for example \"10s\"" $interval) -}}
{{- end -}}
{{- end -}}
{{- /* An unset value is empty; any other is taken as written, a whole
       number 0 included, which `default` would take for unset. At most
       24h, the flags' bound: a duration no
       Go duration holds passes the pattern and would stop the allocator's
       start. */ -}}
{{- $watch := include "prometheus-universal-exporter.optionalDuration" $allocator.configWatchInterval -}}
{{- if and $watch (or (not (regexMatch "^(0|([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+)$" $watch)) (gt (include "prometheus-universal-exporter.goDurationMilliseconds" $watch | float64) 86400000.0)) -}}
{{- fail (printf "allocator.configWatchInterval %q must be a Go duration from 0 to 24h, for example \"1m\"; 0 reads the input files once" $watch) -}}
{{- end -}}
{{- $showGone := include "prometheus-universal-exporter.optionalDuration" $allocator.showGone -}}
{{- if and $showGone (or (not (regexMatch "^(0|([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+)$" $showGone)) (gt (include "prometheus-universal-exporter.goDurationMilliseconds" $showGone | float64) 86400000.0)) -}}
{{- fail (printf "allocator.showGone %q must be a Go duration from 0 to 24h, for example \"1h\"; 0 draws nothing that has gone" $showGone) -}}
{{- end -}}
{{- $refresh := include "prometheus-universal-exporter.optionalDuration" $allocator.discoveryRefreshInterval -}}
{{- if $refresh -}}
{{- $milliseconds := include "prometheus-universal-exporter.goDurationMilliseconds" $refresh | float64 -}}
{{- if or (not (regexMatch "^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$" $refresh)) (lt $milliseconds 1000.0) (gt $milliseconds 86400000.0) -}}
{{- fail (printf "allocator.discoveryRefreshInterval %q must be a Go duration from 1s to 24h, for example \"30s\"" $refresh) -}}
{{- end -}}
{{- end -}}
{{- /* The peers' timings, held to the allocator's bounds, an empty one
       counting as the allocator's default against the others: a check
       timeout below the interval, a snapshot timeout of at least the check
       timeout. */ -}}
{{- $durationPattern := "^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$" -}}
{{- $peerInterval := include "prometheus-universal-exporter.optionalDuration" $allocator.peerCheckInterval -}}
{{- $peerTimeout := include "prometheus-universal-exporter.optionalDuration" $allocator.peerCheckTimeout -}}
{{- $peerSnapshot := include "prometheus-universal-exporter.optionalDuration" $allocator.peerSnapshotTimeout -}}
{{- $intervalMilliseconds := include "prometheus-universal-exporter.goDurationMilliseconds" ($peerInterval | default "2s") | float64 -}}
{{- $timeoutMilliseconds := include "prometheus-universal-exporter.goDurationMilliseconds" ($peerTimeout | default "1s") | float64 -}}
{{- if and $peerInterval (or (not (regexMatch $durationPattern $peerInterval)) (lt $intervalMilliseconds 500.0) (gt $intervalMilliseconds 60000.0)) -}}
{{- fail (printf "allocator.peerCheckInterval %q must be a Go duration from 500ms to 1m, for example \"2s\"" $peerInterval) -}}
{{- end -}}
{{- if or (and $peerTimeout (not (regexMatch $durationPattern $peerTimeout))) (lt $timeoutMilliseconds 100.0) (ge $timeoutMilliseconds $intervalMilliseconds) -}}
{{- fail (printf "allocator.peerCheckTimeout %q must be a Go duration from 100ms to less than allocator.peerCheckInterval (%s)" ($peerTimeout | default "1s") ($peerInterval | default "2s")) -}}
{{- end -}}
{{- if $peerSnapshot -}}
{{- $milliseconds := include "prometheus-universal-exporter.goDurationMilliseconds" $peerSnapshot | float64 -}}
{{- if or (not (regexMatch $durationPattern $peerSnapshot)) (lt $milliseconds $timeoutMilliseconds) (gt $milliseconds 300000.0) -}}
{{- fail (printf "allocator.peerSnapshotTimeout %q must be a Go duration from allocator.peerCheckTimeout (%s) to 5m, for example \"30s\"" $peerSnapshot ($peerTimeout | default "1s")) -}}
{{- end -}}
{{- end -}}
{{- /* The allocator refuses the heartbeat of a pod beyond its most members,
       which then never gets a target, so the release may not run more. */ -}}
{{- $most := .Values.replicaCount -}}
{{- $setting := "replicaCount" -}}
{{- if .Values.autoscaling.enabled -}}
{{- $most = .Values.autoscaling.maxReplicas -}}
{{- $setting = "autoscaling.maxReplicas" -}}
{{- end -}}
{{- $most = include "prometheus-universal-exporter.wholeNumber" (list $setting $most 0 2147483647) | int64 -}}
{{- $members := include "prometheus-universal-exporter.wholeNumber" (list "allocator.maxMembers" (ternary 1000 $allocator.maxMembers (kindIs "invalid" $allocator.maxMembers)) 1 2147483647) | int64 -}}
{{- if gt $most $members -}}
{{- fail (printf "%s %d is above allocator.maxMembers %d; the allocator refuses the pods beyond it, which would then get no targets, so raise allocator.maxMembers" $setting $most $members) -}}
{{- end -}}
{{- $_ := include "prometheus-universal-exporter.wholeNumber" (list "allocator.peerFailureThreshold" $allocator.peerFailureThreshold 1 20) -}}
{{- if not (has ($allocator.logLevel | default "info") (list "debug" "info" "warn" "error")) -}}
{{- fail (printf "allocator.logLevel %q must be debug, info, warn or error" (toString $allocator.logLevel)) -}}
{{- end -}}
{{- range $name := list "POD_NAME" "POD_IP" -}}
{{- range $entry := $.Values.env -}}
{{- if eq (toString $entry.name) $name -}}
{{- fail (printf "env has a %s entry, but with allocator.enabled the chart sets %s from the pod itself for --allocator.member and --allocator.advertise, and Kubernetes keeps the last of two; remove the env entry" $name $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $seen := dict -}}
{{- range $index, $job := $allocator.probeJobs -}}
{{- $name := toString ((kindIs "map" $job) | ternary (get $job "name") "" | default "") -}}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $name) -}}
{{- fail (printf "allocator.probeJobs entry #%d has name %q; a probe job's name is a DNS-1123 label, lower-case letters, digits and -, since it names the job's ScrapeConfig and its path on the allocator" $index $name) -}}
{{- end -}}
{{- if hasKey $seen $name -}}
{{- fail (printf "allocator.probeJobs entries #%v and #%d are both named %q; each job renders a ScrapeConfig <fullname>-<name>, so names must be unique" (get $seen $name) $index $name) -}}
{{- end -}}
{{- $_ := set $seen $name $index -}}
{{- /* A job with observers is a discovery rule, which an image built with
       the discovery_rules tag reads (docs/DISCOVERY-RULES.md): its targets
       are those its rule makes, and from_annotations may name each one's
       collector. */ -}}
{{- $rule := or (hasKey $job "observers") (hasKey $job "match") (hasKey $job "when") (hasKey $job "from_annotations") -}}
{{- if and (not (get $job "collector")) (not (and $rule (hasKey $job "from_annotations"))) -}}
{{- fail (printf "allocator.probeJobs entry %s names no collector; every probe of it would be answered 400" $name) -}}
{{- end -}}
{{- /* The allocator decodes the file strictly and refuses a job without
       targets, so either would stop it at start. */ -}}
{{- range $key, $_ := $job -}}
{{- if not (or (has $key (list "name" "collector" "targets" "params" "labels" "shard_key" "discovery" "target_template" "weight" "weight_label")) (and $rule (has $key (list "observers" "match" "when" "from_annotations" "labels_from_endpoint" "exclusive" "max_targets" "weight_template")))) -}}
{{- fail (printf "allocator.probeJobs entry %s has the key %s, which the allocator refuses; a probe job takes name, collector, targets, params, labels, shard_key, discovery, target_template, weight and weight_label, and one with observers, a discovery rule, observers, match, when, from_annotations, labels_from_endpoint, exclusive, max_targets and weight_template" $name $key) -}}
{{- end -}}
{{- end -}}
{{- $targets := get $job "targets" -}}
{{- $discovery := get $job "discovery" -}}
{{- if $rule -}}
{{- if or $targets $discovery (get $job "weight_label") -}}
{{- fail (printf "allocator.probeJobs entry %s has observers, so it is a discovery rule, whose targets are those the rule makes; write targets, discovery and weight_label in a job of their own" $name) -}}
{{- end -}}
{{- else if and (or (not (kindIs "slice" $targets)) (not $targets)) (or (not (kindIs "slice" $discovery)) (not $discovery)) -}}
{{- fail (printf "allocator.probeJobs entry %s lists no targets and no discovery; the allocator refuses a probe job without either, so give it a target or a discovery source" $name) -}}
{{- end -}}
{{- end -}}
{{- if .Values.staticTargets.expandEnv -}}
{{- fail "staticTargets.expandEnv is true beside allocator.enabled, but with the allocator the exporter pods read the static targets the allocator hands them, not staticTargets.data; set allocator.staticTargets.expandEnv instead" -}}
{{- end -}}
{{- with $allocator.serviceMonitor -}}
{{- if .enabled -}}
{{- include "prometheus-universal-exporter.validateScrapeTiming" (list "allocator.serviceMonitor" .interval .scrapeTimeout) -}}
{{- end -}}
{{- end -}}
{{- with $allocator.scrapeConfig -}}
{{- if .enabled -}}
{{- include "prometheus-universal-exporter.validateScrapeTiming" (list "allocator.scrapeConfig" .interval .scrapeTimeout) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}
