//go:build !treesitter

package graph

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelativeTypeScriptExtensionSubstitution(t *testing.T) {
	const implementation = "export function run() {}\n"
	db, root := goTypeFixture(t, map[string]string{
		"app/tasks.js": `import {run as build} from "../build.ts"
import {run as draw} from "../draw.tsx"
import {run as esm} from "../work.mts"
import {run as cjs} from "../read.cts"
import {run as swapped} from "../swap.ts"
import {run as source} from "../live.ts"
import {run as compiled} from "../bundle.ts"
import {run as hidden} from "../hidden.ts"
import {run as declared} from "../declared.ts"
import {run as types} from "../only.d.ts"
import {run as other} from "../work.cts"
import {run as wrapped} from "../wrapper.ts"
import {run as external} from "../../build.ts"
import {run as relative} from "build.ts"
import type {run as typeName} from "../build.ts"
function test() {
  build()
  draw()
  esm()
  cjs()
  swapped()
  source()
  compiled()
  hidden()
  declared()
  types()
  other()
  wrapped()
  external()
  relative()
  typeName()
}`,
		"build.js": implementation, "build.jsx": implementation,
		"draw.js": implementation, "draw.jsx": implementation,
		"work.mjs": implementation, "read.cjs": implementation,
		"swap.tsx": implementation, "swap.js": implementation,
		"live.ts": implementation, "live.js": implementation,
		"bundle.js": implementation, "bundle.ts.js": implementation,
		"hidden.js": implementation, "hidden.ts": implementation,
		".traceignore": "hidden.ts\n",
		"declared.js":  implementation, "declared.d.ts": "export declare function run(): void;\n",
		"only.js": implementation, "only.d.js": implementation,
		"wrapper.js": `export {run} from "./build.ts"`,
	})
	no := lexEdge("")
	want := map[string]goEdge{
		"test->build@17": lexEdge("build.js:run:1"), "test->draw@18": lexEdge("draw.jsx:run:1"),
		"test->esm@19": lexEdge("work.mjs:run:1"), "test->cjs@20": lexEdge("read.cjs:run:1"),
		"test->swapped@21": lexEdge("swap.tsx:run:1"), "test->source@22": lexEdge("live.ts:run:1"),
		"test->compiled@23": lexEdge("bundle.js:run:1"), "test->hidden@24": no,
		"test->declared@25": no, "test->types@26": no, "test->other@27": no,
		"test->wrapped@28": lexEdge("build.js:run:1"), "test->external@29": no,
		"test->relative@30": no, "test->typeName@31": no,
	}
	expectEdges(t, goEdges(t, db, root, "call"), want)
	check := func() {
		t.Helper()
		if _, err := AnalyzeRepo(root, db); err != nil {
			t.Fatal(err)
		}
		expectEdges(t, goEdges(t, db, root, "call"), want)
	}
	// New and deleted implementations change the targets of cached importers.
	revisionTestWrite(t, root, "build.ts", implementation)
	want["test->build@17"], want["test->wrapped@28"] = lexEdge("build.ts:run:1"), lexEdge("build.ts:run:1")
	check()
	if err := os.Remove(filepath.Join(root, "build.ts")); err != nil {
		t.Fatal(err)
	}
	want["test->build@17"], want["test->wrapped@28"] = lexEdge("build.js:run:1"), lexEdge("build.js:run:1")
	check()
	// A policy change alone can hide a higher-priority source. Even an absent
	// candidate covered by the policy blocks a lower-priority substitution.
	revisionTestWrite(t, root, ".traceignore", "hidden.ts\nbuild.ts\n")
	want["test->build@17"], want["test->wrapped@28"] = no, no
	report, err := AnalyzeRepoReport(context.Background(), root, db)
	if err != nil || report.Analyzed != 0 {
		t.Fatalf("policy refresh: %+v %v", report, err)
	}
	expectEdges(t, goEdges(t, db, root, "call"), want)
}

