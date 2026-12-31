package model

// The discovered_targets of a static target file: static targets written
// once for every target their discovery finds. The exporter
// (config/staticdiscovery.go) and the target allocator (internal/allocator)
// read the same sources, every kind of them, and internal/discovery asks
// them; these are their keys.

// DNSSDConfig looks names up in the DNS as Prometheus's dns_sd_configs
// does: SRV records, each a target at its target host and port, or A or
// AAAA records, each a target at its address and Port (internal/discovery).
type DNSSDConfig struct {
	// Names are looked up as absolute names, so the search domains of the
	// system's resolver are never appended to them.
	Names []string `yaml:"names"`
	// Type is SRV, the default, A or AAAA.
	Type string `yaml:"type"`
	// Port is the port of an A or AAAA source's targets; an SRV record
	// carries its own.
	Port int `yaml:"port"`
	// Server, host:port, is asked instead of the system's nameservers.
	Server          string   `yaml:"server"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Timeout         Duration `yaml:"timeout"`
}

// DiscoverySource is a source of discovered targets: exactly one of its
// kinds, with the keys every source has.
type DiscoverySource struct {
	// Name tells the source apart in the metrics and logs; it defaults to
	// the source's kind and its place in the list, such as http_sd_0.
	Name       string            `yaml:"name"`
	FileSD     *FileSDConfig     `yaml:"file_sd"`
	HTTPSD     *HTTPSDConfig     `yaml:"http_sd"`
	Kubernetes *KubernetesConfig `yaml:"kubernetes"`
	DNSSD      *DNSSDConfig      `yaml:"dns_sd"`
	// GCPProjects lists Google Cloud projects for gcpmonitoring collectors;
	// BACnetWhoIs, OPCUAFindServers and SolarmanScan find the devices,
	// servers and inverters' data loggers of a network for bacnet, opcua
	// and solarmanv5 collectors.
	// GCPShards writes out the shards of projects those collectors read, and
	// KafkaShards those of the clusters kafka collectors do.
	GCPProjects      *GCPProjectsConfig      `yaml:"gcp_projects"`
	GCPShards        *GCPShardsConfig        `yaml:"gcp_shards"`
	KafkaShards      *KafkaShardsConfig      `yaml:"kafka_shards"`
	BACnetWhoIs      *BACnetWhoIsConfig      `yaml:"bacnet_who_is"`
	OPCUAFindServers *OPCUAFindServersConfig `yaml:"opcua_find_servers"`
	SolarmanScan     *SolarmanScanConfig     `yaml:"solarman_scan"`
	// Labels sets a label of each discovered target to the value of one of
	// the source's own labels, keyed by the label set. The source label can
	// be a meta label such as __meta_kubernetes_namespace, which would
	// otherwise not reach a static target, or a group label under another
	// name.
	Labels map[string]string `yaml:"labels"`
	// MaxTargets bounds the targets one answer may hold; an answer with
	// more is refused as a failure. 0 takes the default.
	MaxTargets int `yaml:"max_targets"`
	// Role is a kubernetes observer's, read from its kubernetes block: what
	// it lists, pod, endpointslice, service or node. A source has none.
	Role string `yaml:"-" json:"role,omitempty"`
}

// FileSDConfig reads Prometheus file_sd files: JSON (.json) or YAML (.yml,
// .yaml) lists of target groups.
type FileSDConfig struct {
	// Files are paths or patterns, relative to the directory of the file
	// that names them; a pattern matching nothing gives no targets.
	Files           []string `yaml:"files"`
	RefreshInterval Duration `yaml:"refresh_interval"`
}

// HTTPSDConfig asks a URL for target groups as Prometheus's HTTP service
// discovery does.
type HTTPSDConfig struct {
	URL             string   `yaml:"url"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Timeout         Duration `yaml:"timeout"`
	// BearerTokenFile holds a token sent as Authorization: Bearer, read
	// again at every refresh so a rotated token is used.
	BearerTokenFile string    `yaml:"bearer_token_file"`
	TLS             TLSConfig `yaml:"tls"`
}

// ObserverKubernetesConfig is a kubernetes observer: a kubernetes source's
// keys, and the role it lists, pod, endpointslice (the default), service or
// node. Its port is not read: an endpoint carries every port.
type ObserverKubernetesConfig struct {
	KubernetesConfig `yaml:",inline"`
	Role             string `yaml:"role"`
}

