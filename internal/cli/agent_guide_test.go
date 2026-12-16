package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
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

func runAgentGuide(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"agent-guide"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func TestAgentGuideWriteKeepsUserContentAndIsIdempotent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "CLAUDE.md")
	user := "# My project\n\nAlways run make test.\n"
	if err := os.WriteFile(file, []byte(user), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := runAgentGuide(t, "--format", "claude", "--write", file); err != nil {
		t.Fatalf("first write: %v\n%s", err, out)
	}
	first, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(first), user+"\n"+agentGuideBegin+"\n") {
		t.Fatalf("user text not kept before the block:\n%s", first)
	}
	if strings.Count(string(first), agentGuideBegin) != 1 || strings.Count(string(first), agentGuideEnd) != 1 {
		t.Fatalf("expected exactly one managed block:\n%s", first)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("mode changed to %v", info.Mode().Perm())
	}
	out, err := runAgentGuide(t, "--format", "claude", "--write", file)
	if err != nil {
		t.Fatalf("second write: %v\n%s", err, out)
	}
	if !strings.Contains(out, "up to date") {
		t.Fatalf("second write should be a no-op, got %q", out)
	}
	second, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("second write changed the file:\n%s\n---\n%s", first, second)
	}
}

func TestAgentGuideWriteUpdatesBlockInPlace(t *testing.T) {
	file := filepath.Join(t.TempDir(), "AGENTS.md")
	before := "# Rules\n\nintro\n"
	after := "\n## Mine\n\nkeep this\n"
	stale := before + agentGuideBegin + "\nold guidance\n" + agentGuideEnd + "\n" + after
	if err := os.WriteFile(file, []byte(stale), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := runAgentGuide(t, "--format", "agents", "--strict", "--write", file); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.HasPrefix(text, before+agentGuideBegin+"\n") || !strings.HasSuffix(text, agentGuideEnd+"\n"+after) {
		t.Fatalf("content around the block changed:\n%s", text)
	}
	if strings.Contains(text, "old guidance") || !strings.Contains(text, "STRICT MODE") {
		t.Fatalf("block not replaced:\n%s", text)
	}
}

func TestAgentGuideWriteKeepsCRLF(t *testing.T) {
	file := filepath.Join(t.TempDir(), "CLAUDE.md")
	user := "# Windows notes\r\n\r\nline two\r\n"
	if err := os.WriteFile(file, []byte(user), 0644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if out, err := runAgentGuide(t, "--format", "claude", "--write", file); err != nil {
			t.Fatalf("write %d: %v\n%s", i, err, out)
		}
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.HasPrefix(text, user+"\r\n"+agentGuideBegin+"\r\n") {
		t.Fatalf("CRLF user text not kept:\n%q", text)
	}
	if strings.Count(strings.ReplaceAll(text, "\r\n", ""), "\n") != 0 {
		t.Fatalf("mixed line endings written:\n%q", text)
	}
	if strings.Count(text, agentGuideBegin) != 1 {
		t.Fatalf("expected one block:\n%q", text)
	}
}

func TestAgentGuideWriteCreatesDryRunsAndRefusesBrokenMarkers(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "CLAUDE.md")
	out, err := runAgentGuide(t, "--write", file, "--dry-run")
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if !strings.HasPrefix(out, "--- /dev/null\n+++ b/") || !strings.Contains(out, "+"+agentGuideBegin+"\n") {
		t.Fatalf("unexpected dry-run diff:\n%s", out)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote the file: %v", err)
	}
	if out, err := runAgentGuide(t, "--write", file); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), agentGuideBegin+"\n") {
		t.Fatalf("created file lacks the block:\n%s", got)
	}

	broken := filepath.Join(dir, "AGENTS.md")
	brokenText := "mine\n" + agentGuideBegin + "\nno end marker\n"
	if err := os.WriteFile(broken, []byte(brokenText), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := runAgentGuide(t, "--write", broken); err == nil {
		t.Fatal("expected an error for an unterminated block")
	}
	if got, _ := os.ReadFile(broken); string(got) != brokenText {
		t.Fatalf("refused write still changed the file:\n%s", got)
	}
	if out, err := runAgentGuide(t, "--write", broken, "--force-overwrite"); err != nil {
		t.Fatalf("force overwrite: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(broken); strings.Contains(string(got), "mine") || strings.Count(string(got), agentGuideEnd) != 1 {
		t.Fatalf("force overwrite did not replace the file:\n%s", got)
	}
	if _, err := runAgentGuide(t, "--dry-run"); err == nil {
		t.Fatal("--dry-run without --write must fail")
	}
}

func TestAgentGuideWriteFollowsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(target, []byte("shared\n"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "CLAUDE.md")
	if err := os.Symlink("AGENTS.md", link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if out, err := runAgentGuide(t, "--write", link); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink replaced: %v %v", info, err)
	}
	got, _ := os.ReadFile(target)
	if !strings.HasPrefix(string(got), "shared\n\n"+agentGuideBegin) {
		t.Fatalf("link target not updated:\n%s", got)
	}
}

func TestAgentGuideWriteCreatesMissingParentDirectories(t *testing.T) {
	file := filepath.Join(t.TempDir(), "nested", "subdir", "CLAUDE.md")
	if out, err := runAgentGuide(t, "--format", "claude", "--write", file); err != nil {
		t.Fatalf("write to nested path failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), agentGuideBegin) {
		t.Fatalf("created nested file missing managed block:\n%s", got)
	}
}
