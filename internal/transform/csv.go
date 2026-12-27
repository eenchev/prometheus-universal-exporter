package transform

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The csv transform: a rule's column of each row, the row's labels, and
// how a column the response lacks is told.

// csvRow is a decoded CSV row as a mapping of column to value: by header
// name, or, with decoder.csv.header false, by column number from 1, as the
// rules name them then.
func csvRow(raw any) map[string]any {
	switch row := raw.(type) {
	case map[string]any:
		return row
	case []any:
		out := make(map[string]any, len(row))
		for i, value := range row {
			out[strconv.Itoa(i+1)] = value
		}
		return out
	}
	return nil
}

// csvRowView is a row of a csv transform's input: row at of the csv
// decoder's rows, or m, a row a pre-script left as csvRow reads it, nil when
// it is neither a dict nor a list.
type csvRowView struct {
	m     map[string]any
	table *decode.CSVRows
	at    int
}

// csvRowAt is row at of the decoder's rows, table, or of rows, those a
// pre-script left.
func csvRowAt(rows []any, table *decode.CSVRows, at int) csvRowView {
	if table != nil {
		return csvRowView{table: table, at: at}
	}
	return csvRowView{m: csvRow(rows[at])}
}

// cell is the row's value in column, and whether the row has the column.
func (v csvRowView) cell(column string) (csvValue, bool) {
	if v.table != nil {
		text, ok := v.table.Cell(v.at, column)
		return csvValue{text: text, isText: true}, ok
	}
	value, ok := v.m[column]
	return csvValue{value: value}, ok
}

// csvValue is a cell: text, as the csv decoder reads every cell, or a value
// of any type that a pre-script left. Text is kept as text and read the way
// the other transforms read text (ruleTextValue). That way, reading a cell
// does not copy its string's header to the heap as a value of any type.
type csvValue struct {
	value  any
	text   string
	isText bool
}

// blank reports whether the cell holds nothing: blanks, or None.
func (v csvValue) blank() bool {
	if v.isText {
		return isBlank(v.text)
	}
	return blankValue(v.value)
}

// none reports whether the cell is None, which leaves a label out.
func (v csvValue) none() bool { return !v.isText && v.value == nil }

// number is the cell as a rule's value.
func (v csvValue) number(rule model.MetricRule) (float64, error) {
	if v.isText {
		return ruleTextValue(rule, v.text)
	}
	return ruleValue(rule, v.value)
}

// label is the cell as a label's value.
func (v csvValue) label() (string, error) {
	if v.isText {
		return v.text, nil
	}
	return labelText(v.value)
}

// csvNotRows is the failure of a csv transform that was given something
// other than rows. It says what it was given and by whom. The csv decoder
// gives rows whatever the body holds, and a response read by another decoder
// is refused before it gets here (validateTransformInput). So on a scrape
// the cause is a pre-script that left something else in data. The message
// said `CSV transform requires a header-based CSV response`, which blamed
// the response. It is marked as the script's failure, as is what a
// pre-script of a css or xpath transform leaves that is not markup
// (applyPreScript).
func csvNotRows(c *model.Collector, data any) error {
	if strings.TrimSpace(c.Transform.PreScript) != "" {
		return model.MarkError(fmt.Errorf("python pre-script of a csv transform left data as %s; it must leave a list of rows, each row a dict by column name or a list by column number", showScriptValue(data)), model.ErrScriptFailed)
	}
	return fmt.Errorf("csv transform reads the rows the csv decoder gives, and the decoded response is %s; set decoder.type to csv", model.ShowValue(data))
}

// csvNotARow is the failure of a csv transform at a row (counted from 1)
// that is neither a dict nor a list, as a pre-script may leave. Every
// column of such a row was missing, as if the response lacked them. A
// pre-script's row is marked as the script's failure, as in csvNotRows.
func csvNotARow(c *model.Collector, number int, row any) error {
	if strings.TrimSpace(c.Transform.PreScript) != "" {
		return model.MarkError(model.Errorf("python pre-script of a csv transform left row %d as %s; a row must be a dict by column name or a list by column number", model.Position(number), showScriptValue(row)), model.ErrScriptFailed)
	}
	return model.Errorf("csv transform reads rows that are a mapping by column name or a list by column number, and row %d of the decoded response is %s", model.Position(number), model.ShowValue(row))
}

