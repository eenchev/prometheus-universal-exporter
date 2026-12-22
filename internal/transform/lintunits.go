package transform

// unit-suffix's reading of a metric name: which of its words are units, and
// whether it reads as a duration, a time or a size without one. Its advice
// is only as good as its guesses, so a word that is as often something else
// is read as a unit, a duration or a size only where the words beside it
// agree.

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// lintWord is a word of a metric name, lower-cased, and where it is in it.
type lintWord struct {
	text       string
	start, end int
}

// lintWords are the words of a metric name: the parts between underscores,
// and between any other characters a UTF-8 name may have.
func lintWords(name string) []lintWord {
	var out []lintWord
	start := -1
	for i, r := range name + "_" {
		word := unicode.IsLetter(r) || unicode.IsDigit(r)
		switch {
		case word && start < 0:
			start = i
		case !word && start >= 0:
			out = append(out, lintWord{strings.ToLower(name[start:i]), start, i})
			start = -1
		}
	}
	return out
}

// lintWithoutWord is name without its word w and the separator beside it.
func lintWithoutWord(name string, w lintWord) string {
	if w.end < len(name) {
		return name[:w.start] + name[w.end+1:]
	}
	return strings.TrimRight(name[:w.start], "_")
}

// lintUnit is a unit that is not a base unit: the base unit's word, the
// scale that converts a value to it, and a note on that scale.
type lintUnit struct {
	base, scale, note string
}

// The notes of units whose scale is not one number for every source.
const (
	noteBinary = " (%s where the source counts in units of 1024, as df -k and /proc/meminfo do)"
	noteBits   = " (taking it for bits, as network speeds are given)"
)

// nonBaseUnits are the units unit-suffix asks to be replaced by a base unit.
// A scale of 1 is a base unit written in short, and one of "" is a unit that
// no scale converts.
var nonBaseUnits = lintUnits(map[lintUnit][]string{
	{base: "seconds", scale: "1"}:                                                           {"s", "sec", "secs"},
	{base: "seconds", scale: "0.001"}:                                                       {"ms", "msec", "msecs", "millis", "milliseconds"},
	{base: "seconds", scale: "0.000001"}:                                                    {"us", "usec", "usecs", "micros", "microseconds"},
	{base: "seconds", scale: "0.000000001"}:                                                 {"ns", "nsec", "nsecs", "nanos", "nanoseconds"},
	{base: "seconds", scale: "60"}:                                                          {"mins", "minutes"},
	{base: "seconds", scale: "3600"}:                                                        {"hrs", "hours"},
	{base: "seconds", scale: "86400"}:                                                       {"days"},
	{base: "seconds", scale: "604800"}:                                                      {"weeks"},
	{base: "bytes", scale: "1000", note: fmt.Sprintf(noteBinary, "1024")}:                   {"kb", "kbytes", "kilobytes"},
	{base: "bytes", scale: "1000000", note: fmt.Sprintf(noteBinary, "1048576")}:             {"mb", "mbytes", "megabytes"},
	{base: "bytes", scale: "1000000000", note: fmt.Sprintf(noteBinary, "1073741824")}:       {"gb", "gbytes", "gigabytes"},
	{base: "bytes", scale: "1000000000000", note: fmt.Sprintf(noteBinary, "1099511627776")}: {"tb", "terabytes"},
	{base: "bytes", scale: "1024"}:                                                          {"kib", "kibibytes"},
	{base: "bytes", scale: "1048576"}:                                                       {"mib", "mebibytes"},
	{base: "bytes", scale: "1073741824"}:                                                    {"gib", "gibibytes"},
	{base: "bytes", scale: "1099511627776"}:                                                 {"tib", "tebibytes"},
	{base: "bytes_per_second", scale: "125", note: noteBits}:                                {"kbps"},
	{base: "bytes_per_second", scale: "125000", note: noteBits}:                             {"mbps"},
	{base: "bytes_per_second", scale: "125000000", note: noteBits}:                          {"gbps"},
	{base: "ratio", scale: "0.01"}:                                                          {"percent", "percentage", "pct"},
	{base: "celsius"}:                                                                       {"fahrenheit"},
	{base: "watts", scale: "0.001"}:                                                         {"milliwatts"},
	{base: "watts", scale: "1000"}:                                                          {"kw", "kilowatts"},
	{base: "watts", scale: "1000000"}:                                                       {"megawatts"},
	{base: "joules", scale: "3600"}:                                                         {"wh"},
	{base: "joules", scale: "3600000"}:                                                      {"kwh"},
	{base: "joules", scale: "3600000000"}:                                                   {"mwh"},
	{base: "volts", scale: "0.001"}:                                                         {"millivolts"},
	{base: "volts", scale: "1000"}:                                                          {"kilovolts"},
	{base: "amperes", scale: "0.001"}:                                                       {"milliamps", "milliamperes"},
	{base: "hertz", scale: "1000"}:                                                          {"khz", "kilohertz"},
	{base: "hertz", scale: "1000000"}:                                                       {"mhz", "megahertz"},
	{base: "hertz", scale: "1000000000"}:                                                    {"ghz", "gigahertz"},
	{base: "meters", scale: "0.001"}:                                                        {"millimeters", "millimetres"},
	{base: "meters", scale: "0.01"}:                                                         {"centimeters", "centimetres"},
	{base: "meters", scale: "1000"}:                                                         {"km", "kilometers", "kilometres"},
	{base: "grams", scale: "0.001"}:                                                         {"milligrams"},
	{base: "grams", scale: "1000"}:                                                          {"kg", "kilograms"},
})

