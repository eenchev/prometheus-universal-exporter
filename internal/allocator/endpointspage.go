package allocator

import (
	"bytes"
	"html/template"
	"net/http"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// EndpointsPath is the endpoints page, linked under Help in the sidebar of
// every page: what each endpoint of the allocator does, for a person, for
// Prometheus, for the exporters and for the other allocator instances.
const EndpointsPath = "/endpoints"

// endpointsPageData is what the endpoints page shows: the frame, and the
// paths as the allocator serves them.
type endpointsPageData struct {
	pageFrame
	StatusPath, HeartbeatPath, ViewsPath, BundlePath, SDPathPrefix, OwnersPath, PeerPath, VotePath, SnapshotPath string
}

var endpointsTemplate = template.Must(template.New("endpoints").Parse(statusPageFile("endpoints.html")))

func (a *Allocator) serveEndpointsPage(w http.ResponseWriter, r *http.Request) {
	s := a.Status()
	data := endpointsPageData{
		pageFrame:  pageFrame{Version: s.Instance.Version, Revision: s.Instance.Revision, Docs: statusDocs, JSON: StatusPath[1:], Endpoints: true, Views: a.shownViews()},
		StatusPath: StatusPath, HeartbeatPath: allocapi.HeartbeatPath, ViewsPath: allocapi.ViewsPath, BundlePath: allocapi.BundlePath,
		SDPathPrefix: allocapi.SDPathPrefix, OwnersPath: allocapi.OwnersPath, PeerPath: PeerPath, VotePath: VotePath, SnapshotPath: SnapshotPath,
	}
	data.Role, data.RoleEvery = a.pageRole()
	var body bytes.Buffer
	if err := endpointsTemplate.Execute(&body, data); err != nil {
		a.logger.Error("rendering the endpoints page failed", "error", err)
		http.Error(w, "the page could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", pagekit.Policy)
	writeCompressed(w, r, body.Bytes())
}
