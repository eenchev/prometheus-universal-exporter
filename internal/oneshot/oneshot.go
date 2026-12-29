// Package oneshot holds what the exporter's and the allocator's command lines
// share for the flags that do one thing and exit instead of starting:
// --version, --healthcheck, --print-schema, and the exporter's --dry-run and
// --login.authorize.
package oneshot

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// names are the one-shot flags of either command line.
var names = []string{"version", "healthcheck", "print-schema", "dry-run", "login.authorize"}

// Check refuses a command line that gives more than one of the one-shot
// flags: only one of them could be done, and the others would silently not
// be. A flag given as off, such as --version=false, does not count.
func Check(flags *flag.FlagSet) error {
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) {
		value := f.Value.String()
		given[f.Name] = value != "" && value != "false"
	})
	var asked []string
	for _, name := range names {
		if given[name] {
			asked = append(asked, "--"+name)
		}
	}
	if len(asked) > 1 {
		return fmt.Errorf("%s cannot be given together: each does one thing and exits", strings.Join(asked, " and "))
	}
	return nil
}

// Schema is one of the files whose JSON Schema --print-schema prints.
type Schema struct {
	// Name is the flag's value.
	Name string
	// Render renders the schema.
	Render func() ([]byte, error)
}

// PrintSchema is the value of --print-schema: which of Schemas to print, none
// by default.
type PrintSchema struct {
	Schemas []Schema
	asked   *Schema
}

// Names are the values the flag takes, as its help and its error list them.
func (p *PrintSchema) Names() string {
	list := make([]string, len(p.Schemas))
	for i, schema := range p.Schemas {
		list[i] = schema.Name
	}
	return strings.Join(list[:len(list)-1], ", ") + " or " + list[len(list)-1]
}

// String is the name of the schema asked for, for the flag package.
func (p *PrintSchema) String() string {
	if p == nil || p.asked == nil {
		return ""
	}
	return p.asked.Name
}

// Set reads the flag's value.
func (p *PrintSchema) Set(value string) error {
	for i := range p.Schemas {
		if p.Schemas[i].Name == value {
			p.asked = &p.Schemas[i]
			return nil
		}
	}
	return fmt.Errorf("--print-schema %q is not a schema; use %s", value, p.Names())
}

// Asked says whether a schema was asked for.
func (p *PrintSchema) Asked() bool { return p.asked != nil }

// Print writes the schema asked for to w.
func (p *PrintSchema) Print(w io.Writer) error {
	schema, err := p.asked.Render()
	if err != nil {
		return fmt.Errorf("rendering the %s schema: %w", p.asked.Name, err)
	}
	_, err = w.Write(schema)
	return err
}