// lintUnits is a table of units by the words each is written as.
func lintUnits(byUnit map[lintUnit][]string) map[string]lintUnit {
	out := map[string]lintUnit{}
	for unit, words := range byUnit {
		for _, w := range words {
			out[w] = unit
		}
	}
	return out
}

// energyUnits are the units of a power word before a word for hours.
var energyUnits = map[string]lintUnit{
	"watt": nonBaseUnits["wh"], "watts": nonBaseUnits["wh"],
	"kilowatt": nonBaseUnits["kwh"], "kilowatts": nonBaseUnits["kwh"],
	"megawatt": nonBaseUnits["mwh"], "megawatts": nonBaseUnits["mwh"],
}

var (
	// ambiguousUnits are the units that are as often other words (a region,
	// a namespace, a plural's s), and are read as units only as the last
	// word of a name that reads as a duration.
	ambiguousUnits = []string{"us", "ns", "s"}
	// longTimeUnits are read as units before a name's last words only in a
	// name that reads as a duration, and are a window, not a unit, after a
	// number or a word of windowWords: errors_last_24_hours.
	longTimeUnits = []string{"mins", "minutes", "hrs", "hours", "days", "weeks"}
	windowWords   = []string{"last", "past", "per", "every"}
	// otherUnits are the words of a name that says its unit, or that it
	// has none, so that it is missing none.
	otherUnits = []string{
		"seconds", "bytes", "bits", "ratio", "celsius", "kelvin", "volts", "amperes", "amps", "hours",
		"joules", "grams", "meters", "metres", "watts", "hertz", "rpm", "decibels", "pascals", "pages", "blocks",
	}
)

var (
	// durationWords make a name read as a duration, wherever they are in
	// it, unless its last word counts or names a state. "timeout" is not
	// among them, since it more often counts timeouts than measures one,
	// and neither is "times", which counts.
	durationWords = []string{"duration", "latency", "elapsed", "uptime", "downtime", "rtt"}
	// weakDurationWords do so only at a name's end, before qualifiers, or
	// before one of spanWords: request_time_max and time_to_first_byte, not
	// time_zone or age_group.
	weakDurationWords = []string{"age", "time", "runtime", "lifetime", "delay", "jitter"}
	spanWords         = []string{"to", "since", "until", "spent", "taken", "left", "remaining"}
	// sizeWords make a name read as a size in bytes at its end or before
	// qualifiers, and storageWords only before one of sizeQualifiers.
	// "size" is not among them, since queue_size, pool_size and batch_size
	// count items, not bytes.
	sizeWords      = []string{"memory", "heap"}
	storageWords   = []string{"disk", "filesystem", "swap", "storage"}
	sizeQualifiers = []string{"used", "usage", "free", "available", "capacity", "size"}
	// qualifiers say which value of a quantity a name is of.
	qualifiers = append([]string{
		"avg", "average", "mean", "median", "min", "minimum", "max", "maximum", "current", "last", "peak",
		"limit", "cached", "committed", "allocated", "reserved", "requested", "resident", "rss",
	}, sizeQualifiers...)
	// stateWords as a name's last word say it is not a quantity.
	stateWords = []string{"ok", "up", "enabled", "valid", "count", "info", "status", "state", "error", "alert", "bucket", "sum"}
)