// csvColumnsShown is how many of a response's column names an error lists.
const csvColumnsShown = 12

// csvColumns answers whether the rows of one response have a column. This
// tells a column the response does not have apart from an empty cell. The
// first is a rule naming something that is not there (a header in another
// case, or split by another delimiter) and reads the same on every scrape.
// The second comes from the data. A response has a column when any row has
// it. With a header row, every row has every column the header names, and a
// short row has the ones it lacks as empty. Without one, a row has the
// columns up to its own length. Rows a pre-script left have the keys it
// gave each.
//
// Nothing is looked for until a row lacks a column a rule names. Then the
// rows are gone through once for that column and the answer is kept.
type csvColumns struct {
	rows []any
	// table is the rows the csv decoder gave, which rows then is not.
	table *decode.CSVRows
	// columns is the columns a sql statement returned, which its rows
	// leave out where they are NULL, all of them for a column NULL in
	// every row.
	columns []string
	// has is whether the response has a column, for each one asked after;
	// absent the error of each that it does not have.
	has    map[string]bool
	absent map[string]csvAbsentColumn
	// shown is the response's columns as an error states them. It is made
	// when an error first needs it, from the names (of the rows read by name,
	// in order) and the numbers (what the rows read by number have). listed
	// reports that those two were gathered.
	shown    string
	names    []string
	numbered string
	listed   bool
}

// csvAbsentColumn is the error of a column no row has: as a label's failure
// has it, and marked as the missing value it is of a rule that reads its
// value from the column.
type csvAbsentColumn struct{ err, missing error }

// inResponse reports whether any row has the column.
func (k *csvColumns) inResponse(column string) bool {
	if has, asked := k.has[column]; asked {
		return has
	}
	// A row without a header row has its columns by number, from 1, written
	// as the transform names them (csvRow).
	number := 0
	if n, err := strconv.Atoi(column); err == nil && n > 0 && strconv.Itoa(n) == column {
		number = n
	}
	has := k.table != nil && k.table.Has(column)
	for _, raw := range k.rows {
		switch row := raw.(type) {
		case map[string]any:
			_, has = row[column]
		case []any:
			has = number > 0 && number <= len(row)
		}
		if has {
			break
		}
	}
	// A sql statement's column NULL in every row is in no row.
	has = has || slices.Contains(k.columns, column)
	if k.has == nil {
		k.has = map[string]bool{}
	}
	k.has[column] = has
	return has
}

// notInResponse is the error of a column no row has, which names the columns
// the rows do have: one error for each column, however many rows ask.
func (k *csvColumns) notInResponse(column string) csvAbsentColumn {
	if absent, made := k.absent[column]; made {
		return absent
	}
	err := fmt.Errorf("CSV column %q is not in the response, %s", column, k.describe(column))
	absent := csvAbsentColumn{err: err, missing: model.MarkError(err, model.ErrMissingValue)}
	if k.absent == nil {
		k.absent = map[string]csvAbsentColumn{}
	}
	k.absent[column] = absent
	return absent
}

// describe says which columns the rows have, for a rule that asked for
// column: the names of rows read by name (the first csvColumnsShown of
// them), and how many columns the longest row read by number has. The names
// are in order, except that names equal to column apart from letter case or
// surrounding blanks come first. The list is cut, and in a wide table the
// name that shows what is wrong (used, for a rule that names Used) could be
// among those left out. The rows are gone through once, and the text of a
// column without such a name is made once.
func (k *csvColumns) describe(column string) string {
	if !k.listed {
		named, longest := map[string]struct{}{}, 0
		for _, name := range k.columns {
			named[name] = struct{}{}
			k.names = append(k.names, name)
		}
		if k.table != nil {
			// The rows of a header have the columns it names, and the
			// longest of those without one the columns read by number.
			for _, column := range k.table.Columns() {
				k.names = append(k.names, column.Name)
			}
			if !k.table.Named() {
				longest = k.table.Longest()
			}
		}
		for _, raw := range k.rows {
			switch row := raw.(type) {
			case map[string]any:
				for name := range row {
					if _, seen := named[name]; !seen {
						named[name] = struct{}{}
						k.names = append(k.names, name)
					}
				}
			case []any:
				longest = max(longest, len(row))
			}
		}
		slices.Sort(k.names)
		switch {
		case longest == 1:
			k.numbered = "longest row has 1 column, read by number as 1"
		case longest > 1:
			k.numbered = fmt.Sprintf("longest row has %d columns, read by number from 1 to %d", longest, longest)
		}
		k.listed = true
	}
	for _, name := range k.names {
		if csvNearColumn(name, column) {
			return csvColumnsText(k.names, k.numbered, column)
		}
	}
	if k.shown == "" {
		k.shown = csvColumnsText(k.names, k.numbered, column)
	}
	return k.shown
}

