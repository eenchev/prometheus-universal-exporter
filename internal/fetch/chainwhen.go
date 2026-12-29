//go:build !select_request_types || request_type_http

package fetch

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/itchyny/gojq"
)

// A step's when is a jq expression that says whether the step is made. It
// reads the values read so far as $chain.<name>, null for one not found or
// one a skipped step would have read, and the probe's parameters as
// $params.<name>. It must give true or false. A step that is skipped makes no
// request, and is null in the document of answer: all, an empty list for a
// fan-out.

// compileWhen compiles a step's when. The values are the program's input,
// which the expression sees as $chain alone; its own input is null.
func compileWhen(when string) (*gojq.Code, error) {
	return expr.CompileJQ(". as $chain | null | (" + when + "\n)")
}

// whenChain finds $chain where a condition reads it, with the value's name
// after it when that is written as .name.
var whenChain = regexp.MustCompile(`\$chain\b(?:\.([A-Za-z_][A-Za-z0-9_]*))?`)

// whenVariable finds the variables a condition reads.
var whenVariable = regexp.MustCompile(`\$[A-Za-z_][A-Za-z0-9_]*`)

// checkWhen checks a step's when at load, and notes the values it reads.
func checkWhen(c *model.Collector, step *model.ChainStep, at string, values map[string]*chainValue) error {
	if step.When == "" {
		return nil
	}
	if strings.TrimSpace(step.When) == "" {
		return fmt.Errorf("collector %q %s.when is blank; write a jq expression that gives true or false, such as $chain.state == \"asleep\", or leave the key out", c.Name, at)
	}
	for _, variable := range whenVariable.FindAllString(step.When, -1) {
		if variable != "$params" && slices.Contains(expr.JQVariables, variable) {
			return fmt.Errorf("collector %q %s.when reads %s, which a condition does not have; it reads the values of the steps before it as $chain.<name>, and the probe's parameters as $params.<name>", c.Name, at, variable)
		}
	}
	for _, m := range whenChain.FindAllStringSubmatch(step.When, -1) {
		if m[1] == "" {
			return fmt.Errorf("collector %q %s.when reads $chain without a value's name; write $chain.<name>", c.Name, at)
		}
		v, ok := values[m[1]]
		if !ok {
			return fmt.Errorf("collector %q %s.when reads $chain.%s, which no step before it reads; read it with extract in the first request or an earlier step", c.Name, at, m[1])
		}
		v.used = true
	}
	if _, err := compileWhen(step.When); err != nil {
		return fmt.Errorf("collector %q %s.when %q does not compile: %w", c.Name, at, step.When, err)
	}
	return nil
}

// skips reports whether step is skipped, its when giving false, and notes it.
func (r *chainRun) skips(step model.ChainStep, report *ChainStepReport) (bool, error) {
	if step.When == "" {
		return false, nil
	}
	report.Started = time.Now()
	made, err := r.holds(step.When)
	if err != nil {
		return false, r.failed(report, fmt.Errorf("when %q %w", step.When, err))
	}
	if made {
		return false, nil
	}
	report.State = ChainStepSkipped
	for name, e := range step.Extract {
		if !e.Optional {
			r.unread[name] = step.Name
		}
	}
	if r.c.Answer == model.ChainAnswerAll {
		answer := json.RawMessage("null")
		if step.ForEach != "" {
			answer = json.RawMessage("[]")
		}
		r.answers = append(r.answers, answer)
	}
	return true, nil
}

// holds is what the condition when gives.
func (r *chainRun) holds(when string) (bool, error) {
	code, err := compileWhen(when)
	if err != nil {
		return false, err
	}
	// A secret value may be quoted by the message of a condition that fails.
	secret := false
	values := make(map[string]any, len(r.values))
	for _, m := range whenChain.FindAllStringSubmatch(when, -1) {
		if v := r.values[m[1]]; v.found {
			values[m[1]] = v.value
			secret = secret || v.secret
		}
	}
	params := map[string]any{}
	for name, value := range r.overrides.Params {
		if name, ok := strings.CutPrefix(name, PathParamPrefix); ok && value != "" {
			params[name] = value
		}
	}
	value, err := runJQOne(r.ctx, code, values, expr.JQBindings{Params: params})
	if failure, ok := errors.AsType[*jqFailure](err); ok {
		if r.ctx.Err() != nil {
			return false, r.ctx.Err()
		}
		if secret {
			return false, errors.New("failed on the values read")
		}
		return false, fmt.Errorf("failed: %w", failure.err)
	}
	if err != nil {
		return false, err
	}
	made, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("gave %s; it must give true or false", jsonKind(value))
	}
	return made, nil
}

// checkSkippedValues refuses a step that sends a value no step read, since
// the one that reads it was skipped.
func (r *chainRun) checkSkippedValues(step model.ChainStep) error {
	if len(r.unread) == 0 {
		return nil
	}
	fields, err := stepFields(step, "step")
	if err != nil {
		return err
	}
	for _, f := range fields {
		for _, ref := range f.refs {
			if reader, skipped := r.unread[ref.Name]; ref.Kind == "chain" && skipped {
				return fmt.Errorf("%s sends %s, which step %s reads and was skipped; give this step a when that skips it too, or read the value with optional: true", strings.TrimPrefix(f.Where, "step."), refText(ref), strconv.Quote(reader))
			}
		}
	}
	return nil
}