// lintUnitAdvice is unit-suffix's advice on f's name, "" when it has none: a
// unit that is not a base unit, or else a name that reads as a duration, a
// time or a size without its unit. The second result is the name to give
// it, "" where the advice names more than one.
func lintUnitAdvice(f *lintFamily) (string, string) {
	words := lintWords(f.name)
	if len(words) > 1 && words[len(words)-1].text == "total" {
		words = words[:len(words)-1]
	}
	if len(words) == 0 {
		return "", ""
	}
	has := func(units ...string) bool {
		return slices.ContainsFunc(words, func(w lintWord) bool { return slices.Contains(units, w.text) })
	}
	if f.unixTime {
		if has("seconds") {
			return "", ""
		}
		name := lintPointName(f, words)
		return "the rule's time_format gives a Unix time in seconds, which the name does not say; name it " + name, name
	}
	duration := lintReadsAsDuration(words)
	if unit, at, ok := lintUnitWord(words, duration != ""); ok {
		return lintConversion(f, words, unit, at)
	}
	switch {
	case has(otherUnits...):
		return "", ""
	case f.typ != model.CounterMetricType && lintReadsAsTimestamp(words):
		name := lintPointName(f, words)
		return "the name reads as a point in time but has no unit; a point in time is a Unix time in seconds, named " + name, name
	case duration == "time" && f.typ != model.CounterMetricType && words[len(words)-1].text == "time":
		return fmt.Sprintf("the name reads as a duration or a point in time but has no unit; a duration is in seconds, named %s, and a point in time a Unix time in seconds, named %s", lintNamed(f, "seconds"), lintPointName(f, words)), ""
	case duration != "":
		name := lintNamed(f, "seconds")
		return "the name reads as a duration but has no unit; a duration is in seconds, named " + name, name
	case lintReadsAsSize(words):
		if f.typ == model.CounterMetricType {
			name := lintNamed(f, "bytes")
			return "the name reads as a size but has no unit; a size is in bytes, named " + name, name
		}
		return fmt.Sprintf("the name reads as a size but has no unit; a size is in bytes, named %s, and a share of the whole a ratio from 0 to 1, named %s", lintNamed(f, "bytes"), lintNamed(f, "ratio")), ""
	}
	return "", ""
}

// lintUnitWord finds the last word of a name that is a unit of nonBaseUnits,
// or the two of a power and hours, whose place spans both. A name's first
// word is a unit only when it is the only one: ms_teams_users.
func lintUnitWord(words []lintWord, duration bool) (lintUnit, lintWord, bool) {
	for i := len(words) - 1; i >= 0; i-- {
		w, last := words[i], i == len(words)-1
		unit, ok := nonBaseUnits[w.text]
		if !ok || (i == 0 && !last) {
			continue
		}
		if slices.Contains(ambiguousUnits, w.text) && (!last || !duration) {
			continue
		}
		if slices.Contains(longTimeUnits, w.text) {
			if !last && !duration {
				continue
			}
			if i > 0 {
				before := words[i-1]
				if energy, ok := energyUnits[before.text]; ok {
					return energy, lintWord{before.text + " " + w.text, before.start, w.end}, true
				}
				// amp_hours is no time, and has no base unit of its own.
				if strings.HasPrefix(before.text, "amp") || strings.HasPrefix(before.text, "milliamp") || lintIsNumber(before.text) || slices.Contains(windowWords, before.text) {
					continue
				}
			}
		}
		return unit, w, true
	}
	return lintUnit{}, lintWord{}, false
}

// lintConversion is the advice to convert f's values from unit, at the
// place at of its name, to its base unit, and the name to give it: the base
// unit at the end, or in place of a unit before a per, as in
// read_mb_per_second.
func lintConversion(f *lintFamily, words []lintWord, unit lintUnit, at lintWord) (string, string) {
	base := unit.base
	next := slices.IndexFunc(words, func(w lintWord) bool { return w.start > at.end-1 })
	inPlace := next >= 0 && words[next].text == "per"
	var name string
	switch {
	case inPlace:
		name = lintSuffixed(f, f.name[:at.start]+base+f.name[at.end:])
	default:
		stem := lintWithoutWord(f.name, at)
		if stem == "" || at.start == 0 {
			stem = base
		} else {
			stem = lintWithoutTotal(stem) + "_" + base
		}
		name = lintSuffixed(f, stem)
	}
	switch {
	case unit.scale == "1":
		return fmt.Sprintf("the unit %s is written %s in Prometheus names; name it %s", at.text, base, name), name
	case f.source == lintFromRatio && base == "ratio":
		return "a derived ratio is a share from 0 to 1, not a percentage; name it " + name, name
	}
	return fmt.Sprintf("the unit %s is not a base unit; Prometheus names use base units, such as seconds, bytes and ratios from 0 to 1: %s and name it %s", at.text, lintHowToConvert(f, unit), name), name
}

