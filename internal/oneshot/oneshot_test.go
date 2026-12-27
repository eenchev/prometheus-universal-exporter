package oneshot

import (
	"errors"
	"flag"
	"io"
	"strings"
	"testing"
)

func flagSet(schema *PrintSchema) *flag.FlagSet {
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Bool("version", false, "")
	flags.Bool("dry-run", false, "")
	flags.Var(schema, "print-schema", "")
	return flags
}

func schemas() *PrintSchema {
	return &PrintSchema{Schemas: []Schema{
		{Name: "a", Render: func() ([]byte, error) { return []byte("schema a"), nil }},
		{Name: "b", Render: func() ([]byte, error) { return nil, errors.New("broken") }},
	}}
}

func TestOnlyOneOneShotFlagIsTaken(t *testing.T) {
	for args, want := range map[string]string{
		"":                                 "",
		"--version":                        "",
		"--version --dry-run=false":        "",
		"--version --dry-run":              "--version and --dry-run cannot be given together",
		"--dry-run --print-schema=a":       "--print-schema and --dry-run cannot be given together",
		"--print-schema=a --version=true":  "--version and --print-schema cannot be given together",
		"--print-schema=a --version=false": "",
	} {
		flags := flagSet(schemas())
		if err := flags.Parse(strings.Fields(args)); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		err := Check(flags)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", args, err, want)
		}
	}
}

func TestPrintSchemaPrintsTheOneAskedFor(t *testing.T) {
	schema := schemas()
	flags := flagSet(schema)
	if schema.Asked() {
		t.Fatal("a schema is asked for without the flag")
	}
	if err := flags.Parse([]string{"--print-schema=c"}); err == nil || !strings.Contains(err.Error(), `"c" is not a schema; use a or b`) {
		t.Fatalf("got %v", err)
	}
	if err := flags.Parse([]string{"--print-schema=a"}); err != nil || !schema.Asked() {
		t.Fatalf("got %v, asked %v", err, schema.Asked())
	}
	var out strings.Builder
	if err := schema.Print(&out); err != nil || out.String() != "schema a" {
		t.Fatalf("printed %q, %v", out.String(), err)
	}
	if err := flags.Parse([]string{"--print-schema=b"}); err != nil {
		t.Fatal(err)
	}
	if err := schema.Print(&out); err == nil || !strings.Contains(err.Error(), "b schema: broken") {
		t.Fatalf("got %v", err)
	}
}
