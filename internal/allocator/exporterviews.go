package allocator

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// The pages of the chained collectors and of a request type, such as Google
// Cloud Monitoring's, at /?view=<name> and as JSON at StatusPath?view=<name>.
// An exporter that takes its configuration from the allocator has only its own
// share of what they show, so the leader shows every exporter's in their
// place. Each exporter posts them (allocapi.Views) when the leader's answer to
// its heartbeat asks: only the parts that changed, compressed, and the leader
// keeps them compressed until a page is asked for.

// The bounds of what a page shows: the rows of a table, the trips of a
// collector, and the exporters named one by one as having left rows out.
const (
	maxViewRows  = 2000
	maxViewTrips = 20
	maxViewNotes = 3
)

// exporterColumn is the heading of the column that names a row's exporter,
// and exporterAt its place.
const (
	exporterColumn = "Exporter"
	exporterAt     = 1
)

// ViewStatus is the answer at StatusPath?view=<name>.
type ViewStatus struct {
	// GeneratedAt is when the view was taken, RFC 3339 in UTC.
	GeneratedAt string `json:"generated_at"`
	View        string `json:"view"`
	Title       string `json:"title"`
	// Partial says the instance does not lead (a follower) and leaves
	// the members to the leader, at Leader.
	Partial bool   `json:"partial"`
	Leader  string `json:"leader,omitempty"`
	// Unreported are the members of the list that have not told theirs.
	Unreported []string `json:"unreported,omitempty"`
	// Members counts the members of the list.
	Members int `json:"members"`
	// Chains are the chained collectors, of the view "chains", and Section
	// the tables of a request type's view, a row naming its exporter.
	Chains  []ChainView          `json:"chains,omitempty"`
	Section *fetch.StatusSection `json:"section,omitempty"`
	// ChainsUnlisted counts the trips exporters left out for room.
	ChainsUnlisted int `json:"chains_unlisted,omitempty"`
}

// ChainView is a chained collector with its last trip on each exporter, those
// that failed first, by the exporter's name. More counts those left out, the
// oldest.
type ChainView struct {
	Collector string          `json:"collector"`
	Failed    bool            `json:"failed"`
	Trips     []ChainTripView `json:"trips"`
	More      int             `json:"more,omitempty"`
}

// ChainTripView is a collector's last trip on the exporter Member, whose
// status page is at StatusPage.
type ChainTripView struct {
	Member     string `json:"member"`
	StatusPage string `json:"status_page,omitempty"`
	allocapi.ChainTrip
	Age     string        `json:"-"`
	Diagram template.HTML `json:"-"`
	// Open says the page shows it without a click: the first that failed,
	// or else the latest.
	Open bool `json:"-"`
}

// viewPage is what a view's page renders. Gone says the configuration in
// force has no collector the view is about.
type viewPage struct {
	ViewStatus
	About string
	Gone  bool
}

// leadsLocked says this instance leads, as one without --peers does. Called
// under a.mu.
func (a *Allocator) leadsLocked() bool {
	p := a.peers
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.leads(a.clock.Now())
}

// viewsLocked are the views this instance shows: those of the configuration's
// collectors, while it leads. Called under a.mu.
func (a *Allocator) viewsLocked() []fetch.StatusView {
	if a.inputs == nil || len(a.inputs.views) == 0 || !a.leadsLocked() {
		return nil
	}
	return a.inputs.views
}

// shownViews are the views the sidebar links.
func (a *Allocator) shownViews() []fetch.StatusView {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.viewsLocked()
}

// askViewsLocked is what a heartbeat's reply to m asks for: the digests of the
// parts held of its views, nil when this instance shows none, which then keeps
// none. Called under a.mu.
func (a *Allocator) askViewsLocked(m *member) map[string]string {
	if len(a.viewsLocked()) == 0 {
		m.views = nil
		return nil
	}
	held := make(map[string]string, len(m.views))
	for name, part := range m.views {
		held[name] = part.Digest
	}
	return held
}

// checkViews refuses views that no exporter posts.
func checkViews(v *allocapi.Views) error {
	if v.Member == "" || v.Instance == "" || v.Sequence == 0 {
		return errors.New("the views name no member, instance and sequence")
	}
	if len(v.Parts) > allocapi.MaxViewParts {
		return fmt.Errorf("the views have %d parts; an exporter has at most %d", len(v.Parts), allocapi.MaxViewParts)
	}
	for name, part := range v.Parts {
		if len(name) > maxInstanceBytes || part.Digest == "" || len(part.Digest) > maxInstanceBytes {
			return fmt.Errorf("the part %q of the views has a name or a digest that no exporter gives", model.CutTo(name, maxInstanceBytes, true))
		}
	}
	return nil
}

