package discovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/kubeapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"gopkg.in/yaml.v3"
)

// The file_sd and http_sd sources: Prometheus's target groups, read from
// files or asked of a URL.

// MaxAnswerBytes bounds an http_sd answer, a file_sd file, a page of a
// Kubernetes listing and a projects.search page.
const MaxAnswerBytes = 16 << 20

// TargetGroup is a target group of Prometheus's file_sd and HTTP service
// discovery: targets sharing labels.
type TargetGroup struct {
	Targets []string          `json:"targets" yaml:"targets"`
	Labels  map[string]string `json:"labels" yaml:"labels"`
}

// ParseGroupsJSON reads a JSON list of target groups, strictly: a key
// Prometheus would refuse is refused.
func ParseGroupsJSON(raw []byte) ([]TargetGroup, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var groups []TargetGroup
	if err := dec.Decode(&groups); err != nil {
		return nil, fmt.Errorf("not a JSON list of target groups: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("not a JSON list of target groups: more follows the list")
	}
	return groups, CheckGroups(groups)
}

// ParseGroupsYAML reads a YAML list of target groups, strictly.
func ParseGroupsYAML(raw []byte) ([]TargetGroup, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var groups []TargetGroup
	if err := dec.Decode(&groups); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("not a YAML list of target groups: %w", model.YAMLSyntaxError(raw, err))
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return nil, errors.New("not a YAML list of target groups: more than one YAML document; keep one")
	}
	return groups, CheckGroups(groups)
}

// DecodeStrict decodes node, a part of a file read, into v, refusing
// unknown keys as the files' own decoders do.
func DecodeStrict(node *yaml.Node, v any) error {
	raw, err := model.EncodeNode(node)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	return dec.Decode(v)
}

// CheckGroups refuses a group with an empty target or a label whose name
// is no label name.
func CheckGroups(groups []TargetGroup) error {
	for i := range groups {
		for _, target := range groups[i].Targets {
			if strings.TrimSpace(target) == "" {
				return fmt.Errorf("target group %d has an empty target", i)
			}
		}
		for name := range groups[i].Labels {
			if !model.ValidLabelName(name) {
				return fmt.Errorf("target group %d has the label %q, which is not a label name", i, name)
			}
		}
	}
	return nil
}

// Flatten is the targets of groups, each with its group's labels and the
// labels mapping applied. It is refused when there are more than limit. The
// targets of a group share one map of labels, which nothing changes. So a
// group of many targets and many labels, as a file_sd file's can be, is held
// once rather than once for each target.
func Flatten(groups []TargetGroup, mapping map[string]string, limit int) ([]Target, error) {
	n := 0
	for i := range groups {
		n += len(groups[i].Targets)
	}
	if n > limit {
		return nil, fmt.Errorf("the answer holds %d targets, more than the %d max_targets allows", n, limit)
	}
	out := make([]Target, 0, n)
	for _, g := range groups {
		labels := MapLabels(g.Labels, mapping)
		for _, target := range g.Targets {
			out = append(out, Target{Address: target, Labels: labels})
		}
	}
	return out, nil
}

// GroupsOf is found as target groups. Each run of targets with the same
// labels is one group, as Flatten made them of a source's groups. So the
// groups of a file_sd or http_sd answer come back as it gave them, and
// Flatten gives found back. What a source found is written, in a snapshot
// and a digest, as its groups, not target by target with every label of its
// group.
func GroupsOf(found []Target) []TargetGroup {
	var out []TargetGroup
	for _, d := range found {
		if n := len(out); n > 0 && maps.Equal(out[n-1].Labels, d.Labels) {
			out[n-1].Targets = append(out[n-1].Targets, d.Address)
			continue
		}
		out = append(out, TargetGroup{Targets: []string{d.Address}, Labels: d.Labels})
	}
	return out
}

