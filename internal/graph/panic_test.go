package graph

import (
	"strings"
	"testing"
)

// A panic while analyzing one file used to crash the whole process from an
// index worker goroutine. It now leaves that file out with a warning and
// indexes everything else.
func TestAnalyzerPanicIsContainedToItsFile(t *testing.T) {
	r := newIncrementalRepo(t, map[string]string{
		"good.go": "package p\n\nfunc Good() {}\n",
		"bad.go":  "package p\n\nfunc Bad() {}\n",
	})
	analyzeHook = func(rel string) {
		if rel == "bad.go" {
			panic("injected parser bug")
		}
	}
	t.Cleanup(func() { analyzeHook = nil })
	report := r.analyze()
	if got := r.names(); got != "good.go:Good" {
		t.Fatalf("symbols after a contained panic: %s", got)
	}
	if len(report.Warnings) != 1 || report.Warnings[0].Path != "bad.go" || !strings.Contains(report.Warnings[0].Warning, "analyzer panic in bad.go: injected parser bug") {
		t.Fatalf("warnings: %+v", report.Warnings)
	}

	// Once the analyzer no longer fails on the changed file, it is indexed.
	analyzeHook = nil
	r.write("bad.go", "package p\n\nfunc Bad() { Good() }\n")
	report = r.analyze()
	if got := r.names(); got != "bad.go:Bad,good.go:Good" {
		t.Fatalf("symbols after the fix: %s", got)
	}
	if len(report.Warnings) != 0 {
		t.Fatalf("stale warning: %+v", report.Warnings)
	}
}

func TestAnalyzeContainedReportsThePanickingFile(t *testing.T) {
	analyzeHook = func(string) { panic("boom") }
	t.Cleanup(func() { analyzeHook = nil })
	_, err := analyzeContained("/repo", "x.go", "x.go", []byte("package x\n"), &fileBatch{rel: "x.go"})
	if err == nil || err.Error() != "analyzer panic in x.go: boom" {
		t.Fatalf("err = %v", err)
	}
}

// FuzzParseFile feeds arbitrary bytes to every analyzer. Analyzers must
// return (an error at most) rather than panic, for any extension.
func FuzzParseFile(f *testing.F) {
	for _, seed := range []string{
		"package p\n\nfunc A() { go func() { B() }() }\n\nvar x = func() int { return C() }()\n",
		"package p\nfunc (r *T) M[K comparable]() { defer r.N() }\n",
		"package p\nvar _ = register(\"x\", handler)\n",
		"export const f = async (a) => { await g(a) }\nclass K extends Base { m() { this.n() } }\n",
		"def f(x):\n    return g(x)\n\nclass C(Base):\n    pass\n",
		"fn main() { let x = foo::bar(); }\nimpl T for U {}\n",
		"public class A { void m() { b(); } }\n",
		"/* unterminated",
		"\"unterminated string",
		"",
	} {
		for _, ext := range []byte{0, 1, 2, 3, 4, 5} {
			f.Add(ext, []byte(seed))
		}
	}
	exts := []string{".go", ".ts", ".py", ".rs", ".java", ".rb", ".c", ".js"}
	f.Fuzz(func(t *testing.T, ext byte, src []byte) {
		if len(src) > 1<<16 {
			return
		}
		rel := "dir/f" + exts[int(ext)%len(exts)]
		b := &fileBatch{rel: rel}
		_, _ = analyzeFile("/repo", rel, rel, src, b)
	})
}
