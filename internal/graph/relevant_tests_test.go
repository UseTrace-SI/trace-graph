//go:build !treesitter

package graph

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

// testsFor commits before and then after, and returns the answer for the
// change between them. An empty after removes the file.
func testsFor(t *testing.T, before, after map[string]string, depth int) *RelevantTests {
	t.Helper()
	root := revisionTestRepo(t)
	for name, src := range before {
		revisionTestWrite(t, root, name, src)
	}
	base := revisionTestCommit(t, root)
	for name, src := range after {
		if src == "" {
			revisionTestGit(t, root, "rm", "-q", name)
			continue
		}
		revisionTestWrite(t, root, name, src)
	}
	head := revisionTestCommit(t, root)
	pair, err := PrepareRevisionPair(context.Background(), root, base, head)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := pair.AnalyzeForTests(context.Background(), "head", db); err != nil {
		t.Fatal(err)
	}
	out, err := pair.TestsForChange(context.Background(), db, depth)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// describeTests renders an answer as one line per link.
func describeTests(out *RelevantTests) []string {
	var lines []string
	names := map[string]CandidateTest{}
	for _, test := range out.Tests {
		names[test.ID] = test
	}
	for _, code := range out.Changed {
		name := code.Name
		if name == "" {
			name = "(" + code.File + ")"
		}
		if len(code.Tests) == 0 {
			lines = append(lines, name+" <- none")
		}
		for _, link := range code.Tests {
			test := names[link.Test]
			line := fmt.Sprintf("%s <- %s %s %d", name, test.Name, link.Evidence, link.Distance)
			if link.Named {
				line += " named"
			}
			if test.Scope != "test" {
				line += " " + test.Scope
			}
			lines = append(lines, line)
		}
	}
	for _, ref := range out.Removed {
		lines = append(lines, "removed "+ref.Name)
	}
	for _, ref := range out.ChangedTests {
		line := "edited test " + ref.Name
		if ref.Scope != "test" {
			line = "edited " + ref.Scope + " " + ref.Name
		}
		lines = append(lines, line)
	}
	for _, skipped := range out.Skipped {
		lines = append(lines, "skipped "+skipped.File+" "+skipped.Reason)
	}
	return lines
}

func expectTests(t *testing.T, out *RelevantTests, want ...string) {
	t.Helper()
	if got := describeTests(out); !slices.Equal(got, want) {
		t.Errorf("relevant tests:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

const goModule = "module example.com/shop\n\ngo 1.24\n"

func TestRelevantGoTests(t *testing.T) {
	before := map[string]string{
		"go.mod":        goModule,
		"billing/a.go":  "package billing\n\nfunc Retry(n int) int { return wait(n) }\n\nfunc wait(n int) int { return n * 2 }\n",
		"billing/b.go":  "package billing\n\nimport \"example.com/shop/format\"\n\nfunc Bill(n int) string { return format.Money(Retry(n)) }\n",
		"format/f.go":   "package format\n\nimport \"strconv\"\n\nfunc Money(n int) string { return strconv.Itoa(n) }\n",
		"api/server.go": "package api\n\nimport \"example.com/shop/billing\"\n\ntype Server struct{}\n\nfunc (Server) Charge(n int) string { return billing.Bill(n) }\n",
		"billing/a_test.go": "package billing\n\nimport \"testing\"\n\nfunc TestRetry(t *testing.T) { check(t) }\n\nfunc check(t *testing.T) {\n\tif Retry(1) != 2 {\n\t\tt.Fatal()\n\t}\n}\n\n" +
			"func TestWait(t *testing.T) {\n\tt.Run(\"twice\", func(t *testing.T) { wait(1) })\n}\n\nfunc Testlower(t *testing.T) { wait(1) }\n\nfunc TestMain(m *testing.M) { wait(1) }\n\nfunc BenchmarkWait(b *testing.B) { wait(1) }\n\nfunc FuzzWait(f *testing.F) { wait(1) }\n\nfunc ExampleRetry() { Retry(1) }\n",
		// It passes and has nothing to do with the change.
		"format/f_test.go": "package format\n\nimport \"testing\"\n\nfunc TestMoney(t *testing.T) { Money(1) }\n",
		"api/api_test.go":  "package api\n\nimport \"testing\"\n\nfunc TestCharge(t *testing.T) { Server{}.Charge(1) }\n",
	}
	after := map[string]string{"billing/a.go": strings.Replace(before["billing/a.go"], "n * 2", "n * 3", 1)}
	out := testsFor(t, before, after, 5)
	expectTests(t, out,
		"wait <- TestWait typed 1 named",
		"wait <- FuzzWait typed 1 named",
		"wait <- ExampleRetry typed 2 named",
		"wait <- TestRetry typed 3 named",
		"wait <- TestCharge typed 4",
	)
	code := out.Changed[0]
	if code.CallerCount != 3 || code.Callers[0].Name != "Retry" || code.Callers[1].Name != "Bill" || code.Callers[2].Name != "Server.Charge" || code.More {
		t.Errorf("callers: %d %+v", code.CallerCount, code.Callers)
	}
	for _, test := range out.Tests {
		if want := "example.com/shop/" + strings.Split(test.File, "/")[0]; test.Package != want {
			t.Errorf("%s is in package %s", test.Name, test.Package)
		}
	}
	if how := code.Tests[4].How; how != "reaches it through Server.Charge, then Bill, then Retry" {
		t.Errorf("how: %s", how)
	}
	// Two calls away the test through the API is out of reach, and that is said.
	near := testsFor(t, before, after, 2)
	if code := near.Changed[0]; len(code.Tests) != 3 || !code.More {
		t.Errorf("within two calls: %v, more %v", describeTests(near), code.More)
	}
}

// What a package's init or TestMain runs is run before each of its tests.
func TestRelevantGoTestsThroughPackageSetup(t *testing.T) {
	before := map[string]string{
		"go.mod":           goModule,
		"conf/conf.go":     "package conf\n\nvar limit int\n\nfunc init() { limit = load() }\n\nfunc load() int { return 1 }\n\nfunc idle() {}\n",
		"conf/use_test.go": "package conf\n\nimport \"testing\"\n\nfunc TestLimit(t *testing.T) {\n\tif limit != 1 {\n\t\tt.Fatal()\n\t}\n}\n",
		"db/db.go":         "package db\n\nfunc Open() {}\n",
		"db/main_test.go":  "package db\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { Open(); m.Run() }\n",
		"db/query_test.go": "package db\n\nimport \"testing\"\n\nfunc TestQuery(t *testing.T) {}\n",
	}
	edit := func(name, old, new string) map[string]string {
		return map[string]string{name: strings.Replace(before[name], old, new, 1)}
	}
	out := testsFor(t, before, edit("conf/conf.go", "return 1", "return 2"), 5)
	expectTests(t, out, "load <- use_test.go import 1 file")
	if links := out.Changed[0].Tests; len(links) != 1 || links[0].How != "runs it before its tests, through init" {
		t.Errorf("links: %+v", links)
	}
	expectTests(t, testsFor(t, before, edit("conf/conf.go", "load() }", "load() + 1 }"), 5), "init <- use_test.go import 1 file")
	expectTests(t, testsFor(t, before, edit("db/db.go", "{}", "{ _ = 1 }"), 5), "Open <- query_test.go import 1 file")
	expectTests(t, testsFor(t, before, edit("conf/conf.go", "idle() {}", "idle() { _ = 1 }"), 5), "idle <- none")
}

// A test that ignores its parameter need not name it.
func TestRelevantGoTestsWithUnnamedParameter(t *testing.T) {
	before := map[string]string{
		"go.mod":      goModule,
		"a/a.go":      "package a\n\nfunc Quiet() {}\n",
		"a/b_test.go": "package a\n\nimport \"testing\"\n\nfunc TestQuiet(*testing.T) { Quiet() }\n\nfunc TestHelper(int) { Quiet() }\n",
	}
	expectTests(t, testsFor(t, before, map[string]string{"a/a.go": "package a\n\nfunc Quiet() { _ = 1 }\n"}, 5), "Quiet <- TestQuiet typed 1")
}

// One generated bundle must not hide the tests of everything else.
func TestRelevantTestsLeaveOutOversizedSources(t *testing.T) {
	bundle := strings.Repeat("var a = 1;\n", maxSourceBytes/11+1)
	before := map[string]string{
		"go.mod":      goModule,
		"a/a.go":      "package a\n\nfunc F() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n",
		"bundle.js":   bundle,
	}
	after := map[string]string{"a/a.go": strings.Replace(before["a/a.go"], "1", "2", 1)}
	expectTests(t, testsFor(t, before, after, 5), "F <- TestF typed 1 named")
	after["bundle.js"] = bundle + "var b = 1;\n"
	expectTests(t, testsFor(t, before, after, 5), "F <- TestF typed 1 named", "skipped bundle.js limit")
}

// Nothing shows which class a call on self reaches, so it counts as unknown.
func TestCallsOnSelfAreUnknownCalls(t *testing.T) {
	before := map[string]string{
		"repo.py":      "class Repo:\n    def get(self):\n        return self._load()\n\n    def _load(self):\n        return 1\n",
		"test_repo.py": "from repo import Repo\n\ndef test_get():\n    assert Repo().get() == 1\n",
	}
	out := testsFor(t, before, map[string]string{"repo.py": strings.Replace(before["repo.py"], "return 1", "return 2", 1)}, 5)
	expectTests(t, out, "Repo._load <- test_repo.py import 1 named file")
	if n := out.Changed[0].UnknownCalls; n != 1 {
		t.Errorf("unknown calls: %d, want 1", n)
	}
}

// Building a table of commands runs none of them. A test that builds it says
// nothing about one command, unless it is that command's own test.
func TestStoredFunctionsAreNotCalls(t *testing.T) {
	before := map[string]string{
		"go.mod":           goModule,
		"cmd/root.go":      "package cmd\n\ntype Command struct{ Run func() int }\n\nfunc Root() []Command { return []Command{billCommand(), formatCommand()} }\n",
		"cmd/bill.go":      "package cmd\n\nfunc billCommand() Command {\n\treturn Command{Run: func() int { return bill(1) }}\n}\n\nfunc bill(n int) int { return n }\n",
		"cmd/format.go":    "package cmd\n\nfunc formatCommand() Command { return Command{Run: func() int { return 0 }} }\n",
		"cmd/hooks.go":     "package cmd\n\nimport \"net/http\"\n\nvar onExit func()\n\ntype app struct{ stop func() }\n\nfunc (a *app) register(mux *http.ServeMux) {\n\ta.stop = func() { field() }\n\tmux.HandleFunc(\"/x\", func(http.ResponseWriter, *http.Request) { handler() })\n\teach(func() { callback() })\n\tlocal := func() { variable() }\n\tlocal()\n}\n\nfunc later() func() { return func() { returned() } }\n\nfunc each(f func()) { f() }\n\nfunc field()    {}\nfunc handler()  {}\nfunc callback() {}\nfunc variable() {}\nfunc returned() {}\n",
		"cmd/root_test.go": "package cmd\n\nimport \"testing\"\n\nfunc TestRootHasNames(t *testing.T) { Root() }\n",
		"cmd/bill_test.go": "package cmd\n\nimport \"testing\"\n\nfunc TestBill(t *testing.T) { Root()[0].Run() }\n",
		"cmd/hooks_test.go": "package cmd\n\nimport (\n\t\"net/http\"\n\t\"testing\"\n)\n\nfunc TestRegister(t *testing.T) { (&app{}).register(http.NewServeMux()); later() }\n\n" +
			"func TestTable(t *testing.T) {\n\tfor _, c := range []Command{{Run: func() int { return bill(2) }}} {\n\t\tc.Run()\n\t}\n}\n",
	}
	after := map[string]string{"cmd/bill.go": strings.Replace(before["cmd/bill.go"], "int { return n }", "int { return n + 0 }", 1),
		"cmd/hooks.go": strings.NewReplacer("field()    {}", "field()    { _ = 1 }", "handler()  {}", "handler()  { _ = 1 }", "callback() {}", "callback() { _ = 1 }", "variable() {}", "variable() { _ = 1 }", "returned() {}", "returned() { _ = 1 }").Replace(before["cmd/hooks.go"])}
	out := testsFor(t, before, after, 5)
	expectTests(t, out,
		"bill <- TestTable typed 1", // its own table of cases
		"bill <- TestBill dynamic 3 named",
		"bill <- TestRootHasNames dynamic 3",
		"field <- TestRegister dynamic 2 named",
		"handler <- TestRegister dynamic 2 named",
		"callback <- TestRegister typed 2 named",
		"variable <- TestRegister typed 2 named",
		"returned <- TestRegister dynamic 2 named",
	)
	if how := out.Changed[0].Tests[2].How; how != "reaches it through Root, then billCommand; billCommand only hands the next function on, so that may not have run" {
		t.Errorf("how: %s", how)
	}
}

// An interface call may reach any implementation, and a test that passes in
// a double reaches none of the real ones.
func TestInterfaceCallsAreOnlyPossible(t *testing.T) {
	before := map[string]string{
		"go.mod":            goModule,
		"send/send.go":      "package send\n\ntype Sender interface{ Send(int) int }\n\nfunc Charge(s Sender, n int) int { return s.Send(n) }\n",
		"send/http.go":      "package send\n\ntype HTTP struct{ url string }\n\nfunc (h HTTP) Send(n int) int { return n }\n",
		"send/send_test.go": "package send\n\nimport \"testing\"\n\ntype fake struct{}\n\nfunc (fake) Send(n int) int { return 0 }\n\nfunc TestCharge(t *testing.T) { Charge(fake{}, 1) }\n",
		"send/http_test.go": "package send\n\nimport \"testing\"\n\nfunc TestHTTP(t *testing.T) { HTTP{}.Send(1) }\n",
	}
	out := testsFor(t, before, map[string]string{"send/http.go": strings.Replace(before["send/http.go"], "return n ", "return n + 0 ", 1)}, 5)
	expectTests(t, out, "HTTP.Send <- TestHTTP typed 1 named", "HTTP.Send <- TestCharge dynamic 2")
	if code := out.Changed[0]; code.UnknownCalls != 0 || code.Callers[0].Evidence != EvidenceDynamic {
		t.Errorf("a call with known implementations was counted as unknown: %+v", code)
	}
	// A changed type stands for its methods; its declaration runs with any
	// test of the package.
	out = testsFor(t, before, map[string]string{"send/http.go": strings.Replace(before["send/http.go"], "url string", "url, key string", 1)}, 5)
	expectTests(t, out, "HTTP <- TestHTTP typed 1 named", "HTTP <- TestCharge dynamic 2")
}

func TestRelevantPythonTests(t *testing.T) {
	before := map[string]string{
		"src/retry.py":     "LIMIT = 3\n\ndef backoff(n):\n    # doubles\n    return 2 ** n\n\n\n@cached\ndef unused(n):\n    return n\n\n\nclass Client:\n    timeout = 5\n\n    def charge(self, amount):\n        return backoff(amount)\n",
		"src/other.py":     "def other():\n    return 1\n",
		"src/__init__.py":  "",
		"tests/helpers.py": "from src.retry import backoff\n\ndef run():\n    return backoff(1)\n",
		"tests/test_retry.py": "import pytest\nfrom src.retry import backoff, Client\n\ndef test_backoff():\n    assert backoff(1) == 2\n\nclass TestClient:\n    def test_charge(self):\n        client = Client()\n        assert client.charge(1) == 2\n\n    def helper(self):\n        backoff(1)\n\n" +
			"def test_outer():\n    def test_inner():\n        backoff(1)\n    test_inner()\n",
		"tests/test_through.py": "from tests.helpers import run\n\ndef test_run():\n    run()\n",
		"tests/test_other.py":   "from src.other import other\n\ndef test_other():\n    assert other() == 1\n\ndef test_card(card):\n    card.charge(1)\n",
		"checks/case.py":        "import unittest\nfrom src.retry import backoff\n\nclass Base(unittest.TestCase):\n    pass\n\nclass Retry(Base):\n    def test_twice(self):\n        backoff(2)\n\nclass Plain:\n    def test_nothing(self):\n        backoff(2)\n",
	}
	edit := func(replacements ...string) map[string]string {
		return map[string]string{"src/retry.py": strings.NewReplacer(replacements...).Replace(before["src/retry.py"])}
	}
	expectTests(t, testsFor(t, before, edit("2 ** n", "3 ** n"), 5),
		"backoff <- test_backoff import 1 named",
		"backoff <- Retry.test_twice import 1",
		"backoff <- test_run import 2",
		"backoff <- test_outer lexical 2 named", // through the function inside it
	)
	expectTests(t, testsFor(t, before, edit("return backoff(amount)", "return backoff(amount + 1)"), 5),
		"Client.charge <- TestClient.test_charge dynamic 1 named")
	expectTests(t, testsFor(t, before, edit("timeout = 5", "timeout = 6"), 5),
		"Client <- TestClient.test_charge import 1 named")
	// Code outside any function runs when a test's file loads it.
	expectTests(t, testsFor(t, before, edit("LIMIT = 3", "LIMIT = 4"), 5),
		"(src/retry.py) <- test_retry.py import 1 named file",
		"(src/retry.py) <- case.py import 1 file")
	// A decorator belongs to its function, and a comment to nothing.
	expectTests(t, testsFor(t, before, edit("@cached", "@cached_twice"), 5), "unused <- test_retry.py naming 1 named file")
	expectTests(t, testsFor(t, before, edit("# doubles", "# grows"), 5))
}

func TestRelevantJavaScriptTests(t *testing.T) {
	before := map[string]string{
		"src/retry.ts":  "export function backoff(n: number) {\n  return 2 ** n;\n}\nexport const wait = (n: number) => backoff(n);\n",
		"src/config.ts": "export const limits = { retries: 3 };\n",
		"src/global.test.ts": "import { backoff } from './retry';\nimport { limits } from './config';\nbeforeEach(() => { backoff(0); });\ndescribe('retry', () => {\n  beforeEach(() => { backoff(9); });\n  describe(`nested`, () => {\n    it('grows', () => { backoff(1); });\n    it.each([\n      [1, 2],\n    ])('gives %i for %i', (n, want) => { backoff(n); });\n" +
			"    test.only(\"alone\", async () => { await backoff(1); });\n    it.skip('later', () => { backoff(1); });\n    it.todo('one day');\n    it('has options', { timeout: 5 }, () => { backoff(1); });\n    it('is off', { skip: true }, () => { backoff(1); });\n    xit('is off too', () => { backoff(1); });\n    it.skipIf(slow)('runs sometimes', () => { backoff(1); });\n  });\n});\nit(title(), () => { backoff(1); });\n",
		"src/node.test.mjs":   "import test, { describe } from 'node:test';\nimport { backoff } from './retry.ts';\nawait test('waits', () => { backoff(1); });\ndescribe('group', () => {\n  test('inner', () => backoff(2));\n});\n",
		"src/play.spec.ts":    "import { test } from '@playwright/test';\nimport { wait } from './retry';\ntest.describe('page', () => {\n  test('opens', async ({ page }) => { wait(1); });\n});\n",
		"src/local.test.ts":   "import { backoff } from './retry';\nconst it = (name: string, run: () => void) => {};\nfunction test(name: string, run: () => void) {}\nit('is not a test', () => { backoff(1); });\ntest('nor this', () => { backoff(1); });\n",
		"src/other.test.ts":   "import { limits } from './config';\nit('has limits', () => { expect(limits.retries).toBe(3); });\n",
		"src/notatest.ts":     "import { backoff } from './retry';\nit('is ordinary code', () => { backoff(1); });\n",
		"src/typed.test-d.ts": "import { backoff } from './retry';\n",
	}
	out := testsFor(t, before, map[string]string{"src/retry.ts": strings.Replace(before["src/retry.ts"], "2 ** n", "3 ** n", 1)}, 5)
	expectTests(t, out,
		"backoff <- retry > nested > grows import 1",
		"backoff <- retry > nested > gives %i for %i import 1",
		"backoff <- retry > nested > alone import 1",
		"backoff <- retry > nested > has options import 1",
		"backoff <- retry > nested > runs sometimes import 1",
		"backoff <- it import 1", // its title is computed
		"backoff <- waits import 1",
		"backoff <- group > inner import 1",
		"backoff <- page > opens lexical 2",
		"backoff <- retry import 1 suite", // a hook of the suite
	)
	runners := map[string]string{}
	for _, test := range out.Tests {
		runners[test.Name] = test.Runner
		if test.Pattern != strings.Contains(test.Name, "%i") {
			t.Errorf("%s: pattern %v", test.Name, test.Pattern)
		}
		if test.Name == "it" && test.Titles != nil {
			t.Errorf("a computed title was read as %v", test.Titles)
		}
	}
	for name, want := range map[string]string{"retry > nested > grows": "javascript", "waits": "javascript:node", "page > opens": "javascript:playwright"} {
		if runners[name] != want {
			t.Errorf("%s runs with %q, want %q", name, runners[name], want)
		}
	}
	expectTests(t, testsFor(t, before, map[string]string{"src/config.ts": "export const limits = { retries: 4 };\n"}, 5),
		"(src/config.ts) <- global.test.ts import 1 file",
		"(src/config.ts) <- other.test.ts import 1 file")
}

// What a change touched follows from both versions of a file, not from where
// its lines happen to be.
func TestWhatChanged(t *testing.T) {
	names := func(out *RelevantTests) string {
		var all []string
		for _, code := range out.Changed {
			name := code.Name
			if name == "" {
				name = "(" + code.File + ")"
			}
			for i, lines := range code.Changed {
				if i == 0 {
					name += " "
				} else {
					name += ","
				}
				name += fmt.Sprintf("%d-%d", lines.Start, lines.End)
			}
			all = append(all, name)
		}
		for _, ref := range out.Removed {
			all = append(all, "removed "+ref.Name)
		}
		for _, ref := range out.ChangedTests {
			all = append(all, "test "+ref.Name)
		}
		return strings.Join(all, "; ")
	}
	python := "import os\nimport sys\n\n@app.route(\n    \"/x\",\n    methods=[\"GET\"],\n)\ndef one(n):\n    a = n  # first\n    # why\n    b = a\n    return b\n\n\nclass Two:\n    size = 1\n\n    @property\n    def three(self):\n        return 3\n\n    def four(self):\n        return 4\n"
	typescript := "import { x } from './x';\nexport class A {\n  @Input() name: string;\n  @Get(':id')\n  find() { return 1; }\n\n  other() { return 2; }\n}\nexport function outer() {\n  const inner = () => {\n    return 1;\n  };\n  return inner;\n}\n"
	golang := "package a\n\nimport \"embed\"\n\n//go:embed x\nvar files embed.FS\n\n// One counts.\nfunc One() int { return 1 }\n\ntype T struct {\n\ta int\n\tb int\n}\n\nfunc (T) Two() int {\n\treturn 2\n}\n"
	for _, c := range []struct{ name, file, before, old, new, want string }{
		{"the last statement goes", "a.py", python, "    b = a\n    return b\n", "    b = a\n", "one 11-11"},
		{"a line becomes a comment", "a.py", python, "    b = a\n", "    # b = a\n", "one 11-11"},
		{"a comment goes", "a.py", python, "    # why\n", "", ""},
		{"a comment changes after code", "a.py", python, "# first", "# the first", ""},
		{"an import goes", "a.py", python, "import sys\n", "", "(a.py) 1-1"},
		{"an import changes", "a.py", python, "import sys\n", "import re\n", "(a.py) 2-2"},
		{"a decorator's argument changes", "a.py", python, "[\"GET\"]", "[\"POST\"]", "one 6-6"},
		{"a decorator goes", "a.py", python, "    @property\n", "", "Two.three 18-18"},
		{"a class attribute changes", "a.py", python, "size = 1", "size = 2", "Two 16-16"},
		{"a function gets another name", "a.py", python, "def four", "def fourth", "Two.fourth 22-22; removed Two.four"},
		{"a function goes", "a.py", python, "\n    def four(self):\n        return 4\n", "", "removed Two.four"},
		{"functions swap places", "a.py", python, "    @property\n    def three(self):\n        return 3\n\n    def four(self):\n        return 4\n", "    def four(self):\n        return 4\n\n    @property\n    def three(self):\n        return 3\n", ""},
		{"a member's decorator is not the next one's", "a.ts", typescript, "@Input() name", "@Output() name", "A 3-3"},
		{"a method's decorator", "a.ts", typescript, "':id'", "':name'", "A.find 4-4"},
		{"a function inside another", "a.ts", typescript, "    return 1;", "    return 2;", "inner 11-11"},
		{"a directive changes", "a.go", golang, "//go:embed x", "//go:embed y", "files 5-5"},
		{"documentation changes", "a.go", golang, "// One counts.", "// One is one.", ""},
		{"a field goes", "a.go", golang, "\tb int\n", "", "T 12-12"},
		{"a method's statement changes", "a.go", golang, "return 2", "return 3", "T.Two 17-17"},
		{"a test changes", "a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { println(1) }\n", "println(1)", "println(2)", "test TestA"},
	} {
		if strings.Count(c.before, c.old) != 1 {
			t.Fatalf("%s: %q is not in the source once", c.name, c.old)
		}
		out := testsFor(t, map[string]string{"go.mod": goModule, "x.py": "", c.file: c.before}, map[string]string{c.file: strings.Replace(c.before, c.old, c.new, 1)}, 5)
		if got := names(out); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}

	// A Go declaration can move to another file of its package, and a file
	// can get another name.
	two := map[string]string{"go.mod": goModule, "a/x.go": "package a\n\nfunc One() int { return 1 }\n\nfunc Two() int { return 2 }\n", "a/y.go": "package a\n\nfunc Three() int { return 3 }\n"}
	moved := map[string]string{"a/x.go": "package a\n\nfunc One() int { return 1 }\n", "a/y.go": "package a\n\nfunc Three() int { return 3 }\n\nfunc Two() int { return 2 }\n"}
	if got := names(testsFor(t, two, moved, 5)); got != "" {
		t.Errorf("a function that only moved: %q", got)
	}
	moved["a/y.go"] = strings.Replace(moved["a/y.go"], "return 2", "return 22", 1)
	if got := names(testsFor(t, two, moved, 5)); got != "Two 5-5" {
		t.Errorf("a function that moved and changed: %q", got)
	}
	// The same body for another platform is not the one that was there.
	platforms := map[string]string{"go.mod": goModule, "a/x_linux.go": "package a\n\nfunc One() int { return 1 }\n", "a/x_windows.go": "package a\n\nfunc One() int { return 2 }\n"}
	if got := names(testsFor(t, platforms, map[string]string{"a/x_linux.go": "package a\n\nfunc One() int { return 2 }\n", "a/x_windows.go": "package a\n\nfunc One() int { return 3 }\n"}, 5)); got != "One 3-3; One 3-3" {
		t.Errorf("one function for each platform: %q", got)
	}
}

// Code that a function only hands on may not run with it.
func TestChangesInFunctionsHandedOn(t *testing.T) {
	before := map[string]string{
		"go.mod":            goModule,
		"cmd/a.go":          "package cmd\n\ntype Command struct{ Use string; Run func() int }\n\nfunc Bill() Command {\n\treturn Command{\n\t\tUse: \"bill\",\n\t\tRun: func() int {\n\t\t\treturn 1\n\t\t},\n\t}\n}\n\nvar Late = Command{Run: func() int { return 2 }}\n",
		"cmd/a_test.go":     "package cmd\n\nimport \"testing\"\n\nfunc TestBill(t *testing.T) { Bill().Run() }\n",
		"cmd/b_test.go":     "package cmd\n\nimport \"testing\"\n\nfunc TestNames(t *testing.T) { Bill() }\n",
		"src/cache.py":      "def cached(fn):\n    def wrapper(*args):\n        return fn(*args)\n    return wrapper\n",
		"src/test_cache.py": "from src.cache import cached\n\ndef test_cached():\n    assert cached(len)([]) == 0\n",
	}
	expectTests(t, testsFor(t, before, map[string]string{"cmd/a.go": strings.Replace(before["cmd/a.go"], "return 1", "return 3", 1)}, 5),
		"Bill <- TestBill dynamic 1 named", "Bill <- TestNames dynamic 1")
	expectTests(t, testsFor(t, before, map[string]string{"cmd/a.go": strings.Replace(before["cmd/a.go"], "\"bill\"", "\"pay\"", 1)}, 5),
		"Bill <- TestBill typed 1 named", "Bill <- TestNames typed 1")
	expectTests(t, testsFor(t, before, map[string]string{"cmd/a.go": strings.Replace(before["cmd/a.go"], "return 2", "return 3", 1)}, 5),
		"Late <- a_test.go dynamic 1 named file", "Late <- b_test.go dynamic 1 file")
	out := testsFor(t, before, map[string]string{"src/cache.py": strings.Replace(before["src/cache.py"], "return fn(*args)", "return fn(*args) or 0", 1)}, 5)
	expectTests(t, out, "wrapper <- test_cached dynamic 2 named")
	if how := out.Changed[0].Tests[0].How; how != "reaches it through cached; cached only hands the next function on, so that may not have run" {
		t.Errorf("how: %s", how)
	}
}

func TestWhatHasNoTests(t *testing.T) {
	before := map[string]string{
		"go.mod":           goModule,
		"a/a.go":           "package a\n\nconst limit = 3\n\nfunc Kept() int { return limit }\n\nfunc Dropped() int { return 1 }\n\nfunc Moves() int {\n\treturn 2\n}\n",
		"a/gone.go":        "package a\n\ntype Old struct{}\n\nfunc (Old) Run() {}\n",
		"a/a_test.go":      "package a\n\nimport \"testing\"\n\nfunc TestKept(t *testing.T) { Kept() }\n\nfunc helper() int { return 1 }\n",
		"lib/tool.rb":      "def tool(n)\n  n + 1\nend\n",
		"lib/tool_test.rb": "def test_tool\n  tool(1)\nend\n",
		"notes.md":         "one\n",
		"vendor/v/v.go":    "package v\n\nfunc V() {}\n",
		"logo.bin":         "\x00\x01",
		".traceignore":     "secret/\n",
		"secret/s.go":      "package secret\n\nfunc S() {}\n",
		"empty.py":         "",
	}
	out := testsFor(t, before, map[string]string{
		// Dropped goes, and Moves only moves.
		"a/a.go":      "package a\n\nconst limit = 4\n\nfunc Moves() int {\n\treturn 2\n}\n\nfunc Kept() int { return limit }\n",
		"a/gone.go":   "",
		"a/a_test.go": strings.NewReplacer("{ Kept() }", "{ Kept(); Kept() }", "return 1", "return 2").Replace(before["a/a_test.go"]),
		"lib/tool.rb": "def tool(n)\n  n + 2\nend\n",
		"notes.md":    "two\n",
		"logo.bin":    "\x00\x02",
		"secret/s.go": "package secret\n\nfunc S() { println() }\n",
	}, 5)
	expectTests(t, out,
		"limit <- TestKept typed 2 named",
		"(lib/tool.rb) <- none",
		"removed Dropped",
		"removed Old",
		"removed Old.Run",
		"edited test TestKept",
		"edited helper helper",
		"skipped logo.bin unsupported_language",
		"skipped notes.md unsupported_language",
		"skipped secret/s.go excluded",
	)
	for _, code := range out.Changed {
		if code.File == "lib/tool.rb" && code.Calls != "none" {
			t.Errorf("Ruby calls are said to be found by %s", code.Calls)
		}
	}
	// A report of the run names a changed test like any other.
	if test := out.ChangedTests[0]; test.Runner != "go" || test.Package != "example.com/shop/a" || test.File != "a/a_test.go" || test.Line != 5 {
		t.Errorf("the changed test is described as %+v", test)
	}
}

// A changed constant or variable belongs to the tests that use it. Another
// test of the package only loads it.
func TestRelevantTestsOfGoValues(t *testing.T) {
	before := map[string]string{
		"go.mod": goModule,
		"a/a.go": "package a\n\nconst limit = 3\n\nconst (\n\tfirst = iota + limit\n\tdouble\n)\n\nvar table = map[string]func() int{\"x\": func() int { return late }}\n\nvar late = 1\n\nvar alone = 1\n\nconst Shared = 1\n\n" +
			"func Under(n int) bool { return n < double }\n\nfunc Other() int {\n\tlimit := 5\n\treturn limit\n}\n\nfunc Pick(name string) int { return table[name]() }\n",
		"b/b.go":      "package b\n\nimport \"example.com/shop/a\"\n\nfunc Use() int { return a.Shared }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestUnder(t *testing.T) { Under(1) }\n\nfunc TestOther(t *testing.T) { Other() }\n\nfunc TestPick(t *testing.T) { Pick(\"x\") }\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) { Use() }\n",
	}
	change := strings.NewReplacer("limit = 3", "limit = 4", "late = 1", "late = 2", "alone = 1", "alone = 2", "Shared = 1", "Shared = 2")
	expectTests(t, testsFor(t, before, map[string]string{"a/a.go": change.Replace(before["a/a.go"])}, 5),
		"limit <- TestUnder typed 3 named",
		// The function that reads it is only kept in a table.
		"late <- TestPick dynamic 3 named",
		"alone <- a_test.go import 1 named file",
		"Shared <- TestUse typed 2",
		"Shared <- a_test.go import 1 named file",
	)
}

// A type without code of its own needs no test; one with initial values or a
// class body does.
func TestDeclarationsWithoutCode(t *testing.T) {
	before := map[string]string{
		"go.mod":      goModule,
		"a/a.go":      "package a\n\ntype T struct {\n\tA int\n}\n\ntype I interface {\n\tRun()\n}\n\nvar limit = 3\n",
		"web/a.ts":    "export interface Shape {\n  a: string;\n}\n\nexport type Name = 'a';\n\nexport declare class Known {\n  a: string;\n}\n\nexport enum Color {\n  Red = 1,\n}\n\nexport class Box {\n  size = 1;\n}\n",
		"py/a.py":     "class Two:\n    size = 1\n",
		"rs/a.rs":     "pub struct S {\n    a: u8,\n}\n",
		"java/A.java": "public interface A {\n    int size = 1;\n}\n",
		"java/B.java": "public class B {\n    int size = 1;\n}\n",
	}
	after := map[string]string{}
	change := strings.NewReplacer("A int", "A string", "Run()", "Run() error", "limit = 3", "limit = 4", "a: string", "a: number", "'a'", "'b'", "Red = 1", "Red = 2", "size = 1", "size = 2", "a: u8", "a: u16")
	for name, text := range before {
		if name != "go.mod" {
			after[name] = change.Replace(text)
		}
	}
	var got []string
	for _, code := range testsFor(t, before, after, 5).Changed {
		got = append(got, fmt.Sprintf("%s %s %v", code.File, code.Name, code.DeclarationOnly))
	}
	want := []string{"a/a.go T true", "a/a.go I true", "a/a.go limit false", "java/A.java A false", "java/B.java B false", "py/a.py Two false", "rs/a.rs S true",
		"web/a.ts Shape true", "web/a.ts Name true", "web/a.ts Known true", "web/a.ts Color false", "web/a.ts Box false"}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// The index of a checkout answers like its commit.
func TestTestsForLinesOfTheIndex(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"go.mod":      goModule,
		"a/a.go":      "package a\n\nfunc One() int { return two() }\n\nfunc two() int { return 2 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { One() }\n",
	})
	read := func(file string) ([]byte, bool, error) {
		source, err := readTestFile(root, file)
		return source, err == nil, nil
	}
	out, err := TestsForLines(context.Background(), db, root, read, map[string][]LineRange{"a/a.go": {{5, 5}, {1, 2}}}, 5)
	if err != nil {
		t.Fatal(err)
	}
	expectTests(t, out, "(a/a.go) <- a_test.go import 1 named file", "two <- TestOne typed 2 named")
	if uses := out.Changed[1].Uses; len(uses) != 0 {
		t.Errorf("two uses %+v", uses)
	}
	out, err = TestsForLines(context.Background(), db, root, read, map[string][]LineRange{"a/a.go": {{3, 3}}, "missing.go": {{1, 1}}}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if uses := out.Changed[0].Uses; len(uses) != 1 || uses[0].Name != "two" || uses[0].Evidence != EvidenceTyped {
		t.Errorf("One uses %+v", uses)
	}
	if len(out.Skipped) != 1 || out.Skipped[0].File != "missing.go" {
		t.Errorf("a file that is not there: %+v", out.Skipped)
	}
}

func readTestFile(root, file string) ([]byte, error) {
	return os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
}
