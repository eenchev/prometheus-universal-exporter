package repository

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// pageExampleException is a collector of a request type's page that a test
// cannot load as written in every build with the type: by the type whose
// page shows it, and either the test of this package that loads it, having
// written the file it names, or the type the build also needs.
type pageExampleException struct {
	page, loadedBy, needs string
}

// pageExampleExceptions are the collectors of the request types' pages that
// TestEveryRequestTypePagesExamplesLoad leaves out, by name.
var pageExampleExceptions = map[string]pageExampleException{
	// They name descriptor files the reader has.
	"queue_stats_protoset": {page: "grpc", loadedBy: "TestGRPCDocumentationExamples"},
	"queue_stats_proto":    {page: "grpc", loadedBy: "TestGRPCDocumentationExamples"},
	// AWS_MSK_IAM signs with the AWS SDK that comes with s3file.
	"msk": {page: "kafka", needs: "s3file"},
}

// The examples of each request type's page are ones a reader can use as
// written, in a build that has the type: each collectors block, and each
// collector shown alone (a block that begins "  - name:"), loads, and each
// block of static targets loads and names collectors the page shows.
//   - A collector shown without a transform shows how its request is
//     written, and is not loaded.
//   - A block with a collector of a type the build leaves out, as the tcp
//     page's icmp neighbour, is left out with that build, and so are the
//     static targets of its collectors.
//   - So are pageExampleExceptions, each of which its page still shows, and
//     which its test still loads or a build with the type it needs.
//
// The kubernetes page's example once had a jq program YAML could not read.
func TestEveryRequestTypePagesExamplesLoad(t *testing.T) {
	pages := 0
	seen := map[string]bool{}
	for name := range fetch.RequestTypes {
		if name == "http" {
			continue
		}
		pages++
		page := "docs/" + strings.ToUpper(name) + ".md"
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			shown := &model.Config{}
			var targetBlocks []string
			left := map[string]bool{}
			for _, block := range docBlocks(t, page, "yaml") {
				switch {
				case strings.HasPrefix(block, "  - name:"):
					block = "collectors:\n" + block
				case strings.HasPrefix(block, "interval:"):
					targetBlocks = append(targetBlocks, block)
					continue
				case !strings.HasPrefix(block, "collectors:\n"):
					continue
				}
				if !strings.Contains(block, "\n    transform:") {
					continue
				}
				names := collectorNames(block)
				exception, excepted := pageExampleExceptions[names[0]]
				if excepted {
					seen[names[0]] = true
				}
				if excepted && (exception.loadedBy != "" || fetch.RequestTypes[exception.needs] == nil) || slices.ContainsFunc(requestTypesOf(block), func(typ string) bool { return fetch.RequestTypes[typ] == nil }) {
					for _, collector := range names {
						left[collector] = true
					}
					continue
				}
				cfg, err := config.Load(testutil.WriteIn(t, dir, "config.yaml", block))
				if err != nil {
					t.Errorf("%s: %v\n%s", page, err, block)
					continue
				}
				shown.Collectors = append(shown.Collectors, cfg.Collectors...)
			}
			if len(shown.Collectors) == 0 {
				t.Fatalf("%s shows no collector", page)
			}
			for _, block := range targetBlocks {
				targets, err := config.LoadStaticTargets(testutil.WriteIn(t, dir, "targets.yaml", block))
				if err == nil {
					all := len(targets.Targets)
					targets.Targets = slices.DeleteFunc(targets.Targets, func(target model.StaticTarget) bool { return left[target.Collector] })
					if all > 0 && len(targets.Targets) == 0 {
						continue
					}
					err = config.ValidateStaticTargets(targets)
				}
				if err == nil {
					err = config.ValidateStaticTargetsAgainst(targets, shown)
				}
				if err != nil {
					t.Errorf("%s: %v\n%s", page, err, block)
				}
			}
		})
	}
	if pages == 0 {
		t.Skip("the build has no request type but http, which has no page of its own")
	}
	for collector, exception := range pageExampleExceptions {
		if fetch.RequestTypes[exception.page] != nil && !seen[collector] {
			t.Errorf("pageExampleExceptions names %s, which docs/%s.md does not show", collector, strings.ToUpper(exception.page))
		}
		if exception.loadedBy != "" && !declaresTest(t, exception.loadedBy) {
			t.Errorf("pageExampleExceptions leaves %s to %s, which this package does not declare", collector, exception.loadedBy)
		}
	}
}

// The lines of a collectors block that name a collector, start a key of
// one, write its request on one line, and give its request's type.
var (
	collectorNameLine = regexp.MustCompile(`(?m)^  - name: (\S+)$`)
	collectorKeyLine  = regexp.MustCompile(`^    (\w+):`)
	inlineRequestLine = regexp.MustCompile(`^    request: \{.*\btype: (\w+)`)
	requestTypeLine   = regexp.MustCompile(`^      type: (\w+)$`)
)

// collectorNames are the names of the collectors of a collectors block.
func collectorNames(block string) []string {
	var names []string
	for _, m := range collectorNameLine.FindAllStringSubmatch(block, -1) {
		names = append(names, m[1])
	}
	return names
}

// requestTypesOf are the request types of the collectors of a collectors
// block, written under request as type: or as request: {type: ...}.
func requestTypesOf(block string) []string {
	var types []string
	key := ""
	for line := range strings.SplitSeq(block, "\n") {
		if m := collectorKeyLine.FindStringSubmatch(line); m != nil {
			key = m[1]
		}
		if m := inlineRequestLine.FindStringSubmatch(line); m != nil {
			types = append(types, m[1])
		}
		if m := requestTypeLine.FindStringSubmatch(line); m != nil && key == "request" {
			types = append(types, m[1])
		}
	}
	return types
}

// declaresTest reports whether a test file of this package declares the
// test function name.
func declaresTest(t *testing.T, name string) bool {
	t.Helper()
	files, err := filepath.Glob("test/repository/*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.Contains(read(t, file), "\nfunc "+name+"(t *testing.T) {\n") {
			return true
		}
	}
	return false
}
