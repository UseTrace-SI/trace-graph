package cli

import (
	"encoding/json"
	"fmt"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/spf13/cobra"
)

// Version is set at build time, for example:
//
//	go build -ldflags "-X github.com/UseTrace-SI/trace-graph/internal/cli.Version=0.0.1" ./cmd/trace-graph
//
// The coordinated Trace bundle build sets it too. Without it, the module
// version recorded by "go install module@version" is used, and "dev"
// otherwise.
var Version = "dev"

// buildInfo describes the running binary. Commit and Modified come from the
// VCS stamp Go records when building inside a Git checkout.
type buildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit,omitempty"`
	Modified  bool   `json:"modified,omitempty"`
	GoVersion string `json:"go"`
	Platform  string `json:"platform"`
}

var readBuildInfo = debug.ReadBuildInfo

var pseudoVersionRe = regexp.MustCompile(`(?:^|-|\.)\d{14}-[0-9a-f]{12}$`)

// isReleaseModuleVersion reports whether a Go module version from
// debug.BuildInfo is a clean release or pre-release tag rather than
// "(devel)", a VCS pseudo-version, or a "+dirty" working-tree stamp.
func isReleaseModuleVersion(v string) bool {
	if v == "" || v == "(devel)" || strings.HasSuffix(v, "+dirty") {
		return false
	}
	base, _, _ := strings.Cut(v, "+")
	return !pseudoVersionRe.MatchString(base)
}

func currentBuild() buildInfo {
	info := buildInfo{Version: Version, GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	bi, ok := readBuildInfo()
	if !ok {
		return info
	}
	if info.Version == "dev" && isReleaseModuleVersion(bi.Main.Version) {
		info.Version = bi.Main.Version
	}
	for _, setting := range bi.Settings {
		switch setting.Key {
		case "vcs.revision":
			info.Commit = setting.Value
		case "vcs.modified":
			info.Modified = setting.Value == "true"
		}
	}
	return info
}

// buildVersion is the version reported by --version, version, capabilities
// and the MCP server's initialize response.
func buildVersion() string { return currentBuild().Version }

// versionReport is the JSON form of the version command.
type versionReport struct {
	Protocol int    `json:"protocol"`
	Name     string `json:"name"`
	buildInfo
	Analyzer  string                  `json:"analyzer"`
	Languages []graph.LanguageSupport `json:"languages"`
}

func versionCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "version", Short: "Print the version (--json adds build and language support details)", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		build := currentBuild()
		if !asJSON {
			fmt.Fprintln(cmd.OutOrStdout(), "trace-graph "+build.Version)
			return nil
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(versionReport{Protocol: 1, Name: "trace-graph", buildInfo: build, Analyzer: graph.Capabilities().Analyzer, Languages: graph.Languages()})
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON with build details and per-language analysis depth")
	return cmd
}