// csvNearColumn reports whether name is column but for the case of its
// letters and the blanks around it.
func csvNearColumn(name, column string) bool {
	return strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(column))
}

// csvColumnsText puts a response's columns into words: the first
// csvColumnsShown of names, those near column first (csvNearColumn), and
// numbered, what its rows read by number have.
func csvColumnsText(names []string, numbered, column string) string {
	if len(names) == 0 {
		if numbered == "" {
			return "which has no columns"
		}
		return "whose " + numbered
	}
	var text strings.Builder
	text.WriteString("whose columns are ")
	if len(names) == 1 {
		text.Reset()
		text.WriteString("whose only column is ")
	}
	shown := 0
	for _, near := range []bool{true, false} {
		for _, name := range names {
			if shown == csvColumnsShown {
				break
			}
			if csvNearColumn(name, column) != near {
				continue
			}
			if shown > 0 {
				text.WriteString(", ")
			}
			text.WriteString(model.QuoteValue(name))
			shown++
		}
	}
	if more := len(names) - csvColumnsShown; more > 0 {
		fmt.Fprintf(&text, " and %d more", more)
	}
	if numbered != "" {
		text.WriteString(", and whose ")
		text.WriteString(numbered)
	}
	text.WriteString("; column names are matched exactly")
	return text.String()
}

// transformCSVColumns maps the rows of a CSV document, or of a sql statement
// with columns: a column of them that no row has, NULL in every row, is in
// the response, and reads as a column NULL in some rows reads in those.
func transformCSVColumns(ctx context.Context, data any, columns []string, rules []model.MetricRule, c *model.Collector) (*model.MetricSet, error) {
	// The csv decoder's rows (decode.CSVRows), or those a pre-script left,
	// which are a list of dicts and lists.
	table, decoded := data.(*decode.CSVRows)
	rows, ok := data.([]any)
	if !ok && !decoded {
		return nil, csvNotRows(c, data)
	}
	count := len(rows)
	if decoded {
		count = table.Len()
	}
	out := &model.MetricSet{}
	if count == 0 {
		if err := csvWithoutRows(ctx, out, rules, c); err != nil {
			return nil, err
		}
	}
	var parts csvParts
	if count > 0 {
		first := csvRowView{table: table}
		named := decoded && table.Named()
		if !decoded {
			first.m, named = rows[0].(map[string]any)
		}
		parts = makeCSVParts(ctx, out, rules, first, named, count)
	}
	responseColumns := csvColumns{rows: rows, table: table, columns: columns}
	// unreadable is the rules that have failed for a label whose column the
	// response does not have, which fail once and make no series.
	var unreadable []bool
	for at := range count {
		if ctx.Err() != nil {
			return nil, interruptedAt(ctx, "")
		}
		row := csvRowAt(rows, table, at)
		if row.m == nil && !decoded {
			if _, named := rows[at].(map[string]any); !named {
				return nil, csvNotARow(c, at+1, rows[at])
			}
		}
		for r := range rules {
			if unreadable != nil && unreadable[r] {
				continue
			}
			series, made, labelUnreadable, err := csvCellSeries(ctx, out, row, at, &rules[r], c, &responseColumns)
			if labelUnreadable {
				if unreadable == nil {
					unreadable = make([]bool, len(rules))
				}
				unreadable[r] = true
			}
			if err != nil {
				return nil, err
			}
			if made && !parts.place(out, r, series) {
				out.Metrics = append(out.Metrics, series)
			}
		}
	}
	parts.close(out)
	return noSeriesIsNil(out), nil
}