// KubernetesConfig lists EndpointSlices from the API server of the cluster
// the process runs in.
type KubernetesConfig struct {
	// Namespaces are listed one by one; none lists the pod's own.
	Namespaces []string `yaml:"namespaces"`
	// AllNamespaces lists the EndpointSlices of every namespace, which
	// needs a ClusterRole.
	AllNamespaces bool `yaml:"all_namespaces"`
	// LabelSelector is sent as written, a Kubernetes label selector.
	LabelSelector string `yaml:"label_selector"`
	// Port is the endpoint port each target is at, by its name or number.
	// An observer sets none: its endpoints carry every port.
	Port string `yaml:"port"`
	// IncludeNotReady takes the endpoints that are not ready too.
	IncludeNotReady bool `yaml:"include_not_ready"`
	// AddressType is the addressType of the EndpointSlices taken: IPv4 (the
	// default), IPv6, or any, which takes FQDN slices too. A dual-stack
	// Service has a slice of each family, so taking both would give each pod
	// twice.
	AddressType     string   `yaml:"address_type"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Timeout         Duration `yaml:"timeout"`
}

// GCPProjectsConfig lists Google Cloud projects with Resource Manager's
// projects.search.
type GCPProjectsConfig struct {
	// Parents are folders/<number> and organizations/<number>, whose
	// direct children are listed; none lists every project the account
	// may see.
	Parents []string `yaml:"parents"`
	// Query is more of projects.search's query, ANDed with the parents
	// and state:ACTIVE, such as labels.env:prod.
	Query           string   `yaml:"query"`
	CredentialsFile string   `yaml:"credentials_file"`
	APIURL          string   `yaml:"api_url"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Timeout         Duration `yaml:"timeout"`
}

// GCPShardsConfig splits each of its targets into shards, each a target of
// its own, for gcpmonitoring collectors. It asks nothing.
type GCPShardsConfig struct {
	// Targets are projects/<id>, folders/<number> and
	// organizations/<number>, such as regional scoping projects.
	Targets []string `yaml:"targets"`
	// Shards is how many shards each target is split into.
	Shards int `yaml:"shards"`
}

// KafkaShardsConfig splits each of its clusters into shards, each a target
// of its own, for kafka collectors. It asks nothing.
type KafkaShardsConfig struct {
	// Targets are a broker of each cluster, as a target names it:
	// host, host:port or tls://host:port.
	Targets []string `yaml:"targets"`
	// Shards is how many shards each cluster is split into.
	Shards int `yaml:"shards"`
}

// BACnetWhoIsConfig finds BACnet devices with a Who-Is broadcast.
type BACnetWhoIsConfig struct {
	// Broadcast is where the Who-Is is sent: the network's broadcast
	// address, such as 192.168.10.255, port 47808 when it names none.
	Broadcast string `yaml:"broadcast"`
	// Listen is the address the I-Am come to: 0.0.0.0:47808 unless set,
	// as many devices answer to BACnet's port whatever the Who-Is came
	// from.
	Listen string `yaml:"listen"`
	// Global asks the devices of every network, through the routers, as
	// well as the local ones.
	Global bool `yaml:"global"`
	// Wait is how long the I-Am are taken, 3s unless set.
	Wait            Duration `yaml:"wait"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Timeout         Duration `yaml:"timeout"`
}

// OPCUAFindServersConfig asks an OPC UA discovery server for its servers.
type OPCUAFindServersConfig struct {
	// URL is the discovery server's endpoint, opc.tcp://host:port.
	URL             string   `yaml:"url"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Timeout         Duration `yaml:"timeout"`
}

// SolarmanScanConfig finds inverters' Solarman data loggers with their own
// broadcast scan.
type SolarmanScanConfig struct {
	// Broadcast is where the scan is sent: the network's broadcast
	// address, such as 192.168.1.255, port 48899 when it names none.
	Broadcast string `yaml:"broadcast"`
	// Wait is how long the answers are taken, 3s unless set.
	Wait            Duration `yaml:"wait"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Timeout         Duration `yaml:"timeout"`
}

// DiscoveredEntry is a discovered_targets entry as the exporter reads it.
type DiscoveredEntry struct {
	// Name begins the name of every target it makes, <name>_<address>.
	Name string
	// Template makes a target of each discovered address; "" takes the
	// address as it is.
	Template string
	Sources  []DiscoverySource
	// Keys are the entry's other keys and their values, each target's own,
	// and Head the file's top-level keys but targets, those it is read
	// with, each a YAML mapping as text. Sample is the entry loaded as a
	// target at a sample address, which the checks against the
	// configuration read.
	Keys, Head string
	Sample     StaticTarget
}
