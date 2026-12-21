package exporter

// The debug page (debugpage.go) shows:
//
//   - a collector: the playground (one written in an editor) or one chosen
//     from the configuration in force;
//   - the response it is run on: pasted, or at --web.debug=full a target
//     fetched through a configured collector, or a static target's scrape;
//   - what the run gave: the series a probe would answer, as a table and as
//     text, and with OTLP on, what the next export would send of them; the
//     requests, the response, the stages, the metric lint's advice, the log
//     lines and the whole debug report.
//
// It runs only when Run is pressed, and a run cancels the one before it.
// The collectors page links each collector here as ?collector=<name>, with
// &target=<target> at full, and the page starts from what the link names.
// At full, ?static_target=<name> opens it on that static target, with its
// collector chosen.

type debugPage struct {
	// Chrome is the bar at the top of the page (pagechrome.go).
	Chrome pageChrome
	// Full offers fetching a target and scraping a static target,
	// --web.debug=full.
	Full bool
	// Collectors are the configured collectors, which can be run by name.
	Collectors []debugPageCollector
	// ProbeTimeoutSeconds is the timeout a run starts with, sent as the
	// scrape timeout Prometheus would send, and MaxTimeoutSeconds the most
	// it may be (pageTimeouts).
	ProbeTimeoutSeconds, MaxTimeoutSeconds float64
	Example, ExampleBody                   string
	// Chosen is the configured collector named in the page's address, which
	// the page opens with. ChosenYAML is that collector as the page shows it
	// (debugcollector.go). ChosenCopy is what Edit a copy puts in the
	// playground instead, and ChosenCopyNote is what the page says about it
	// (debugcopy.go).
	Chosen, ChosenYAML         string
	ChosenCopy, ChosenCopyNote string
	// StaticTargets are the static targets scraped through Chosen, which
	// the page offers to scrape, StaticTarget the one the page's address
	// names, and StaticNote why none is offered, at full.
	StaticTargets []debugStaticTarget
	StaticTarget  string
	StaticNote    string
	// StaticElsewhere are the static targets of Chosen that other
	// exporters scrape, in allocator mode (debugelsewhere.go).
	StaticElsewhere *debugElsewhere
	// Forms are what the page asks a run of each collector to fill, and
	// Form that of the collector it opens with: Chosen, or the playground.
	Forms debugForms
	Form  debugForm
	// BasicAuth is whether the exporter asks for web.basic_auth, which the
	// probe's Copy as says to give.
	BasicAuth bool
	// Dangerous is --web.debug.dangerous: the playground runs Python, names
	// the server's files and probes a target with its own request.
	Dangerous bool
	// OTLP offers the OTLP tab, with otlp.enabled, OTLPLogs its log
	// records, with otlp.logs on too, and OTLPTraces its spans, with
	// otlp.traces on (debugotlp.go).
	OTLP, OTLPLogs, OTLPTraces bool
}

// debugForms are the forms of the playground, of a playground of each
// request type the build has, by its name, and of each configured
// collector by name (debugForm), which the page's script reads.
type debugForms struct {
	Playground debugForm            `json:"playground"`
	Types      map[string]debugForm `json:"types"`
	Collectors map[string]debugForm `json:"collectors"`
}

// debugExample and debugExampleBody are what the page starts with: a
// collector and a response it reads.
const debugExample = `name: example
request:
  type: http
decoder:
  type: json
transform:
  type: jq
metrics:
  - name: room_temperature_celsius
    description: Temperature of each room
    type: gauge
    items: .rooms[]
    expression: .celsius
    labels:
      - name: room
        expression: .name
`

const debugExampleBody = `{"rooms": [{"name": "kitchen", "celsius": 21.5}, {"name": "attic", "celsius": 17}]}
`

var debugPageTemplate = pageTemplate("debug", page("debug.html"))