func (a *Allocator) serveViews(w http.ResponseWriter, r *http.Request) {
	var v allocapi.Views
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, allocapi.MaxViewsBytes)).Decode(&v); err != nil {
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			http.Error(w, fmt.Sprintf("the views are larger than %d bytes, more than any exporter posts", tooLarge.Limit), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "the views are not a JSON object as allocapi.Views describes: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := checkViews(&v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.takeViews(&v)
	w.WriteHeader(http.StatusNoContent)
}

// takeViews keeps the views of a member. Those of another process than the
// member's, those older than the ones held, and any while this instance does
// not lead are dropped: the exporter is asked again at its next heartbeat, if
// it is to be.
func (a *Allocator) takeViews(v *allocapi.Views) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.members[v.Member]
	if m == nil || m.instance != v.Instance || v.Sequence <= m.viewsSequence || len(a.viewsLocked()) == 0 {
		return
	}
	m.viewsSequence = v.Sequence
	// A new map: a page may be reading the one before.
	views := make(map[string]allocapi.ViewPart, len(v.Parts))
	for name, part := range v.Parts {
		if len(part.Data) == 0 {
			// The part is unchanged; one that is not held after all is
			// asked for at the next heartbeat.
			held, ok := m.views[name]
			if !ok || held.Digest != part.Digest {
				continue
			}
			part = held
		}
		views[name] = part
	}
	m.views = views
}

// memberParts are the views of a member, for a page.
type memberParts struct {
	member, statusPage string
	parts              map[string]allocapi.ViewPart
}

// read reads the part name into v, and reports whether there is one.
func (p *memberParts) read(name string, v any) bool {
	part, ok := p.parts[name]
	return ok && allocapi.UnpackPart(part.Data, v) == nil
}

// View is the view name, known false when the configuration in force has no
// collector it is about and the instance leads.
func (a *Allocator) View(name string) (view ViewStatus, known bool) {
	now := a.clock.Now()
	view = ViewStatus{GeneratedAt: now.UTC().Format(time.RFC3339), View: name, Title: viewTitle(name)}
	a.mu.Lock()
	if p := a.peersStatusLocked(now); p != nil && p.Role != "leader" {
		a.mu.Unlock()
		view.Partial, view.Leader = true, p.Leader
		return view, true
	}
	in := a.inputs
	if in == nil || !slices.ContainsFunc(in.views, func(v fetch.StatusView) bool { return v.Name == name }) {
		a.mu.Unlock()
		return view, false
	}
	var members []memberParts
	list := a.membersStatusLocked(now).List
	for i := range list {
		m := a.members[list[i].ID]
		if !list[i].InList {
			continue
		}
		view.Members++
		if m == nil || m.views == nil {
			view.Unreported = append(view.Unreported, list[i].ID)
			continue
		}
		members = append(members, memberParts{list[i].ID, exporterStatus(&list[i]), m.views})
	}
	a.mu.Unlock()
	// The parts are read outside the lock, which heartbeats wait for.
	if name == statusviews.ChainsView {
		view.Chains, view.ChainsUnlisted = chainViews(in.Config.Collectors, members, now)
	} else {
		view.Section = sectionOf(name, in.Config.Collectors, members, now)
	}
	return view, true
}

// viewTitle is the title of the view name, whether or not a collector has it.
func viewTitle(name string) string {
	if name == statusviews.ChainsView {
		return statusviews.ChainsTitle
	}
	if rt := fetch.RequestTypes[name]; rt != nil && rt.StatusTitle != "" {
		return rt.StatusTitle
	}
	return "Nothing to show"
}

// chainViews are the chained collectors, in the configuration's order, with
// their last trips on the members.
func chainViews(collectors []model.Collector, members []memberParts, now time.Time) (views []ChainView, unlisted int) {
	trips := map[string][]ChainTripView{}
	for i := range members {
		var part allocapi.ChainTrips
		if !members[i].read(allocapi.ChainsPart, &part) {
			continue
		}
		unlisted += max(part.Unlisted, 0)
		for _, trip := range part.Trips {
			at, err := time.Parse(time.RFC3339, trip.At)
			if err != nil {
				continue
			}
			trips[trip.Collector] = append(trips[trip.Collector], ChainTripView{Member: members[i].member, StatusPage: members[i].statusPage, ChainTrip: trip, Age: statusviews.AgeNote(earlier(at, now), now)})
		}
	}
	for i := range collectors {
		if fetch.CollectorPolicy(&collectors[i]).Chain == nil {
			continue
		}
		view := ChainView{Collector: collectors[i].Name, Trips: trips[collectors[i].Name]}
		slices.SortFunc(view.Trips, func(x, y ChainTripView) int {
			if x.Failed != y.Failed {
				if x.Failed {
					return -1
				}
				return 1
			}
			// The times are RFC 3339 in UTC, which sort as text.
			return cmp.Or(strings.Compare(y.At, x.At), strings.Compare(x.Member, y.Member))
		})
		if n := len(view.Trips); n > maxViewTrips {
			view.Trips, view.More = view.Trips[:maxViewTrips], n-maxViewTrips
		}
		if len(view.Trips) > 0 {
			view.Trips[0].Open = true
		}
		// By name, so that a refresh does not shuffle them.
		slices.SortStableFunc(view.Trips, func(x, y ChainTripView) int {
			if x.Failed != y.Failed {
				return 0
			}
			return strings.Compare(x.Member, y.Member)
		})
		for i := range view.Trips {
			view.Trips[i].Target = keptText(view.Trips[i].Target)
			view.Trips[i].Blocks = keptBlocks(view.Trips[i].Blocks)
			view.Trips[i].Diagram = statusviews.Diagram(view.Trips[i].Blocks)
			view.Failed = view.Failed || view.Trips[i].Failed
		}
		if view.Trips == nil {
			view.Trips = []ChainTripView{}
		}
		views = append(views, view)
	}
	return views, unlisted
}

