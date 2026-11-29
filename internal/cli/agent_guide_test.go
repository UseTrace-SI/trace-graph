package cli

import (
	"strings"
	"testing"
)

func TestRenderAgentGuideFormats(t *testing.T) {
	for _, tc := range []struct {
		format string
		strict bool
		want   string
	}{
		{"text", false, "trace-graph agent guide"},
		{"text", true, "STRICT MODE"},
		{"claude", false, "CLAUDE.md"},
		{"cursor", false, ".cursorrules"},
		{"agents", true, "compact: true"},
	} {
		out, err := renderAgentGuide(tc.format, tc.strict)
		if err != nil {
			t.Fatalf("renderAgentGuide(%q, %v): %v", tc.format, tc.strict, err)
		}
		if !strings.Contains(out, tc.want) {
			t.Fatalf("renderAgentGuide(%q, %v) missing %q:\n%s", tc.format, tc.strict, tc.want, out)
		}
	}
	if _, err := renderAgentGuide("invalid", false); err == nil {
		t.Fatal("expected error for unsupported format")
	}
}
