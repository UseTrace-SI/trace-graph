package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVizCommand(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	path := filepath.Join(t.TempDir(), "graph.db")
	src := "package p\nfunc Alpha(){}\nfunc Beta(){Alpha()}\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--repo", root, "--db", path}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v (%s)", args, err, &out)
		}
		return out.String()
	}
	run("analyze")
	outFile := filepath.Join(t.TempDir(), "out.html")
	run("viz", "--output", outFile)
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	html := string(data)
	for _, want := range []string{"Content-Security-Policy", "id=\"search\"", "Reset zoom"} {
		if !strings.Contains(html, want) {
			t.Fatalf("viz output missing %q", want)
		}
	}
	if strings.Contains(html, "<script src=") || strings.Contains(html, "https://") || strings.Contains(html, "cdn.jsdelivr.net") {
		t.Fatalf("viz output should not load external network resources")
	}
}

func TestCapabilitiesJSONFlag(t *testing.T) {
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"capabilities", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"languages"`) {
		t.Fatalf("capabilities --json missing languages: %s", out.String())
	}
}