// earlier is the earlier of two moments: a trip has ended, whatever the
// exporter's clock says.
func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// The most blocks of a diagram and lines of a block that are drawn, more than
// any chain has.
const (
	maxChainBlocks = 20
	maxBlockLines  = 20
)

// keptBlocks are blocks as they are drawn. Whoever may heartbeat writes them,
// so what no exporter sends is cut, and what reads as a credential is masked.
func keptBlocks(blocks []allocapi.ChainBlock) []allocapi.ChainBlock {
	blocks = blocks[:min(len(blocks), maxChainBlocks)]
	for i := range blocks {
		b := &blocks[i]
		switch b.Class {
		case "ok", "failed", "warned", "unreached":
		default:
			b.Class = "unreached"
		}
		b.Lines = b.Lines[:min(len(b.Lines), maxBlockLines)]
		for j, line := range b.Lines {
			b.Lines[j] = keptLine(line)
		}
		b.Note = keptLine(b.Note)
	}
	return blocks
}

// maxKeptBytes bounds a text of a member, as the member does.
const maxKeptBytes = 1000

// keptText is a text of a member as a page shows it.
func keptText(text string) string {
	return model.CutTo(fetch.RedactText(text), maxKeptBytes, true)
}

func keptLine(line string) string {
	runes := []rune(fetch.RedactText(line))
	return string(runes[:min(len(runes), statusviews.LineChars)])
}

// sectionOf is the section of the request type name with the rows of every
// member. What is said of the tables is the allocator's own: a member gives
// rows alone.
func sectionOf(name string, collectors []model.Collector, members []memberParts, now time.Time) *fetch.StatusSection {
	sections := fetch.StatusSections(collectors, now)
	at := slices.IndexFunc(sections, func(s fetch.StatusSection) bool { return s.Type == name })
	if at < 0 {
		return nil
	}
	section := &sections[at]
	for i := range section.Tables {
		fillTable(name, &section.Tables[i], members, now)
	}
	return section
}

// viewRow is a table's row and the member that gave it.
type viewRow struct {
	member string
	cells  []allocapi.TableCell
}

// latestRows are rows without those of which another member has a later one,
// as when the target of a probe moved to another exporter: the one it left
// keeps its row for a day.
func latestRows(rows []viewRow, table *fetch.StatusTable) []viewRow {
	at := func(cells []allocapi.TableCell) string {
		if i := slices.IndexFunc(cells, func(c allocapi.TableCell) bool { return c.At }); i >= 0 {
			return cells[i].Text
		}
		return ""
	}
	key := func(cells []allocapi.TableCell) string {
		var b strings.Builder
		for _, i := range table.Key {
			b.WriteString(cells[i].Text + "\x00")
			if !cells[i].At {
				b.WriteString(cells[i].Note + "\x00")
			}
		}
		return b.String()
	}
	latest := map[string]viewRow{}
	for _, row := range rows {
		k := key(row.cells)
		// The times are RFC 3339 in UTC, which sort as text.
		if last, seen := latest[k]; !seen || at(row.cells) > at(last.cells) {
			latest[k] = row
		}
	}
	return slices.DeleteFunc(rows, func(row viewRow) bool { return latest[key(row.cells)].member != row.member })
}