// csvWithoutRows applies rules to a response without rows. It has no value
// for any rule, like a regex that matched no text or a jq items expression
// that selected nothing. A required rule is missing its value, and its error
// mode decides, instead of the scrape passing with nothing.
func csvWithoutRows(ctx context.Context, out *model.MetricSet, rules []model.MetricRule, c *model.Collector) error {
	for _, rule := range rules {
		// No rows is an empty list to a histogram rule, which it counts as
		// nothing.
		if rule.Histogram != nil {
			if err := emptyHistogram(ctx, out, &rule); err != nil {
				return err
			}
			continue
		}
		if !requiredRule(rule, c) {
			continue
		}
		missing := model.MarkError(fmt.Errorf("CSV column %q is missing: the response has no rows", rule.Expression), model.ErrMissingValue)
		if handleMetricError(ctx, c, rule, missing) {
			continue
		}
		return ruleFailure(c, rule, missing)
	}
	return nil
}

// csvParts is the room made for the series of a csv response, rule by rule.
//
// The rows are read one after another, each by every rule, so the row order
// decides what fails first, what is logged and where the series limit stops.
// The series are kept rule by rule, though, each rule's in row order: the
// exposition formats want a metric's series together, and a set that has
// them apart costs the writer a second pass on every probe (appendMetricSet
// in internal/exporter). So with several rules, each rule with a column gets
// a part of the room, as long as the rows are many, one part after another
// in rule order. next[r] is where rule r's next series goes, and ends[r] is
// where its part ends. Afterwards the parts are closed up over what the rows
// left empty. If the parts do not fit within the series limit, there are
// none. A rule without a part, whose column only a later row has (as a
// pre-script may leave them), adds its series after the parts. Both cases
// leave the series in row order, as a single rule has them anyway.
type csvParts struct {
	next, ends []int
	// size is the room the parts take, 0 when there are none.
	size int
}

// makeCSVParts makes room in out for a series of every row for each rule
// whose column the response has. For rows read by header name (named), the
// first row tells which.
func makeCSVParts(ctx context.Context, out *model.MetricSet, rules []model.MetricRule, first csvRowView, named bool, count int) csvParts {
	columns := len(rules)
	if named {
		columns = 0
		for i := range rules {
			if _, exists := first.cell(rules[i].Expression); exists {
				columns++
			}
		}
	}
	// A histogram rule makes a series of each set of labels, not of each
	// row, and has no part: its series are added after the parts.
	for i := range rules {
		if rules[i].Histogram != nil {
			if _, exists := first.cell(rules[i].Expression); exists || !named {
				columns--
			}
		}
	}
	room := seriesRoom(ctx)
	if len(rules) <= 1 || columns <= 0 || (room >= 0 && room < count*columns) {
		out.Metrics = growSeries(ctx, out.Metrics, count*columns)
		return csvParts{}
	}
	p := csvParts{size: count * columns, next: make([]int, len(rules)), ends: make([]int, len(rules))}
	out.Metrics = make([]model.Metric, p.size)
	at := 0
	for i := range rules {
		p.next[i] = at
		if _, exists := first.cell(rules[i].Expression); (exists || !named) && rules[i].Histogram == nil {
			at += count
		}
		p.ends[i] = at
	}
	return p
}

// place puts series in rule r's part, and says whether it had room there.
func (p *csvParts) place(out *model.MetricSet, r int, series model.Metric) bool {
	if p.size == 0 || p.next[r] >= p.ends[r] {
		return false
	}
	out.Metrics[p.next[r]] = series
	p.next[r]++
	return true
}

// close closes the parts up: each part's series move down to where the part
// before it ended, then the series added after the parts, and what is left
// over is cleared, so that it keeps no labels alive.
func (p *csvParts) close(out *model.MetricSet) {
	if p.size == 0 {
		return
	}
	filled, start := 0, 0
	for r := range p.next {
		if filled != start {
			copy(out.Metrics[filled:], out.Metrics[start:p.next[r]])
		}
		filled += p.next[r] - start
		start = p.ends[r]
	}
	if filled < p.size {
		filled += copy(out.Metrics[filled:], out.Metrics[p.size:])
		clear(out.Metrics[filled:])
		out.Metrics = out.Metrics[:filled]
	}
}

