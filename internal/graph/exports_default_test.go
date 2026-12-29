//go:build !treesitter

package graph

import "testing"

func TestExplicitJSExportsAndRuntimeImports(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"leaf.ts": `export default async function execute() {}
function privateName() {}
export { privateName as serve }
export class Store {
  static load() {}
}
export function lookup() {}
`,
		"relay.ts": `import action, {serve as run} from './leaf'
export { action as launch, run }
export { default as start } from './leaf'
export { serve as default } from './leaf'
`,
		"use.ts": `import main, { launch, run, start } from './relay'
import alternate, {privateName,execute} from './leaf'
import * as api from './leaf'
export function invoke() {
  main()
  launch()
  run()
  start()
  alternate()
  api.serve()
  privateName()
  execute()
}
`,
		"types.ts": `import type { Store, lookup } from './leaf'
import { type lookup as phantom } from './leaf'
import type * as ns from './leaf'
import type only from './leaf'
export { phantom as ghost }
export class Child implements Store {}
function invalid() {
  lookup()
  phantom()
  ns.lookup()
  Store.load()
  only()
}
`,
		"consumer.ts": "import { ghost } from './types'\nfunction read(){ ghost() }\n",
	})
	run := lexEdge("leaf.ts:execute:1")
	serve := lexEdge("leaf.ts:privateName:2")
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"invoke->main@5":         serve,
		"invoke->launch@6":       run,
		"invoke->run@7":          serve,
		"invoke->start@8":        run,
		"invoke->alternate@9":    run,
		"invoke->serve@10":       serve,
		"invoke->privateName@11": lexEdge(""),
		"invoke->execute@12":     lexEdge(""),
		"invalid->lookup@8":      lexEdge(""),
		"invalid->phantom@9":     lexEdge(""),
		"invalid->lookup@10":     lexEdge(""),
		"invalid->load@11":       lexEdge(""),
		"invalid->only@12":       lexEdge(""),
		"read->ghost@2":          lexEdge(""),
	})
	expectEdges(t, goEdges(t, db, root, "implements"), map[string]goEdge{"Child->Store@6": lexEdge("leaf.ts:Store:4")})
	// Editing only the exporting module must retarget cached consumers.
	revisionTestWrite(t, root, "leaf.ts", "function next() {}\nexport default next;\nexport { next as serve }\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	next := lexEdge("leaf.ts:next:1")
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"invoke->launch@6": next, "invoke->run@7": next, "invoke->start@8": next, "invoke->serve@10": next})
}

func TestJSExportsStayUnresolvedWhenAmbiguous(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"lib.js": `function one() {}
function two() {}
export {one as ambiguous, two as ambiguous}
export default one();
let change = () => true
change = two
export { change as changed }
`,
		"other.js": `export default class Item {
  static build() {}
}
`,
		"use.js": `import unknown, {ambiguous,changed} from "./lib"
import Alias from "./other"
function check() {
  unknown()
  ambiguous()
  changed()
  Alias.build()
}
`,
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"check->unknown@4": lexEdge(""), "check->ambiguous@5": lexEdge(""), "check->changed@6": lexEdge(""),
		"check->build@7": lexEdge("other.js:build:2"),
	})
}

func TestDefaultExpressionIsNotADeclaration(t *testing.T) {
	for _, expression := range []string{"start\n(42)", "start`template`;", "new App()", "start.call(null)", "start || fallback", "() => start()"} {
		t.Run(expression, func(t *testing.T) {
			db, root := goTypeFixture(t, map[string]string{
				"module.ts": "function start() {}\nexport default " + expression + "\n",
				"use.ts":    "import fn from './module'\nfunction handle() { fn() }\n",
			})
			expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"handle->fn@2": lexEdge("")})
		})
	}
}

func TestJSStarAndNamespaceExports(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"leaf.ts":   "export function load() {}\nfunction secret() {}\nexport default function boot() {}\n",
		"barrel.ts": "// public API\nexport /* note */ * from './leaf';\n",
		"chain.ts":  "export*from'./barrel';\n",
		"render.ts": "export * as api from './chain'\nexport type * as Types from './leaf'\n",
		"relay.ts":  "export { api as service } from './render'\n",
		"mixed.ts":  "export * from './leaf';\nexport const other = 0\n",
		"two.ts":    "export * from './leaf'\nexport * from './missing'\n",
		"types.ts":  "export type * from './leaf'\n",
		"cycle.ts":  "export * from './cycle2'\n",
		"cycle2.ts": "export * from './cycle'\n",
		"use.ts": `import boot, { load, secret } from './chain'
import { service } from './relay'
import { Types } from './render'
import { load as mixed } from './mixed'
import { load as two } from './two'
import { load as typed } from './types'
import { load as cycle } from './cycle'
function call() {
  load()
  boot()
  secret()
  service.load()
  service.secret()
  service()
  Types.load()
  mixed()
  two()
  typed()
  cycle()
}
function local(service) { service.load() }
`,
	})
	ok, none := lexEdge("leaf.ts:load:1"), lexEdge("")
	want := map[string]goEdge{
		"call->load@9": ok, "call->boot@10": none, "call->secret@11": none,
		"call->load@12": ok, "call->secret@13": none, "call->service@14": none,
		"call->load@15": none, "call->mixed@16": none, "call->two@17": none,
		"call->typed@18": none, "call->cycle@19": none, "local->load@21": none,
	}
	expectEdges(t, goEdges(t, db, root, "call"), want)
	// Cached callers lose the link when the wrapper becomes ambiguous.
	revisionTestWrite(t, root, "barrel.ts", "export * from './leaf';\nexport * from './missing';\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	want["call->load@9"], want["call->load@12"] = none, none
	expectEdges(t, goEdges(t, db, root, "call"), want)
	revisionTestWrite(t, root, "barrel.ts", "export { load } from './leaf'\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	want["call->load@9"], want["call->load@12"] = ok, ok
	expectEdges(t, goEdges(t, db, root, "call"), want)
}
