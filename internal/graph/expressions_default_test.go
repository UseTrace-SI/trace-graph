//go:build !treesitter

package graph

import (
	"strings"
	"testing"
)

func TestJSExecutableCallSites(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"tool.ts": "export function convert(v = 0) { return v }\nexport function items() { return [] }\n",
		"run.ts": `import { convert, items } from "./tool"
function loops() {
  for (const row of items()) consume(row, convert(row))
  for (const { value, codes: [first] } of items()) convert(value)
  for (const key in items()) convert(key)
  return [...items(), {...convert()}]
}
function blocked() {
  for (const [convert] of items()) convert()
}
function annotated(a: { convert(): number }, b = convert(), c: { items(): number } = {}): Promise<{ v: number } | { reason: string }> {
  return {v:convert(b)}
}
function typed(): { details: { message: string } } {
  return { details: { message: convert() } }
}
function exact(): "some" {
  return convert()
}
function overloaded(): { convert(): number };
function overloaded() { return convert() }
function shadow(convert = convert()) {
  return convert()
}
`,
	})
	convert, items := lexEdge("tool.ts:convert:1"), lexEdge("tool.ts:items:2")
	got := goEdges(t, db, root, "call")
	expectEdges(t, got, map[string]goEdge{
		"loops->items@3": items, "loops->convert@3": convert, "loops->consume@3": lexEdge(""),
		"loops->items@4": items, "loops->convert@4": convert,
		"loops->items@5": items, "loops->convert@5": convert,
		"loops->items@6": items, "loops->convert@6": convert,
		"blocked->items@9": items, "blocked->convert@9": lexEdge(""),
		"annotated->convert@11": convert, "annotated->convert@12": convert,
		"typed->convert@15": convert, "exact->convert@18": convert,
		"overloaded->convert@21": convert, "shadow->convert@22": lexEdge(""), "shadow->convert@23": lexEdge(""),
	})
	for _, key := range []string{"annotated->items@11", "overloaded->convert@20"} {
		if _, ok := got[key]; ok {
			t.Errorf("type declaration produced a call %s", key)
		}
	}
}

func TestJSTemplateCallsOnlyInExpressions(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"show.js": "function print() {}\n" +
			"function show() {\n" +
			"  const label = `literal fake() \\${hidden()} ${print('sneaky()')} done`\n" +
			"  const nested = `${`inner ${print({v: '}'})} stillFake()`} ignored()`\n" +
			"  const complex = `${ /[}]/.test(v) ? print(/* } spoof() */) : 'noise()' } end()`\n" +
			"  const multiline = `\n${print()}\n\\`fake()`\n" +
			"  const escaped = `\\\\${print()}`\n" +
			"  const text = '${decoy()}'\n" +
			"  return print()\n}\n" +
			"function other(print) { return `${print()}` }\n",
	})
	got := goEdges(t, db, root, "call")
	target := lexEdge("show.js:print:1")
	want := map[string]goEdge{
		"show->print@3": target, "show->print@4": target, "show->print@5": target,
		"show->print@7": target, "show->print@9": target, "show->print@11": target,
		"other->print@13": lexEdge(""),
	}
	expectEdges(t, got, want)
	for key := range got {
		if !strings.Contains(key, "->print@") {
			t.Errorf("spurious call %s", key)
		}
	}
	// Deep nesting stays iterative. Unterminated templates never leak
	// partially parsed code into the call index.
	for _, src := range []string{"`${fake()", "`${fake()} text", strings.Repeat("`${", 5000) + "fake()"} {
		s := lexSourceFor("javascript", src, true)
		if strings.TrimSpace(s.callMask) != "" {
			t.Fatalf("partial template exposed calls (%d bytes)", len(src))
		}
	}
}

func TestJSNestedCallsNeedUniqueVisibleDeclaration(t *testing.T) {
	src := `function helper() {}
function outer() {
  helper();
  function helper() {
    helper()
  }
  function sibling() {
    helper()
  }
  function shadow(helper) {
    helper()
  }
}
function moduleCall() { helper() }
function changed() {
  function run() {}
  run = alternate
  run()
}
function blocked() {
  if (maybe) {
    function hidden() {}
  }
  hidden()
}
function duplicate() {
  function repeated() {}
  function repeated() {}
  repeated()
}
function unnamed() {
  const ref =
    function expression() {}
  expression()
}
function initial(a = inner()) {
  function inner() {}
  inner()
}
`
	db, root := goTypeFixture(t, map[string]string{"nested.js": src})
	yes, no := lexEdge("nested.js:helper:4"), lexEdge("")
	want := map[string]goEdge{
		"outer->helper@3": yes, "helper->helper@5": yes, "sibling->helper@8": yes,
		"shadow->helper@11": no, "moduleCall->helper@14": lexEdge("nested.js:helper:1"),
		"changed->run@18": no, "blocked->hidden@24": no, "duplicate->repeated@29": no,
		"unnamed->expression@34": no, "initial->inner@36": no,
		"initial->inner@38": lexEdge("nested.js:inner:37"),
	}
	expectEdges(t, goEdges(t, db, root, "call"), want)
	// A new parameter shadows the outer declaration in this function only.
	revisionTestWrite(t, root, "nested.js", strings.Replace(src, "sibling()", "sibling(helper)", 1))
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	want["sibling->helper@8"] = no
	expectEdges(t, goEdges(t, db, root, "call"), want)
}