// ReadBounded reads r up to MaxAnswerBytes, refusing more.
func ReadBounded(r io.Reader, what string) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxAnswerBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxAnswerBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", what, MaxAnswerBytes)
	}
	return raw, nil
}

// Files is what a source keeps of the file_sd files it read last: a file
// whose content is the same at the next refresh is not parsed again, which
// takes far longer than reading it for a file of many targets. The zero
// Files has read none.
type Files struct {
	mu   sync.Mutex
	read map[string]parsedFile
}

// parsedFile is a file's groups, and the digest of the content they were
// parsed from. Nothing changes the groups (Flatten).
type parsedFile struct {
	digest [sha256.Size]byte
	groups []TargetGroup
}

// Refresh reads every file f's patterns match, in name order, each once,
// and forgets those it no longer reads.
func (k *Files) Refresh(f *model.FileSDConfig) ([]TargetGroup, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	read := map[string]parsedFile{}
	var groups []TargetGroup
	for _, pattern := range f.Files {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, err
		}
		sort.Strings(matches)
		for _, path := range matches {
			if _, seen := read[path]; seen {
				continue
			}
			file, err := readFileSD(path, k.read[path])
			if err != nil {
				return nil, fmt.Errorf("file_sd file %s: %w", path, err)
			}
			read[path] = file
			groups = append(groups, file.groups...)
		}
	}
	k.read = read
	return groups, nil
}

// readFileSD reads path, which is last when its content still is.
func readFileSD(path string, last parsedFile) (parsedFile, error) {
	file, err := os.Open(path) // #nosec G304 -- a file the discovery source names
	if err != nil {
		return parsedFile{}, err
	}
	defer func() { _ = file.Close() }()
	raw, err := ReadBounded(file, "the file")
	if err != nil {
		return parsedFile{}, err
	}
	// No file has the digest of the zero parsedFile.
	digest := sha256.Sum256(raw)
	if digest == last.digest {
		return last, nil
	}
	parse := ParseGroupsYAML
	if strings.EqualFold(filepath.Ext(path), ".json") {
		parse = ParseGroupsJSON
	}
	groups, err := parse(raw)
	return parsedFile{digest: digest, groups: groups}, err
}

// RefreshHTTPSD asks h's URL for its target groups, within timeout.
func RefreshHTTPSD(ctx context.Context, h *model.HTTPSDConfig, refresh, timeout time.Duration) ([]TargetGroup, error) {
	client, err := fetch.HTTPClient(fetch.TransportSettings{TLS: h.TLS}, false, timeout)
	if err != nil {
		return nil, fmt.Errorf("http_sd.tls: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL, nil)
	if err != nil {
		return nil, redactURLError(err)
	}
	req.Header.Set("Accept", "application/json")
	// As Prometheus sends it, so the server may tell how fresh to be.
	req.Header.Set("X-Prometheus-Refresh-Interval-Seconds", strconv.FormatFloat(refresh.Seconds(), 'f', -1, 64))
	if h.BearerTokenFile != "" {
		token, err := kubeapi.ReadToken(h.BearerTokenFile)
		if err != nil {
			return nil, fmt.Errorf("http_sd.bearer_token_file: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, redactURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s answered %s", redact.URL(req.URL, redact.MaskCredentialQueryValues), resp.Status)
	}
	raw, err := ReadBounded(resp.Body, "the answer")
	if err != nil {
		return nil, err
	}
	return ParseGroupsJSON(raw)
}

// redactURLError is err with the URL of each *url.Error in its chain shown as
// a log line shows a target: the values of query parameters whose names read
// as credentials are masked. An http_sd URL may carry a token in its query
// (http_sd.url refuses userinfo, not a query), and a failure's text is logged
// and shown on the status page and in /v1/status. The URL of the *url.Error
// is masked as it stands: the one the request was made to.
func redactURLError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	shown := *urlErr
	shown.URL = redact.URLString(urlErr.URL, redact.MaskCredentialQueryValues)
	return &shown
}
