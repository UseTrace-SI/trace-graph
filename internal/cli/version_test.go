package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

func runRoot(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v: %v (%s)", args, err, &out)
	}
	return out.String()
}

func TestVersionFlagCommandAndMCPReportTheBuildVersion(t *testing.T) {
	previous := Version
	Version = "0.0.1-test"
	t.Cleanup(func() { Version = previous })

	if got := runRoot(t, "--version"); got != "trace-graph 0.0.1-test\n" {
		t.Fatalf("--version: %q", got)
	}
	if got := runRoot(t, "version"); got != "trace-graph 0.0.1-test\n" {
		t.Fatalf("version: %q", got)
	}
	var report versionReport
	if err := json.Unmarshal([]byte(runRoot(t, "version", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	if report.Version != "0.0.1-test" || report.Name != "trace-graph" || report.GoVersion == "" || report.Analyzer != graph.Capabilities().Analyzer {
		t.Fatalf("version --json: %+v", report)
	}
	languages := map[string]graph.LanguageSupport{}
	for _, lang := range report.Languages {
		languages[lang.Name] = lang
	}
	if len(languages) != len(graph.Capabilities().Languages) {
		t.Fatalf("languages %v do not match capabilities %v", report.Languages, graph.Capabilities().Languages)
	}
	if goLang, ok := languages["go"]; !ok || !goLang.Symbols || !goLang.Calls {
		t.Fatalf("go support: %+v", goLang)
	}

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := connectMCP(t, root, filepath.Join(t.TempDir(), "graph.db"))
	info := client.InitializeResult().ServerInfo
	if info.Name != "trace-graph" || info.Version != "0.0.1-test" {
		t.Fatalf("MCP serverInfo: %+v", info)
	}
}

func TestBuildVersionFallsBackToModuleVersion(t *testing.T) {
	previous, previousRead := Version, readBuildInfo
	t.Cleanup(func() { Version, readBuildInfo = previous, previousRead })
	Version = "dev"
	readBuildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Version: "v0.0.1"}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "false"}}}, true
	}
	build := currentBuild()
	if build.Version != "v0.0.1" || build.Commit != "abc123" || build.Modified {
		t.Fatalf("fallback: %+v", build)
	}
	// An ldflags version wins over the module version.
	Version = "0.0.1"
	if got := buildVersion(); got != "0.0.1" {
		t.Fatalf("ldflags version: %q", got)
	}
	// Builds from a checkout report "(devel)", which is not a version.
	Version = "dev"
	readBuildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true
	}
	if got := buildVersion(); got != "dev" || strings.Contains(got, "devel") {
		t.Fatalf("devel build: %q", got)
	}
	// Go 1.24+ VCS pseudo-versions and +dirty stamps fall back to "dev",
	// while clean release and pre-release tags are kept.
	for _, pseudo := range []string{
		"v0.0.0-20260401123456-0123456789ab",
		"v0.1.1-0.20260401123456-0123456789ab",
		"v0.1.0-alpha.0.20260401123456-0123456789ab+dirty",
		"v0.1.0+dirty",
	} {
		readBuildInfo = func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: pseudo}}, true
		}
		if got := buildVersion(); got != "dev" {
			t.Fatalf("pseudo-version %q not filtered: got %q", pseudo, got)
		}
	}
	for _, release := range []string{"v0.2.0", "v1.2.3-rc.1"} {
		readBuildInfo = func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: release}}, true
		}
		if got := buildVersion(); got != release {
			t.Fatalf("release tag %q filtered unexpectedly: got %q", release, got)
		}
	}
}