// csvCellSeries is what rule makes of the row at index at: its series, when
// made says it makes one. It makes none for a cell it may leave empty, or
// as a histogram rule, whose value it observes. Its error fails the
// transform.
// labelUnreadable says the rule failed for a label whose column the response
// does not have, which fails once and makes no more series.
func csvCellSeries(ctx context.Context, out *model.MetricSet, row csvRowView, at int, rule *model.MetricRule, c *model.Collector, responseColumns *csvColumns) (series model.Metric, made, labelUnreadable bool, err error) {
	value, exists := row.cell(rule.Expression)
	if !exists || value.blank() {
		if !requiredRule(*rule, c) {
			return model.Metric{}, false, false, nil
		}
		// A column no row has, or a cell that is empty in this row, the
		// header's line not counted among the rows.
		var missing error
		if !exists && !responseColumns.inResponse(rule.Expression) {
			missing = responseColumns.notInResponse(rule.Expression).missing
		} else {
			missing = model.MarkError(model.Errorf("CSV column %q is empty in row %d", rule.Expression, model.Position(at+1)), model.ErrMissingValue)
		}
		return model.Metric{}, false, false, csvRuleError(ctx, c, rule, missing, missing)
	}
	n, err := value.number(*rule)
	if err != nil {
		return model.Metric{}, false, false, csvRuleError(ctx, c, rule, err, fmt.Errorf("metric %q: %w", rule.Name, err))
	}
	labels, labelUnreadable, labelErr := csvRowLabels(row, rule, responseColumns)
	if labelErr != nil {
		return model.Metric{}, false, labelUnreadable, csvRuleError(ctx, c, rule, labelErr, labelErr)
	}
	if missing := missingRequiredLabel(*rule, labels); missing != nil {
		return model.Metric{}, false, false, csvRuleError(ctx, c, rule, missing, missing)
	}
	if rule.Histogram != nil {
		return model.Metric{}, false, false, observeValue(ctx, out, rule, n, labels)
	}
	if err := takeSeries(ctx, rule.Name); err != nil {
		return model.Metric{}, false, false, err
	}
	return model.Metric{Name: rule.Name, Help: rule.Description, Type: rule.Type, Value: n, Labels: labels}, true, false, nil
}

// csvRuleError is nil when rule's error mode carries on past err, and
// otherwise the rule's failure with failure.
func csvRuleError(ctx context.Context, c *model.Collector, rule *model.MetricRule, err, failure error) error {
	if handleMetricError(ctx, c, *rule, err) {
		return nil
	}
	return ruleFailure(c, *rule, failure)
}

// csvRowLabels are the labels rule gives its series of row. labelUnreadable
// says a label's column is not in the response.
func csvRowLabels(row csvRowView, rule *model.MetricRule, responseColumns *csvColumns) (labels map[string]string, labelUnreadable bool, err error) {
	labels = make(map[string]string, len(rule.Labels))
	for _, label := range rule.Labels {
		if label.Static() {
			labels[label.Name] = label.Value
		} else if labelValue, exists := row.cell(label.Expression); exists && !labelValue.none() {
			// A pre-script may leave numbers and None in a row: a number is
			// written as the other transforms write one, and None leaves the
			// label out.
			text, err := labelValue.label()
			if err != nil {
				return nil, false, fmt.Errorf("metric %q label %q %w", rule.Name, label.Name, err)
			}
			labels[label.Name] = text
		} else if !exists && !responseColumns.inResponse(label.Expression) {
			// A column no row has is the rule's failure, once for the
			// response, as an unreadable label is in the xpath transform
			// (unreadableXPathLabel). It is not a label silently left off
			// every series. An empty cell leaves the label off.
			return nil, true, fmt.Errorf("metric %q label %q: %w", rule.Name, label.Name, responseColumns.notInResponse(label.Expression).err)
		}
	}
	return labels, false, nil
}
