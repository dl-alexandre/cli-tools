package command

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
)

type fixture struct {
	Token string `env:"DEMO_TOKEN" default:"do-not-print"`
	Files struct {
		Get struct {
			ID     string `arg:"" help:"File identifier"`
			JSON   bool   `help:"JSON output"`
			Output string `help:"File path"`
		} `cmd:"" aliases:"download"`
	} `cmd:""`
	Send struct {
		JSON string `help:"Request body"`
	} `cmd:""`
	Hidden struct{} `cmd:"" hidden:""`
}

func exampleConfig() Config {
	return Config{Name: "demo", Version: "test", Model: func() any { return &fixture{} }, Credentials: [][]string{{"DEMO_TOKEN"}, {"DEMO_USER", "DEMO_PASSWORD"}}}
}

func TestDiscoveryUsesGrammarWithoutLeakingValues(t *testing.T) {
	t.Setenv("DEMO_TOKEN", "not-in-schema")
	c := exampleConfig()
	s := c.schema(kong.Must(c.Model()).Model.Node)
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("do-not-print")) || bytes.Contains(b, []byte("not-in-schema")) || s.has("hidden") {
		t.Fatalf("sensitive or hidden data exposed: %s", b)
	}
	i := slices.IndexFunc(s.Commands, func(cmd Command) bool { return cmd.Path == "files get" })
	if i < 0 {
		t.Fatal("missing files get")
	}
	get := s.Commands[i]
	if len(get.Arguments) != 1 || !get.Arguments[0].Required || get.Arguments[0].Name != "id" || !hasFlag(get.Flags, "output") || !slices.Contains(get.Aliases, "download") {
		t.Fatalf("incorrect command: %+v", get)
	}
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		var out bytes.Buffer
		if err := s.complete(&out, shell); err != nil {
			t.Fatal(err)
		}
		for _, part := range []string{"demo", "download", "--output", "schema"} {
			if !strings.Contains(out.String(), part) {
				t.Fatalf("missing %s in %s", part, shell)
			}
		}
	}
}

func TestMachineOutputDoesNotRepurposeFilesOrInput(t *testing.T) {
	for _, tt := range []struct {
		args, want []string
		code       int
	}{
		{[]string{"--output", "json", "files", "get", "12", "--output", "dest"}, []string{"files", "get", "12", "--output", "dest", "--json"}, -1},
		{[]string{"--output=json", "files", "get", "--", "--quiet"}, []string{"files", "get", "--json", "--", "--quiet"}, -1},
		{[]string{"--output=json", "send", "--json", "body"}, nil, 2},
		{[]string{"send", "--json", "body"}, []string{"send", "--json", "body"}, -1},
		{[]string{"--version"}, []string{"version"}, -1},
		{[]string{"--output=json", "--bogus"}, nil, 2},
	} {
		got, code := exampleConfig().prepare(tt.args)
		if code != tt.code || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%v: got %v (%d), want %v (%d)", tt.args, got, code, tt.want, tt.code)
		}
	}
}

func TestProfileNeverMixesCredentialSets(t *testing.T) {
	c := exampleConfig()
	t.Setenv("DEMO_TOKEN", "default")
	t.Setenv("DEMO_USER", "old")
	t.Setenv("DEMO_PASSWORD", "old")
	t.Setenv("DEMO_WORK_TOKEN", "")
	t.Setenv("DEMO_WORK_USER", "new")
	t.Setenv("DEMO_WORK_PASSWORD", "")
	if err := c.selectProfile("work"); err == nil {
		t.Fatal("partial credentials accepted")
	}
	if os.Getenv("DEMO_TOKEN") != "default" {
		t.Fatal("partial selection changed active profile")
	}
	t.Setenv("DEMO_WORK_PASSWORD", "sensitive")
	if err := c.selectProfile("work"); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DEMO_TOKEN") != "" || os.Getenv("DEMO_USER") != "new" {
		t.Fatal("profile retained a conflicting credential")
	}
	b, err := json.Marshal(c.diagnostics())
	if err != nil || bytes.Contains(b, []byte("sensitive")) {
		t.Fatalf("unsafe diagnostics: %s %v", b, err)
	}
}

func TestPreviewDoesNotExecuteOrPrintInputs(t *testing.T) {
	out, err := os.CreateTemp(t.TempDir(), "preview")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = old; _ = out.Close() }()
	args, code := exampleConfig().prepare([]string{"--dry-run", "send", "--json", "secret-token"})
	if code != 0 || args != nil {
		t.Fatalf("fell through to real dispatch: %v, %d", args, code)
	}
	b, err := os.ReadFile(out.Name())
	if err != nil || !json.Valid(b) || !bytes.Contains(b, []byte(`"executed":false`)) || bytes.Contains(b, []byte("secret-token")) {
		t.Fatalf("invalid preview: %s %v", b, err)
	}
	if _, code := exampleConfig().prepare([]string{"--dry-run", "unknown"}); code != 2 {
		t.Fatal("invalid preview accepted")
	}
}

func TestWriteRecord(t *testing.T) {
	for format, want := range map[string]string{"csv": "name,version\n\"a,b|c\",42\n", "markdown": "a,b\\|c", "json": `"version":42`, "table": "a,b|c"} {
		var b bytes.Buffer
		if err := WriteRecord(&b, format, map[string]any{"version": 42, "name": "a,b|c"}); err != nil || !strings.Contains(b.String(), want) {
			t.Errorf("%s output %q, err %v", format, b.String(), err)
		}
	}
}

func TestHelpWriteFailureStopsDispatch(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	defer func() { os.Stdout = original }()
	os.Stdout = file
	for _, args := range [][]string{{"--help"}, {"schema", "--help"}} {
		if next, code := exampleConfig().prepare(args); next != nil || code != 1 {
			t.Errorf("%v: expected I/O error with no dispatch, got %v (%d)", args, next, code)
		}
	}
}
