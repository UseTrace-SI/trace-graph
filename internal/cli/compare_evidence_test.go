package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

func TestReviewEvidenceUsesCallSitesFromEachCommit(t *testing.T) {
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() string {
		t.Helper()
		compareTestGit(t, root, "add", "-A")
		compareTestGit(t, root, "commit", "-qm", "fixture")
		return compareTestGit(t, root, "rev-parse", "HEAD")
	}
	write(".traceignore", "private.go\n")
	write("target.go", "package p\nfunc Changed() int { return 1 }\nfunc Removed() {}\nfunc Unchanged() {}\n")
	write("caller.go", "package p\nfunc OldCaller() { Removed() }\nfunc FormerCaller() { Changed() }\n")
	base := commit()
	write(".traceignore", "# ignored on the base side only\n")
	write("private.go", "package p\nfunc PrivateCaller() { Changed() }\n")
	var target, callers strings.Builder
	target.WriteString("package p\n\nfunc Changed() int { return 2 }\n\nfunc Unchanged() {}\n")
	callers.WriteString("package p\n\n")
	for i := range 35 {
		fmt.Fprintf(&target, "func Added%02d() {}\n", i)
	}
	for i := range 8 {
		fmt.Fprintf(&callers, "func NewCaller%d() { Changed() }\n", i)
	}
	write("target.go", target.String())
	write("caller.go", callers.String())
	head := commit()
	write("caller.go", "package p\nfunc DirtyCaller() { Changed() }\n")
	var output bytes.Buffer
	command := newRoot()
	command.SetOut(&output)
	command.SetArgs([]string{"--repo", root, "compare", "--base", base, "--head", head, "--review-evidence"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Base    string                   `json:"base_commit"`
		Head    string                   `json:"head_commit"`
		Omitted int                      `json:"omitted_changes"`
		Changes []revisionEvidenceChange `json:"changes"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Base != base || report.Head != head || len(report.Changes) != maxEvidenceChanges || report.Omitted != 23 {
		t.Fatalf("unexpected evidence bounds or commits: %s", &output)
	}
	var scoped bytes.Buffer
	scopeCommand := newRoot()
	scopeCommand.SetOut(&scoped)
	scopeCommand.SetArgs([]string{"--repo", root, "compare", "--base", base, "--head", head, "--review-evidence", "--review-file", "caller.go"})
	if err := scopeCommand.Execute(); err != nil {
		t.Fatal(err)
	}
	filesInScope := report
	filesInScope.Changes = nil
	if err := json.Unmarshal(scoped.Bytes(), &filesInScope); err != nil || filesInScope.Omitted != 0 ||
		!strings.Contains(scoped.String(), "NewCaller7") {
		t.Fatalf("file scope was not applied before the symbol cap: %v %s", err, &scoped)
	}
	for _, difference := range filesInScope.Changes {
		if difference.File != "caller.go" {
			t.Fatalf("out-of-scope symbol: %+v", difference)
		}
	}
	if removed := report.Changes[0]; removed.Kind != "removed" {
		t.Fatalf("expected removals first: %+v", removed)
	}
	for _, forbidden := range []string{"PrivateCaller", "DirtyCaller", "Unchanged", "source_hash", "return 2"} {
		if strings.Contains(output.String(), forbidden) {
			t.Fatalf("unexpected non-evidence %q", forbidden)
		}
	}
	changes := map[string]revisionEvidenceChange{}
	for _, change := range report.Changes {
		changes[change.Name] = change
	}
	removed, changed := changes["Removed"], changes["Changed"]
	if removed.Base == nil || removed.Head != nil || changed.Base == nil || changed.Head == nil || changed.Head.Line != 3 {
		t.Fatalf("wrong locations for edited symbols: %s", &output)
	}
	if strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		return // This parser observes calls whose targets remain unresolved.
	}
	if len(removed.Base.Callers) != 1 || removed.Base.Callers[0] != (revisionCaller{"caller.go", "OldCaller", 2}) ||
		len(changed.Base.Callers) != 1 || changed.Base.Callers[0] != (revisionCaller{"caller.go", "FormerCaller", 3}) ||
		len(changed.Head.Callers) != maxEvidenceCallers || !changed.Head.CallersTruncated || changed.Head.Callers[0] != (revisionCaller{"caller.go", "NewCaller0", 3}) {
		t.Fatalf("wrong resolved call sites: %s", &output)
	}
}

func TestBoundedReviewEvidencePrioritizesCallerReachAndChangedFiles(t *testing.T) {
	if strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		t.Skip("Tree-sitter does not resolve these lexical Go calls")
	}
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeVersion := func(value int) {
		var crowded strings.Builder
		crowded.WriteString("package p\n")
		for i := range 30 {
			fmt.Fprintf(&crowded, "func Hot%02d() int { return %d }\n", i, value)
		}
		write("a.go", crowded.String())
		write("z.go", fmt.Sprintf("package p\nfunc LateTarget() int { return %d }\n", value))
	}
	writeVersion(1)
	write("caller.go", "package p\nfunc UsesBoth() { Hot29(); Hot29(); Hot29(); LateTarget() }\n")
	write("another.go", "package p\nfunc UsesLate() { LateTarget() }\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "base")
	writeVersion(2)
	compareTestGit(t, root, "commit", "-qam", "head")
	var output bytes.Buffer
	command := newRoot()
	command.SetOut(&output)
	command.SetArgs([]string{"--repo", root, "compare", "--base", "HEAD^", "--review-evidence"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Changes []revisionEvidenceChange `json:"changes"`
		Omitted int                      `json:"omitted_changes"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil || len(report.Changes) != maxEvidenceChanges ||
		report.Omitted != 7 || report.Changes[0].Name != "LateTarget" || report.Changes[1].Name != "Hot29" {
		t.Fatalf("bounded results lost later files or favored repeated calls in one file: %v\n%s", err, &output)
	}
}

func TestReviewEvidenceResolvesCommittedImports(t *testing.T) {
	if strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		t.Skip("Tree-sitter build does not resolve lexical call targets")
	}
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("api.ts", "export function change(x: string) {\n  return x;\n}\n")
	write("caller.ts", "import { change as use } from './api';\nexport function call(x: string) {\n  return use(x);\n}\nexport function shadow(use: () => void) {\n  use();\n}\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "base")
	write("api.ts", "export function change(x: number) {\n  return x;\n}\n")
	compareTestGit(t, root, "commit", "-qam", "head")
	write("caller.ts", "import { change as use } from './dirty';\n")
	var output bytes.Buffer
	command := newRoot()
	command.SetOut(&output)
	command.SetArgs([]string{"--repo", root, "compare", "--base", "HEAD^", "--review-evidence"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Changes []revisionEvidenceChange `json:"changes"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil || len(report.Changes) != 1 {
		t.Fatalf("wrong changes: %v %s", err, &output)
	}
	change := report.Changes[0]
	if change.Name != "change" || change.Kind != "signature_changed" || change.Base == nil || change.Head == nil {
		t.Fatalf("wrong symbol evidence: %s", &output)
	}
	for _, side := range []*revisionEvidenceSide{change.Base, change.Head} {
		if len(side.Callers) != 1 || side.Callers[0] != (revisionCaller{"caller.ts", "call", 3}) {
			t.Fatalf("cross-file import or shadowing resolved incorrectly: %s", &output)
		}
	}
}

func TestReviewEvidenceUsesEachRevisionsTypeScriptAliases(t *testing.T) {
	if strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		t.Skip("Tree-sitter does not resolve lexical call targets")
	}
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig := func(target string) {
		write("tsconfig.json", fmt.Sprintf(`{"compilerOptions":{"paths":{"@review/cost":[%q]}}}`, "./"+target))
	}
	versions := func(version int) {
		write("first.ts", fmt.Sprintf("export function cost() { return %d }\n", version))
		write("second.ts", fmt.Sprintf("export function cost() { return %d }\n", version+10))
	}
	write("public.ts", "export { cost as amount } from '@review/cost';\n")
	write("call.ts", "import { amount } from './public.js';\nexport function run() { return amount(); }\n")
	versions(1)
	writeConfig("first.js")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "base")
	versions(2)
	writeConfig("second.js")
	compareTestGit(t, root, "commit", "-qam", "head")
	writeConfig("uncommitted.js")
	var output bytes.Buffer
	command := newRoot()
	command.SetOut(&output)
	command.SetArgs([]string{"--repo", root, "compare", "--base", "HEAD^", "--review-evidence"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Changes []revisionEvidenceChange `json:"changes"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil || len(report.Changes) != 2 {
		t.Fatalf("unexpected revision results: %v %s", err, &output)
	}
	for _, change := range report.Changes {
		if change.Base == nil || change.Head == nil || change.Name != "cost" {
			t.Fatalf("unexpected change: %s", &output)
		}
		with, without := change.Base, change.Head
		if change.Head.File == "second.ts" {
			with, without = change.Head, change.Base
		}
		if len(with.Callers) != 1 || with.Callers[0] != (revisionCaller{"call.ts", "run", 2}) || len(without.Callers) != 0 {
			t.Fatalf("call did not follow each committed alias: %s", &output)
		}
	}
}

func TestReviewEvidenceShowsUneditedCallsRetargetedByTypeScriptConfig(t *testing.T) {
	if strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		t.Skip("Tree-sitter does not resolve lexical call targets")
	}
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, content string) {
		t.Helper()
		path := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig := func(target string) {
		write("config/resolver.json", fmt.Sprintf(`{"compilerOptions":{"baseUrl":"..","paths":{"@review/price":[%q]}}}`, target))
	}
	write("tsconfig.json", `{"extends":"./config/resolver"}`)
	writeConfig("./old.ts")
	write("old.ts", "export function quote() { return 1 }\n")
	write("new.ts", "export function quote() { return 2 }\n")
	write("caller.ts", "import { quote } from '@review/price'\nexport function run() { return quote() }\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "base")
	base := compareTestGit(t, root, "rev-parse", "HEAD")
	writeConfig("./new.ts")
	compareTestGit(t, root, "commit", "-qam", "config change")
	redirected := compareTestGit(t, root, "rev-parse", "HEAD")
	writeConfig("./dirty.ts")
	read := func(base, head string, options ...string) *revisionCallTargetChanges {
		t.Helper()
		var output bytes.Buffer
		command := newRoot()
		command.SetOut(&output)
		command.SetArgs(append([]string{"--repo", root, "compare", "--base", base, "--head", head, "--review-evidence"}, options...))
		if err := command.Execute(); err != nil {
			t.Fatal(err)
		}
		var report struct {
			CallTargets *revisionCallTargetChanges `json:"call_target_changes"`
		}
		if err := json.Unmarshal(output.Bytes(), &report); err != nil {
			t.Fatalf("invalid report: %v %s", err, &output)
		}
		return report.CallTargets
	}
	for _, options := range [][]string{nil, {"--review-file=config/resolver.json"}} {
		report := read(base, redirected, options...)
		if report == nil || len(report.ConfigFiles) != 1 || report.ConfigFiles[0] != "config/resolver.json" || len(report.Changes) != 1 || report.Truncated {
			t.Fatalf("expected one config target change: %+v", report)
		}
		change := report.Changes[0]
		if change.Caller != (revisionCaller{"caller.ts", "run", 2}) ||
			change.Base == nil || *change.Base != (revisionCaller{"old.ts", "quote", 1}) ||
			change.Head == nil || *change.Head != (revisionCaller{"new.ts", "quote", 1}) {
			t.Fatalf("incorrect call locations: %+v", change)
		}
	}
	if report := read(base, redirected, "--review-file=tsconfig.json"); report != nil {
		t.Fatalf("reported outside the selected config: %+v", report)
	}
	writeConfig("./missing.ts")
	compareTestGit(t, root, "commit", "-qam", "remove target")
	missing := compareTestGit(t, root, "rev-parse", "HEAD")
	if report := read(redirected, missing); report == nil || len(report.Changes) != 1 || report.Changes[0].Base == nil || report.Changes[0].Head != nil {
		t.Fatalf("lost transition to unresolved: %+v", report)
	}
	if report := read(missing, redirected); report == nil || len(report.Changes) != 1 || report.Changes[0].Base != nil || report.Changes[0].Head == nil {
		t.Fatalf("lost transition from unresolved: %+v", report)
	}
	writeConfig("./old.ts")
	write("caller.ts", "import { quote } from '@review/price'\nexport function run() { return quote() + 1 }\n")
	compareTestGit(t, root, "commit", "-qam", "change config and source")
	if report := read(missing, "HEAD"); report != nil {
		t.Fatalf("attributed changes in edited source to the config: %+v", report)
	}
}

func TestReviewEvidenceKeepsTheOriginalMergeBasePolicy(t *testing.T) {
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".traceignore", "private.go\n")
	write("api.go", "package p\nfunc Target() int { return 1 }\n")
	write("private.go", "package p\nfunc ExcludedCaller() { Target() }\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "original PR base")
	policy := compareTestGit(t, root, "rev-parse", "HEAD")
	compareTestGit(t, root, "rm", ".traceignore")
	compareTestGit(t, root, "commit", "-qm", "earlier head removes policy")
	write("api.go", "package p\nfunc Target() int { return 2 }\n")
	compareTestGit(t, root, "commit", "-qam", "current head")
	var output bytes.Buffer
	command := newRoot()
	command.SetOut(&output)
	command.SetArgs([]string{"--repo", root, "compare", "--base", "HEAD^", "--review-evidence", "--review-policy-rev", policy})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Policy    string `json:"review_policy_commit"`
		BaseFiles int    `json:"base_files"`
		HeadFiles int    `json:"head_files"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil || report.Policy != policy ||
		report.BaseFiles != 1 || report.HeadFiles != 1 || strings.Contains(output.String(), "ExcludedCaller") {
		t.Fatalf("follow-up evidence bypassed the PR base policy: %v %s", err, output.String())
	}
}

func TestReviewEvidenceUsesCommittedGoPackageInventoryAndTypes(t *testing.T) {
	if strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		t.Skip("Tree-sitter revision analyzer uses different Go symbol identities")
	}
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, content string) {
		t.Helper()
		file = filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.test/review\n")
	write(".traceignore", "adapter/override.go\n")
	write("core/worker.go", "package core\ntype Worker struct{}\nfunc (Worker) Run() int { return 1 }\n")
	write("adapter/service.go", `package adapter
import renamed "example.test/review/core"
type Service struct{ renamed.Worker }
func New() *Service { return &Service{} }
func Call() int { return New().Run() + len("abc") }
func Dynamic(service interface{ Run() int }) int { return service.Run() }
`)
	shadow := "package adapter\nfunc (Service) Run() int { return 99 }\n"
	write("adapter/override.go", shadow)
	write("sample.ts", "function dispatch() { missing(); }\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "base has a committed, excluded override")
	write("core/worker.go", "package core\ntype Worker struct{}\nfunc (Worker) Run() int { return 2 }\n")
	compareTestGit(t, root, "rm", "-q", "adapter/override.go")
	compareTestGit(t, root, "commit", "-qam", "head removes the override")
	// The checkout still contains shadow code, including a different module
	// path. Only the base Git tree contains the override.
	write("adapter/override.go", shadow)
	write("go.mod", "module wrong.example/checkout\n")
	var out bytes.Buffer
	command := newRoot()
	command.SetOut(&out)
	command.SetArgs([]string{"--repo", root, "compare", "--base", "HEAD^", "--review-evidence"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Changes      []revisionEvidenceChange `json:"changes"`
		BaseCoverage revisionCallCoverage     `json:"base_call_coverage"`
		HeadCoverage revisionCallCoverage     `json:"head_call_coverage"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Changes) != 1 {
		t.Fatalf("bad report: %v %s", err, &out)
	}
	edited := report.Changes[0]
	if edited.Name != "Run" || edited.Base == nil || edited.Head == nil || len(edited.Base.Callers) != 0 ||
		!slices.Equal(edited.Head.Callers, []revisionCaller{{"adapter/service.go", "Call", 5}}) {
		t.Fatalf("wrong promoted, dynamic or excluded targets: %s", &out)
	}
	wantBase := []revisionExtensionCoverage{{Extension: ".go", Observed: 4, Resolved: 1, Typed: 1, Dynamic: 1, BuiltinOrConversion: 1},
		{Extension: ".ts", Observed: 1}}
	wantHead := slices.Clone(wantBase)
	wantHead[0].Typed, wantHead[0].Resolved = 2, 2
	if !slices.Equal(report.BaseCoverage.ByExtension, wantBase) || !slices.Equal(report.HeadCoverage.ByExtension, wantHead) {
		t.Fatalf("incorrect coverage classifications: %s", &out)
	}
}

func TestReviewEvidenceTraversesCommittedCallerPathsAndFindsTestFiles(t *testing.T) {
	if strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		t.Skip("Tree-sitter revision analyzer does not resolve these Go calls")
	}
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	write := func(file, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("target.go", "package p\nfunc Target() int { return 1 }\nfunc Unknown(f func()) { f() }\n")
	write("caller.go", "package p\nfunc Entry() { Target(); Handler() }\nfunc Handler() { Entry() }\nfunc Far() { Handler() }\n")
	write("old_test.go", "package p\nimport \"testing\"\nfunc TestOld(t *testing.T) { Handler() }\n")
	write("too_far_test.go", "package p\nimport \"testing\"\nfunc TestFar(t *testing.T) { Far() }\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "base")
	write("target.go", "package p\nfunc Target() int { return 2 }\nfunc Unknown(f func()) { f() }\n")
	if err := os.Remove(filepath.Join(root, "old_test.go")); err != nil {
		t.Fatal(err)
	}
	write("new_test.go", "package p\nimport \"testing\"\nfunc TestNew(t *testing.T) { Handler() }\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "head")
	write("new_test.go", "package p\nimport \"testing\"\nfunc TestDirty(t *testing.T) { Entry() }\n")
	var out bytes.Buffer
	command := newRoot()
	command.SetOut(&out)
	command.SetArgs([]string{"--repo", root, "compare", "--base", "HEAD^", "--review-evidence"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Changes      []revisionEvidenceChange `json:"changes"`
		BaseCoverage revisionCallCoverage     `json:"base_call_coverage"`
		HeadCoverage revisionCallCoverage     `json:"head_call_coverage"`
		Depth        int                      `json:"upstream_depth"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Depth != 3 ||
		report.BaseCoverage.Observed != 7 || report.BaseCoverage.Resolved != 6 ||
		report.HeadCoverage.Observed != 7 || report.HeadCoverage.Resolved != 6 ||
		!slices.Equal(report.BaseCoverage.ByExtension, report.HeadCoverage.ByExtension) ||
		!slices.Equal(report.BaseCoverage.ByExtension, []revisionExtensionCoverage{{Extension: ".go", Observed: 7, Resolved: 6, Typed: 6, Dynamic: 1}}) {
		t.Fatalf("wrong scope or coverage: %v %s", err, &out)
	}
	for _, change := range report.Changes {
		if change.Name != "Target" {
			continue
		}
		for _, item := range []struct {
			side *revisionEvidenceSide
			test revisionCaller
		}{{change.Base, revisionCaller{"old_test.go", "TestOld", 3}}, {change.Head, revisionCaller{"new_test.go", "TestNew", 3}}} {
			want := []revisionCaller{{"caller.go", "Entry", 2}, {"caller.go", "Handler", 3}, item.test}
			if item.side == nil || item.side.Upstream == nil {
				t.Fatalf("missing committed upstream evidence: %s", &out)
			}
			upstream := item.side.Upstream
			if !upstream.Truncated || len(upstream.TestPaths) != 1 || !slices.Equal(upstream.TestPaths[0], want) ||
				len(upstream.Paths) != 2 || !slices.Equal(upstream.Paths[0], want[:2]) || strings.Contains(out.String(), "TestDirty") {
				t.Fatalf("incorrect bounded paths: %s", &out)
			}
		}
		return
	}
	t.Fatalf("changed target missing: %s", &out)
}