// lintHowToConvert says how the values of f are converted from unit, by what
// makes them.
func lintHowToConvert(f *lintFamily, unit lintUnit) string {
	if unit.scale == "" {
		return "convert the value, (F - 32) / 1.8, in the expression, the script or the target"
	}
	switch {
	case f.source == lintFromPython:
		return "multiply the value by " + unit.scale + unit.note + " in the script"
	case f.source == lintFromDerived || f.source == lintFromRatio:
		return "multiply by " + unit.scale + unit.note + " the values it is computed from"
	case f.source == lintFromPrometheus && (f.typ == model.HistogramMetricType || f.typ == model.SummaryMetricType):
		return "convert it in the target, since scale applies to plain samples only,"
	case f.source == lintFromPrometheus:
		return "convert the value with a metrics rule of scale: " + unit.scale + unit.note
	case f.scaled:
		return "multiply the rule's scale by " + unit.scale + unit.note
	}
	return "convert the value with scale: " + unit.scale + unit.note
}

// lintReadsAsDuration is the word that makes a name read as a duration, ""
// for none.
func lintReadsAsDuration(words []lintWord) string {
	last := words[len(words)-1].text
	counts := slices.Contains(stateWords, last) ||
		strings.HasSuffix(last, "s") && nonBaseUnits[last] == (lintUnit{}) && last != "rss"
	for i, w := range words {
		if slices.Contains(durationWords, w.text) && !counts {
			return w.text
		}
		if slices.Contains(weakDurationWords, w.text) && (lintOnlyQualifiers(words[i+1:]) || slices.Contains(spanWords, words[i+1].text)) {
			return w.text
		}
	}
	return ""
}

// lintReadsAsTimestamp reports whether a name reads as a point in time: a
// timestamp, or one that ends as created_at or expires_at does.
func lintReadsAsTimestamp(words []lintWord) bool {
	last := len(words) - 1
	if words[last].text == "at" && last > 0 && (strings.HasSuffix(words[last-1].text, "ed") || words[last-1].text == "expires") {
		return true
	}
	return slices.ContainsFunc(words, func(w lintWord) bool { return w.text == "timestamp" })
}

// lintReadsAsSize reports whether a name reads as a size in bytes.
func lintReadsAsSize(words []lintWord) bool {
	for i, w := range words {
		rest := words[i+1:]
		if slices.Contains(sizeWords, w.text) && lintOnlyQualifiers(rest) {
			return true
		}
		if slices.Contains(storageWords, w.text) && len(rest) > 0 && slices.Contains(sizeQualifiers, rest[0].text) && lintOnlyQualifiers(rest) {
			return true
		}
	}
	return false
}

// lintOnlyQualifiers reports whether words say only which value of a
// quantity is meant: qualifiers, percentiles such as p99, and units.
func lintOnlyQualifiers(words []lintWord) bool {
	return !slices.ContainsFunc(words, func(w lintWord) bool {
		_, unit := nonBaseUnits[w.text]
		return !unit && !slices.Contains(qualifiers, w.text) && !lintIsNumber(strings.TrimPrefix(w.text, "p"))
	})
}

func lintIsNumber(word string) bool {
	return word != "" && !strings.ContainsFunc(word, func(r rune) bool { return r < '0' || r > '9' })
}

// lintNamed is f's name with unit at its end, before a counter's _total.
func lintNamed(f *lintFamily, unit string) string {
	return lintSuffixed(f, lintWithoutTotal(f.name)+"_"+unit)
}

// lintPointName is f's name as a Unix time in seconds: a last time, at or
// date gives way to timestamp_seconds.
func lintPointName(f *lintFamily, words []lintWord) string {
	stem := lintWithoutTotal(f.name)
	last := words[len(words)-1]
	switch {
	case slices.ContainsFunc(words, func(w lintWord) bool { return w.text == "timestamp" }):
		return stem + "_seconds"
	case len(words) > 1 && slices.Contains([]string{"time", "at", "date"}, last.text):
		stem = lintWithoutWord(stem, last)
	}
	return stem + "_timestamp_seconds"
}

// lintSuffixed is the name stem with the _total that f's type wants: a
// counter's has it, a gauge's has not, and that of a type not known has it
// where f's name does.
func lintSuffixed(f *lintFamily, stem string) string {
	stem = lintWithoutTotal(stem)
	if f.typ == model.CounterMetricType || f.typ != model.GaugeMetricType && strings.HasSuffix(f.name, "_total") {
		return stem + "_total"
	}
	return stem
}

func lintWithoutTotal(name string) string { return strings.TrimSuffix(name, "_total") }