func TestNestedFunctionIsVisibleOnlyInItsDeclaringBlock(t *testing.T) {
	const src = `function walk(rows) {
  query()
  for (const row of rows) {
    query()
    async function query() {
      query()
    }
    if (row) {
      query()
    }
    function inside() {
      query()
    }
    function shadow(query) {
      query()
    }
    const text = "}";
    query()
  }
  if (rows) {
    query()
  }
  query()
}
function outside() { query() }
function branch(enabled) {
  if (enabled) {
    function save() {}
    save()
  } else {
    save()
  }
}
function mutate() {
  {
    function task() {}
    task = other
    task()
  }
}
function expr() {
  {
    const named =
      function hidden() {}
    hidden()
  }
}
function conflicting() {
  {
    function run() {}
    run()
  }
  {
    function run() {}
    run()
  }
}
`
	no := lexEdge("")
	for _, file := range []string{"blocks.js", "blocks.ts"} {
		t.Run(file, func(t *testing.T) {
			db, root := goTypeFixture(t, map[string]string{file: src})
			yes := lexEdge(file + ":query:5")
			want := map[string]goEdge{
				"walk->query@2": no, "walk->query@4": yes, "query->query@6": yes,
				"walk->query@9": yes, "inside->query@12": yes, "shadow->query@15": no,
				"walk->query@18": yes, "walk->query@21": no, "walk->query@23": no,
				"outside->query@25": no, "branch->save@29": lexEdge(file + ":save:28"),
				"branch->save@31": no, "mutate->task@38": no, "expr->hidden@45": no,
				"conflicting->run@51": no, "conflicting->run@55": no,
			}
			expectEdges(t, goEdges(t, db, root, "call"), want)
			// Move only the closing brace so the last call leaves the loop.
			revisionTestWrite(t, root, file, strings.Replace(src, "    query()\n  }\n  if (rows)", "  }\n  query()\n  if (rows)", 1))
			if _, err := AnalyzeRepo(root, db); err != nil {
				t.Fatal(err)
			}
			delete(want, "walk->query@18")
			want["walk->query@19"] = no
			expectEdges(t, goEdges(t, db, root, "call"), want)
		})
	}
}

func TestJSNestedStatementBoundary(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{"cases.js": `function example(active) {
  if (active)
    function conditional() {}
  conditional()
  const x =
    function retained() {}
  retained()
  consume("}"); // comment before a declaration
  function first() {}
  first()
  consume(")") // parenthesis in a string
  function second() {}
  second()
}
`})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"example->conditional@4": lexEdge(""),
		"example->retained@7":    lexEdge(""),
		"example->first@10":      lexEdge("cases.js:first:9"),
		"example->second@13":     lexEdge("cases.js:second:12"),
	})
}

// A local initializer shadows a module name only in that function. A
// default type argument does not write to a value with the same spelling.
func TestJSLocalInitializersDoNotReassignModuleBindings(t *testing.T) {
	const src = `export function load() {}
export function table() {}
export function label() {}
export function string() {}
export interface Entry<T extends string = string> { content: T }
function local() {
  const load = alt
  let table = alt
  var label = alt
  load()
  table()
  label()
}
function use() {
  load()
  table()
  label()
  string()
}
function call() {
  if (flag) {
    const load = alt
    load()
  }
}
function reset() {
  log()
}
function log() {}
function assign() {
  log = alt
}
`
	db, root := goTypeFixture(t, map[string]string{"values.ts": src,
		"app.ts": "import {load, string} from './values'\nfunction external(){ load(); string() }\n"})
	no := lexEdge("")
	want := map[string]goEdge{
		"local->load@10": no, "local->table@11": no, "local->label@12": no,
		"use->load@15": lexEdge("values.ts:load:1"), "use->table@16": lexEdge("values.ts:table:2"),
		"use->label@17": lexEdge("values.ts:label:3"), "use->string@18": lexEdge("values.ts:string:4"),
		"call->load@23": no, "reset->log@27": no,
		"external->load@2": lexEdge("values.ts:load:1"), "external->string@2": lexEdge("values.ts:string:4"),
	}
	expectEdges(t, goEdges(t, db, root, "call"), want)
	revisionTestWrite(t, root, "values.ts", src+"\nfunction rebind() { load = alt; string = alt; }\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"use->load@15", "use->string@18", "external->load@2", "external->string@2"} {
		want[key] = no
	}
	expectEdges(t, goEdges(t, db, root, "call"), want)
}