// fillTable gives table the rows of every member, in its order.
func fillTable(requestType string, table *fetch.StatusTable, members []memberParts, now time.Time) {
	var rows []viewRow
	var notes []string
	for i := range members {
		var part allocapi.TableRows
		if !members[i].read(allocapi.TablePart(requestType, table.Name), &part) {
			continue
		}
		for _, cells := range part.Rows {
			if len(cells) == len(table.Columns) {
				rows = append(rows, viewRow{members[i].member, cells})
			}
		}
		note := keptText(part.More)
		if part.Unlisted > 0 {
			note = strings.TrimSpace(note + " " + fmt.Sprintf("%d rows are left out for room.", part.Unlisted))
		}
		if note != "" {
			notes = append(notes, members[i].member+": "+note)
		}
	}
	if table.Sum {
		rows = summed(rows)
		table.Caption += " The reads of every exporter are added up."
	}
	if len(table.Key) > 0 {
		rows = latestRows(rows, table)
	}
	if n := len(notes); n > maxViewNotes {
		notes = append(notes[:maxViewNotes], fmt.Sprintf("%d more exporters leave rows out.", n-maxViewNotes))
	}
	if n := len(rows); n > maxViewRows {
		slices.SortStableFunc(rows, func(a, b viewRow) int { return allocapi.FailingFirst(a.cells, b.cells) })
		rows = rows[:maxViewRows]
		notes = append([]string{fmt.Sprintf("%d of %d rows are shown, those that fail before others.", maxViewRows, n)}, notes...)
	}
	table.More = strings.Join(notes, " ")
	type shownRow struct {
		member string
		cells  []fetch.StatusCell
	}
	shown := make([]shownRow, len(rows))
	for i, row := range rows {
		shown[i] = shownRow{row.member, keptCells(row.cells, now)}
	}
	if table.Compare != nil {
		slices.SortStableFunc(shown, func(a, b shownRow) int { return table.Compare(a.cells, b.cells) })
	}
	table.Rows = make([][]fetch.StatusCell, len(shown))
	for i, row := range shown {
		table.Rows[i] = row.cells
		if !table.Sum {
			table.Rows[i] = slices.Insert(row.cells, exporterAt, fetch.StatusCell{Text: row.member})
		}
	}
	if !table.Sum {
		table.Columns = slices.Insert(slices.Clone(table.Columns), exporterAt, exporterColumn)
		table.Filter = strings.Replace(table.Filter, "Filter: ", "Filter: exporter, ", 1)
	}
}

// keptCells are the cells of a member's row as the page shows them, those that
// are a time with how long ago it is now.
func keptCells(cells []allocapi.TableCell, now time.Time) []fetch.StatusCell {
	out := make([]fetch.StatusCell, len(cells), len(cells)+1)
	for i, cell := range cells {
		if cell.At {
			if at, err := time.Parse(time.RFC3339, cell.Text); err == nil {
				cell.Note = statusviews.AgeNote(at, now)
			} else {
				cell.At = false
			}
		} else {
			cell.Note = keptText(cell.Note)
		}
		if !cell.At {
			cell.Text = keptText(cell.Text)
		}
		out[i] = fetch.StatusCell(cell)
	}
	return out
}

// summed are rows with those of the same first cell as one, the others' whole
// numbers added up.
func summed(rows []viewRow) []viewRow {
	var out []viewRow
	at := map[string]int{}
	for _, row := range rows {
		i, seen := at[row.cells[0].Text]
		if !seen {
			at[row.cells[0].Text] = len(out)
			out = append(out, row)
			continue
		}
		for j := 1; j < len(row.cells); j++ {
			sum, cell := &out[i].cells[j], row.cells[j]
			a, errA := strconv.ParseInt(sum.Text, 10, 64)
			b, errB := strconv.ParseInt(cell.Text, 10, 64)
			if errA == nil && errB == nil {
				sum.Text = strconv.FormatInt(a+b, 10)
			}
			sum.Bad = sum.Bad || cell.Bad
		}
	}
	return out
}

// viewPageOf is the page of the view name.
func (a *Allocator) viewPageOf(name string) *viewPage {
	view, known := a.View(name)
	page := &viewPage{ViewStatus: view, Gone: !known}
	switch {
	case view.Section != nil:
		page.About = view.Section.About + " Of every exporter, as old as its last heartbeat."
	case view.Chains != nil:
		page.About = "The last trip of each collector with request.then on each exporter, a static target's scrape or a probe, step by step: green went through, red failed or timed out, amber had failed items skipped, grey dashed was not reached. As old as the exporter's last heartbeat."
	}
	return page
}

// showView makes frame the page of the view name. A view without its
// collectors is a page that says so, answered 200, as a gone member's is. The
// JSON answers 404.
func (a *Allocator) showView(frame *pageFrame, name string) {
	frame.View = a.viewPageOf(name)
	frame.Content = frame.View
	if !frame.View.Gone {
		frame.JSON += "?" + url.Values{"view": {name}}.Encode()
	}
}

// viewContent is a view's content, which a refresh swaps in.
var viewContent = statusFile("view.html")
