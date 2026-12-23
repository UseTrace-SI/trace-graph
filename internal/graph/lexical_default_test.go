//go:build !treesitter

package graph

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func lexEdge(target string) goEdge {
	if target == "" {
		return goEdge{"unresolved", ""}
	}
	return goEdge{"lexical", target}
}

// Each fixture checks every relation the analyzers record for it: calls
// resolve only through same-file declarations, explicit imports, module
// bindings and static members, never through a parameter or local of the
// caller, and imports of packages outside the repository stay unresolved.
func TestLexicalLanguagesResolveImportsCallsRoutesAndTypes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture map[string]string
		edges   map[string]map[string]goEdge
	}{
		{"typescript", lexTSFixture, map[string]map[string]goEdge{
			"import": {
				"src/app.ts->format@1":      lexEdge("src/util.ts:format:1"),
				"src/app.ts->Store@1":       lexEdge("src/util.ts:Store:4"),
				"src/app.ts->src/util.ts@2": {"module", ""},
				"src/app.ts->express@3":     lexEdge(""),
			},
			"call": {
				"handle->create@8":  lexEdge("src/util.ts:create:5"),
				"handle->helper@9":  lexEdge("src/util.ts:helper:8"),
				"handle->format@10": lexEdge("src/util.ts:format:1"),
				"handle->get@10":    lexEdge(""),
				"shadow->format@14": lexEdge(""),
				"run->handle@22":    lexEdge("src/app.ts:handle:7"),
				"format->trim@2":    lexEdge(""),
			},
			"route": {
				"GET /items/:id->handle@17": lexEdge("src/app.ts:handle:7"),
				"POST /items->(inline)@18":  lexEdge(""),
			},
			"extends":    {"Child->Base@21": lexEdge("src/app.ts:Base:20")},
			"implements": {"Child->Thing@21": lexEdge("")},
		}},
		{"python", lexPyFixture, map[string]map[string]goEdge{
			"import": {
				"pkg/api.py->FastAPI@1":       lexEdge(""),
				"pkg/api.py->User@2":          lexEdge("pkg/models.py:User:1"),
				"pkg/api.py->load@2":          lexEdge("pkg/models.py:load:9"),
				"pkg/api.py->pkg/models.py@3": {"module", ""},
				"pkg/api.py->pkg/models.py@4": {"module", ""},
			},
			"call": {
				"load->create@10":       lexEdge("pkg/models.py:create:6"),
				"get_user->load@10":     lexEdge("pkg/models.py:load:9"),
				"get_user->load@11":     lexEdge("pkg/models.py:load:9"),
				"get_user->load@12":     lexEdge("pkg/models.py:load:9"),
				"get_user->create@13":   lexEdge("pkg/models.py:create:6"),
				"local_shadow->load@16": lexEdge(""),
			},
			"route":   {"GET /users/{name}->get_user@8": lexEdge("pkg/api.py:get_user:9")},
			"extends": {"Admin->User@18": lexEdge("pkg/models.py:User:1")},
		}},
		{"rust", lexRustFixture, map[string]map[string]goEdge{
			"import": {
				"src/lib.rs->src/shapes.rs@1": {"module", ""},
				"src/lib.rs->Circle@2":        lexEdge("src/shapes.rs:Circle:1"),
				"src/lib.rs->area@2":          lexEdge("src/shapes.rs:area:15"),
			},
			"call": {
				"total->new@5":       lexEdge("src/shapes.rs:new:4"),
				"total->area@6":      lexEdge("src/shapes.rs:area:15"),
				"total->perimeter@6": lexEdge("src/shapes.rs:perimeter:17"),
			},
			"implements": {"Circle->Shape@1": lexEdge("src/shapes.rs:Shape:7")},
		}},
		{"java", lexJavaFixture, map[string]map[string]goEdge{
			"import": {
				"src/main/java/com/acme/app/Service.java->Strings@3": lexEdge("src/main/java/com/acme/util/Strings.java:Strings:3"),
				"src/main/java/com/acme/app/Service.java->trim@4":    lexEdge("src/main/java/com/acme/util/Strings.java:trim:6"),
			},
			"call": {
				"instance->trim@11": lexEdge("src/main/java/com/acme/util/Strings.java:trim:6"),
				"trim->trim@7":      lexEdge(""),
				"run->trim@8":       lexEdge("src/main/java/com/acme/util/Strings.java:trim:6"),
				"run->trim@9":       lexEdge("src/main/java/com/acme/util/Strings.java:trim:6"),
				"run->helper@10":    lexEdge("src/main/java/com/acme/app/Service.java:helper:14"),
				"run->make@11":      lexEdge("src/main/java/com/acme/app/Base.java:make:4"),
			},
			"extends":    {"Service->Base@6": lexEdge("src/main/java/com/acme/app/Base.java:Base:3")},
			"implements": {"Service->Runnable@6": lexEdge("")},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, root := goTypeFixture(t, tc.fixture)
			for kind, want := range tc.edges {
				got := goEdges(t, db, root, kind)
				if len(got) != len(want) {
					t.Errorf("%s: %d edges %v, want %d", kind, len(got), got, len(want))
				}
				expectEdges(t, got, want)
			}
		})
	}
}

// Lexical symbols hash their whole body with comments masked and whitespace
// collapsed, so changes and compare see body edits but not comment edits.
// Resolution is recomputed for every file when any file changes.
func TestLexicalBodiesHashAndCrossFileResolutionFollowsEdits(t *testing.T) {
	db, root := goTypeFixture(t, lexTSFixture)
	hash := func(name string) string {
		t.Helper()
		var h string
		if err := db.QueryRow("SELECT c.source_hash FROM symbol_content c JOIN symbols s ON s.id=c.symbol_id WHERE s.repo=? AND s.name=? AND s.file='src/util.ts'", root, name).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	before := hash("format")
	edit := func(old, new string) {
		t.Helper()
		revisionTestWrite(t, root, "src/util.ts", strings.Replace(lexTSFixture["src/util.ts"], old, new, 1))
		if _, err := AnalyzeRepo(root, db); err != nil {
			t.Fatal(err)
		}
	}
	edit("return value.trim();", "return value.trim();   // a comment")
	if hash("format") != before {
		t.Fatal("comment-only edit changed the body hash")
	}
	edit("return value.trim();", "return value.toUpperCase();")
	if hash("format") == before {
		t.Fatal("body edit kept the declaration hash")
	}
	// Renaming the target in util.ts unresolves app.ts's cached call.
	edit("export function format(", "export function render(")
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"handle->format@10": lexEdge("")})
	expectEdges(t, goEdges(t, db, root, "import"), map[string]goEdge{"src/app.ts->src/util.ts@1": {"module", ""}})
}

func TestLexicalCallsFollowNamedESReexports(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"src/leaf.ts": `export function load() {}
export function remove() {}
export class Store {
  static open() {}
}
function hidden() {}
export { hidden as exposed }
export default function defaultNamed() {}
`,
		"src/barrel.ts": `export { load as read, Store as DataStore } from './leaf.js'
export type { load as typeOnly } from './leaf.js'
export { type load as alsoType } from './leaf.js'
export { loop } from './cycle.js'
export { read as conflict } from './other.js'
export { load as conflict } from './leaf.js'
function read() {}
export function local() { read() }
export { hidden, defaultNamed } from './leaf.js'
`,
		"src/other.ts": "export function read() {}\n",
		"src/cycle.ts": "export { loop } from './barrel.js'\n",
		"src/index.ts": "export { read as fetch, DataStore, typeOnly, alsoType, loop, conflict, hidden, defaultNamed }\n  from './barrel.js'\n",
		"src/app.ts": `import { fetch as fetchData, DataStore, typeOnly, alsoType, loop, conflict, hidden, defaultNamed } from './index.js'
import * as api from './index.js'
export function run() {
  fetchData()
  api.fetch()
  DataStore.open()
  typeOnly()
  alsoType()
  loop()
  conflict()
  hidden()
  defaultNamed()
}
`,
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"run->fetchData@4":     lexEdge("src/leaf.ts:load:1"),
		"run->fetch@5":         lexEdge("src/leaf.ts:load:1"),
		"run->open@6":          lexEdge("src/leaf.ts:open:4"),
		"run->typeOnly@7":      lexEdge(""),
		"run->alsoType@8":      lexEdge(""),
		"run->loop@9":          lexEdge(""),
		"run->conflict@10":     lexEdge(""),
		"run->hidden@11":       lexEdge(""),
		"run->defaultNamed@12": lexEdge(""),
		"local->read@8":        lexEdge("src/barrel.ts:read:7"),
	})
	// Only the barrel changes, so both callers are resolved from cached observations.
	revisionTestWrite(t, root, "src/barrel.ts", "export { remove as read } from './leaf.js'\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"run->fetchData@4": lexEdge("src/leaf.ts:remove:2"),
		"run->fetch@5":     lexEdge("src/leaf.ts:remove:2"),
		"run->open@6":      lexEdge(""),
	})
	revisionTestWrite(t, root, ".traceignore", "src/leaf.ts\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"run->fetchData@4": lexEdge("")})
}

func TestLexicalTypeScriptAliasesFollowConfigWithoutReparsingSources(t *testing.T) {
	const base = `{
  "compilerOptions": {
    /* Destination patterns are relative to the base URL. */
    "baseUrl": "..",
    "paths": {
      "@trace/*": ["./wrong/*"],
      "@trace/shared/*": ["./missing/*", "./src/*"],
      "@trace/shared/rate": ["./src/rate.js"], // The TypeScript source wins.
    },
  },
}`
	db, root := goTypeFixture(t, map[string]string{
		"tsconfig.json":        `{"compilerOptions":{"paths":{"@trace/*":["./wrong/*"]}}}`,
		"configs/first.json":   `{"compilerOptions":{"paths":{"@trace/*":["./wrong/*"]}}}`,
		"configs/project.json": base,
		"app/tsconfig.json":    `{"extends":["../configs/first.json","../configs/project"]}`,
		"app/caller.ts": `import { Rate } from '@trace/shared/rate'
import { format } from '@trace/shared/text'
export function price() {
  return Rate() + format()
}
`,
		"src/rate.ts":          "export function Rate() { return 10 }\n",
		"src/rate.js":          "export function Rate() { return 90 }\n",
		"src/text/index.ts":    "export function format() { return 20 }\n",
		"next/text/index.ts":   "export function format() { return 30 }\n",
		"wrong/shared/text.ts": "export function format() { return 99 }\n",
	})
	expect := func(rate, format string) {
		t.Helper()
		want := map[string]goEdge{"price->Rate@4": lexEdge(rate), "price->format@4": lexEdge(format)}
		expectEdges(t, goEdges(t, db, root, "call"), want)
	}
	expect("src/rate.ts:Rate:1", "src/text/index.ts:format:1")
	refreshConfig := func(file, content string) {
		t.Helper()
		revisionTestWrite(t, root, file, content)
		report, err := AnalyzeRepoReport(context.Background(), root, db)
		if err != nil || report.Analyzed != 0 {
			t.Fatalf("config-only refresh reanalyzed sources: %+v %v", report, err)
		}
	}
	refreshConfig("configs/project.json", strings.Replace(base, `"./src/*"`, `"./next/*"`, 1))
	expect("src/rate.ts:Rate:1", "next/text/index.ts:format:1")
	refreshConfig(".traceignore", "app/tsconfig.json\n")
	expect("", "")
	refreshConfig(".traceignore", "")
	refreshConfig("app/tsconfig.json", `{"extends":"./tsconfig.json"}`)
	expect("", "")
}

func TestLexicalTypeScriptAliasDoesNotSkipExcludedOrDeclarationShadows(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		".traceignore": "src/protected.ts\n",
		"tsconfig.json": `{"compilerOptions":{"paths":{
  "@trace/protected":["./src/protected","./src/fallback"],
  "@trace/typed":["./src/typed.js","./src/fallback"],
  "@trace/external":["../outside","./src/fallback"],
  "@trace/ambig*":["./src/fallback"],
  "@trace/ambig*x":["./src/fallback"]
}}}`,
		"caller.ts": `import { test as a } from '@trace/protected'
import { test as b } from '@trace/typed'
import { test as c } from '@trace/external'
import { test as d } from '@trace/ambigx'
export function run() {
  a(); b(); c(); d();
}
`,
		"src/protected.ts": "export function test() {}\n",
		"src/typed.d.ts":   "export declare function test(): void;\n",
		"src/typed.js":     "export function test() {}\n",
		"src/fallback.ts":  "export function test() {}\n",
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"run->a@6": lexEdge(""), "run->b@6": lexEdge(""), "run->c@6": lexEdge(""), "run->d@6": lexEdge(""),
	})
}

func TestHonoCandidateTestsMatchOnlyTheBoundRouterAndLiteralPath(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"src/worker.ts": `import { Hono as Router } from 'hono'
import { primary, duplicate, other } from './handlers'
const app = new Router()
app.all('/api/example', guard(['GET'], (c) => primary(c)))
app.get('/api/duplicate', duplicate)
app.post('/api/duplicate', other)
export async function serve(request: Request) { return app.fetch(request) }
export async function unknown(request: Request) { return fetch(request) }
`,
		"src/second.ts": `import { Hono } from 'hono'
import { other } from './handlers'
const app = new Hono()
app.get('/api/example', other)
export function second(request: Request) { return app.fetch(request) }
const prefixed = new Hono()
  .basePath('/prefix')
prefixed.get('/api/example', other)
export function withPrefix(request: Request) { return prefixed.fetch(request) }
`,
		"src/handlers.ts": "export function primary() {}\nexport function duplicate() {}\nexport function other() {}\n",
		"test/app.spec.ts": `import { test } from 'vitest'
import { serve, unknown } from '../src/worker'
import { second, withPrefix } from '../src/second'
const origin = 'https://fixture.invalid'
function request(env, path) { return serve(new Request(origin + path), env) }
function rejectUnknown(path) { return unknown(new Request(origin + path)) }
test('basic', () => request({}, '/api/example'))
test('another router', () => second(new Request('https://fixture.invalid/api/example')))
test('ambiguous path', () => request({}, '/api/duplicate'))
test('unknown driver', () => rejectUnknown('/api/example'))
test('dynamic path', (path) => request({}, path))
test('query excluded', () => request({}, '/api/example?private=value'))
test('shadowed helper', (request) => request({}, '/api/example'))
test('unsupported prefixed router', () => withPrefix(new Request('https://fixture.invalid/api/example')))
function returnASI(path) {
  return
  serve(new Request(origin + path))
}
test('return cannot forward', () => returnASI('/api/example'))
`,
	})
	check := func(got map[string]goEdge, primary string) {
		t.Helper()
		var duplicate string
		if primary != "" {
			duplicate = "src/handlers.ts:duplicate:2"
		}
		want := map[string]goEdge{
			"test->HTTP GET path match@7":  lexEdge(primary),
			"test->HTTP GET path match@8":  lexEdge("src/handlers.ts:other:3"),
			"test->HTTP GET path match@9":  lexEdge(duplicate),
			"test->HTTP GET path match@10": lexEdge(""),
			"test->HTTP GET path match@14": lexEdge(""),
		}
		if len(got) != len(want) {
			t.Fatalf("unexpected HTTP path observations: %+v", got)
		}
		expectEdges(t, got, want)
	}
	check(goEdges(t, db, root, "route_test"), "src/handlers.ts:primary:1")
	var rawURLs int
	if err := db.QueryRow(`SELECT count(*) FROM relation_targets WHERE substr(hint,1,11)='lexhonotest' AND (instr(hint,'fixture.invalid')>0 OR instr(hint,'/api/')>0)`).Scan(&rawURLs); err != nil || rawURLs != 0 {
		t.Fatalf("test URL leaked into route hint: %d, %v", rawURLs, err)
	}
	revisionTestWrite(t, root, ".traceignore", "src/worker.ts\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	check(goEdges(t, db, root, "route_test"), "")
}

func TestHonoCandidateTestsResolveKnownRequestMethods(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"src/worker.ts": `import { Hono } from 'hono'
import { read, write, patch } from './handlers'
const app = new Hono()
app.get('/shared', read)
app.post('/shared', write)
app.get('/get-only', read)
app.patch('/patch-only', patch)
app.get('/duplicate', read)
app.get('/duplicate', write)
app.all('/overlap', read)
app.post('/overlap', write)
app.all('/any', write)
export function serve(request: Request) { return app.fetch(request) }
`,
		"src/handlers.ts": "export function read() {}\nexport function write() {}\nexport function patch() {}\n",
		"test/app.spec.ts": `import { test } from 'vitest'
import { serve } from '../src/worker'
const origin = 'https://fixture.invalid'
function post(path) { return serve(new Request(origin + path, { method: 'POST' })) }
test('default method', () => serve(new Request('https://fixture.invalid/shared')))
test('explicit method', () => serve(new Request('https://fixture.invalid/shared', { 'method': 'post' })))
test('wrong method', () => post('/get-only'))
test('HEAD dispatches through GET', () => serve(new Request('https://fixture.invalid/shared', { method: 'HEAD' })))
test('duplicate registration', () => serve(new Request('https://fixture.invalid/duplicate')))
test('overlapping all and post', () => post('/overlap'))
test('method unknown', (options) => serve(new Request('https://fixture.invalid/get-only', options)))
test('unknown and ambiguous', (options) => serve(new Request('https://fixture.invalid/shared', options)))
test('forwarded constant', () => post('/any'))
test('PATCH is case sensitive', () => serve(new Request('https://fixture.invalid/patch-only', { method: 'patch' })))
test('headers-only options', () => serve(new Request('https://fixture.invalid/shared', { headers: { method: 'POST' } })))
test('spread may override', (opts) => serve(new Request('https://fixture.invalid/shared', { method: 'POST', ...opts })))
test('concatenation is unknown', (tail) => serve(new Request('https://fixture.invalid/shared', { method: 'POST' + tail })))
test('normalization is ASCII', () => serve(new Request('https://fixture.invalid/shared', { method: 'poſt' })))
`,
	})
	want := map[string]goEdge{
		"test->HTTP GET path match@5":   lexEdge("src/handlers.ts:read:1"),
		"test->HTTP POST path match@6":  lexEdge("src/handlers.ts:write:2"),
		"test->HTTP POST path match@7":  lexEdge(""),
		"test->HTTP HEAD path match@8":  lexEdge("src/handlers.ts:read:1"),
		"test->HTTP GET path match@9":   lexEdge(""),
		"test->HTTP POST path match@10": lexEdge(""),
		"test->HTTP path match@11":      lexEdge("src/handlers.ts:read:1"),
		"test->HTTP path match@12":      lexEdge(""),
		"test->HTTP POST path match@13": lexEdge("src/handlers.ts:write:2"),
		"test->HTTP GET path match@15":  lexEdge("src/handlers.ts:read:1"),
		"test->HTTP path match@16":      lexEdge(""),
		"test->HTTP path match@17":      lexEdge(""),
	}
	got := goEdges(t, db, root, "route_test")
	if len(got) != len(want) {
		t.Fatalf("unexpected HTTP route observations: %+v", got)
	}
	expectEdges(t, got, want)
}

func TestLexicalJSTestCallbacksResolveCallsInTheirOwnScope(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"src/core.ts":  "export function compute() { return 1 }\n",
		"src/index.ts": "export { compute } from './core.js'\n",
		"src/fixture.test.ts": `import { it as check, describe } from 'vitest'
import * as runner from '@jest/globals'
import type { test as ghost } from 'vitest'
import { compute } from './index.js'
describe('scope title', () => {
  check('private title', () => {
    compute()
  })
  check('shadowed function', (compute) => compute())
})
runner.test('function body', function () { compute() })
runner.test('arrow body', () =>compute())
runner.test.skip('skipped', () => compute())
ghost('type only', () => compute())
check('callback argument only', () => compute(), timeoutHelper())
function timeoutHelper() { return 500 }
function unrelated(check) {
  check('local registration', () => compute())
}
describe('shadowed runner', () => {
  const runner = makeRunner()
  runner.test('local method', () => compute())
})
describe('local function', () => {
  function compute() { return 2 }
  check('uses the local function', () => compute())
})
`,
		"src/node.spec.mjs": "import test from 'node:test'\nimport { compute } from './core.js'\ntest('node', async () => compute())\n",
	})
	calls := goEdges(t, db, root, "call")
	expectEdges(t, calls, map[string]goEdge{
		"it->compute@7":    lexEdge("src/core.ts:compute:1"),
		"it->compute@9":    lexEdge(""),
		"test->compute@11": lexEdge("src/core.ts:compute:1"),
		"test->compute@12": lexEdge("src/core.ts:compute:1"),
		"it->compute@15":   lexEdge("src/core.ts:compute:1"),
		"it->compute@26":   lexEdge(""),
		"test->compute@3":  lexEdge("src/core.ts:compute:1"),
	})
	for _, invalid := range []string{"test->compute@13", "test->compute@14", "it->timeoutHelper@15", "test->compute@22"} {
		if _, ok := calls[invalid]; ok {
			t.Errorf("unexpected test callback edge %s", invalid)
		}
	}
	var names int
	if err := db.QueryRow("SELECT count(*) FROM symbols WHERE repo=? AND kind='test' AND (name LIKE '%title%' OR signature LIKE '%title%')", root).Scan(&names); err != nil || names != 0 {
		t.Fatalf("test titles in symbol metadata: %d, %v", names, err)
	}
}

// A module-level binding that is reassigned holds whatever function was
// assigned last, so calls through it are dynamic and never resolve to the
// original declaration.
func TestLexicalReassignedBindingsAreNotTargets(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"ext.js": "let dispose = () => {};\nconst fixed = () => 1;\nfunction activate() {\n  dispose = () => { cleanup(); };\n}\nfunction deactivate() { dispose(); fixed(); }\n",
		"mod.py": "def handler():\n    pass\n\nhandler = wrap(handler)\n\ndef plain():\n    pass\n\ndef use():\n    handler()\n    plain()\n",
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"deactivate->dispose@6": lexEdge(""),
		"deactivate->fixed@6":   lexEdge("ext.js:fixed:2"),
		"use->handler@10":       lexEdge(""),
		"use->plain@11":         lexEdge("mod.py:plain:6"),
	})
}

// Comment syntax depends on the language: Python's // is floor division and
// JavaScript's # starts a private member. Treating both as comments hid the
// rest of the line, so later calls and private methods were lost. Content
// hashes keep string literals, so a literal-only edit is a source change.
func TestRegressionLexicalCommentSyntaxIsPerLanguage(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"calc.py": "def half(n):\n    return n // 2 + twice(n)\n\ndef twice(n):\n    return n * 2  # doubled\n",
		"box.js":  "class Box {\n  #count = 0;\n  #bump() { this.#count++; tick(); }\n  open() { return 'x'; }\n}\nfunction tick() {}\n",
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"half->twice@2": lexEdge("calc.py:twice:4"),
		"#bump->tick@3": lexEdge("box.js:tick:6"),
	})
	var before string
	if err := db.QueryRow("SELECT c.source_hash FROM symbol_content c JOIN symbols s ON s.id=c.symbol_id WHERE s.repo=? AND s.name='open'", root).Scan(&before); err != nil {
		t.Fatal(err)
	}
	revisionTestWrite(t, root, "box.js", "class Box {\n  #count = 0;\n  #bump() { this.#count++; tick(); }\n  open() { return 'y'; }\n}\nfunction tick() {}\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := db.QueryRow("SELECT c.source_hash FROM symbol_content c JOIN symbols s ON s.id=c.symbol_id WHERE s.repo=? AND s.name='open'", root).Scan(&after); err != nil || after == before {
		t.Fatalf("string-literal edit kept the body hash: %v", err)
	}
}

// Declaration, call and reassignment analysis must stay linear in the file:
// a per-declaration regular expression over the whole file made a 568 KB,
// 6000-function JavaScript file exceed the one-minute index deadline.
func TestLexicalAnalysisOfLargeFilesIsLinear(t *testing.T) {
	var src strings.Builder
	const functions = 6000
	for i := 0; i < functions; i++ {
		fmt.Fprintf(&src, "export function f%d(a, b) {\n  const x = a + b;\n  helper(x);\n  return f%d(x, b);\n}\n", i, (i+1)%functions)
	}
	start := time.Now()
	s := newLexSource("javascript", src.String())
	decls := lexDeclarations("javascript", s)
	calls := lexCalls("javascript", s, decls)
	elapsed := time.Since(start)
	if len(decls) != functions || len(calls) != 2*functions {
		t.Fatalf("%d declarations and %d calls", len(decls), len(calls))
	}
	checkBudget(t, elapsed, 30*time.Second, fmt.Sprintf("lexical analysis of %d functions", functions))
}

// A single-component absolute Python module (`from tool import run`, with
// scripts/ on the import path) resolves to the only file of that name.
func TestRegressionPythonSingleComponentModuleResolves(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"scripts/tool.py":      "def run():\n    pass\n",
		"scripts/tool_test.py": "from tool import run\n\ndef test_run():\n    run()\n",
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"test_run->run@4": lexEdge("scripts/tool.py:run:1")})
	expectEdges(t, goEdges(t, db, root, "import"), map[string]goEdge{"scripts/tool_test.py->run@1": lexEdge("scripts/tool.py:run:1")})
}

// Without semicolons, a bodyless TypeScript declaration searched up to 1 MiB
// for a '{' or ';': a type alias took the next function's body as its extent
// and calls in an overloaded implementation were attributed to its first
// signature.
func TestRegressionLexicalBodylessDeclarationsKeepTheirExtent(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"a.ts": "export type Mode = 'a' | 'b'\n\nexport function parse(a: string): number\nexport function parse(a: number): number\nexport function parse(a: any): number {\n  return helper(a)\n}\n\nfunction helper(a: any) { return 1 }\n",
	})
	var end int
	if err := db.QueryRow("SELECT c.end_line FROM symbol_content c JOIN symbols s ON s.id=c.symbol_id WHERE s.repo=? AND s.name='Mode'", root).Scan(&end); err != nil || end != 1 {
		t.Fatalf("type alias extent ends at %d (%v), want 1", end, err)
	}
	var from string
	if err := db.QueryRow("SELECT t.from_id FROM relations r JOIN relation_targets t ON t.relation_id=r.id WHERE r.repo=? AND r.kind='call' AND r.to_symbol='helper'", root).Scan(&from); err != nil || unscoped(from) != "a.ts:parse:5" {
		t.Fatalf("helper call attributed to %q (%v), want the implementation a.ts:parse:5", unscoped(from), err)
	}
}

// Body searches are bounded per declaration and brace bodies are matched
// once per file. 40000 semicolon-less type aliases took 61 s (past the index
// deadline) and 8000 nested functions 15 s.
func TestLexicalBodySearchesAreBounded(t *testing.T) {
	var aliases, nested strings.Builder
	for i := 0; i < 40000; i++ {
		fmt.Fprintf(&aliases, "export type T%d = 'a' | 'b'\n", i)
	}
	for i := 0; i < 8000; i++ {
		fmt.Fprintf(&nested, "function f%d() {\n", i)
	}
	nested.WriteString(strings.Repeat("}\n", 8000))
	for _, tc := range []struct{ lang, src string }{{"typescript", aliases.String()}, {"javascript", nested.String()}} {
		start := time.Now()
		s := newLexSource(tc.lang, tc.src)
		decls := lexDeclarations(tc.lang, s)
		lexCalls(tc.lang, s, decls)
		elapsed := time.Since(start)
		if len(decls) == 0 {
			t.Fatalf("%s: no declarations", tc.lang)
		}
		checkBudget(t, elapsed, 10*time.Second, tc.lang+" analysis")
	}
}

// Each case was a guessed edge stored as lexical. A name never resolves
// through a binding whose target is unknown or ambiguous.
func TestRegressionLexicalBindingsNeverGuess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture map[string]string
		edges   map[string]map[string]goEdge
	}{
		{"python import a.b binds the package a", map[string]string{
			"pkg/__init__.py": "def run():\n    pass\n",
			"pkg/util.py":     "def run():\n    pass\n",
			"app.py":          "import pkg.util\n\ndef main():\n    pkg.run()\n",
		}, map[string]map[string]goEdge{
			"call":   {"main->run@4": lexEdge("pkg/__init__.py:run:1")},
			"import": {"app.py->pkg/util.py@1": {"module", ""}},
		}},
		{"python name both imported and declared", map[string]string{
			"fast.py": "def parse(x):\n    return x\n",
			"mod.py":  "try:\n    from .fast import parse\nexcept ImportError:\n    def parse(x):\n        return None\n\ndef use():\n    return parse(1)\n",
		}, map[string]map[string]goEdge{"call": {"use->parse@8": lexEdge("")}}},
		{"default import members are unknown", map[string]string{
			"logger.js": "function log(msg) { console.log(msg) }\nclass Logger { log(m) { write(m) } }\nexport default new Logger()\n",
			"app.js":    "import logger from './logger'\nexport function main() {\n  logger.log('x')\n}\n",
		}, map[string]map[string]goEdge{"call": {"main->log@3": lexEdge("")}, "import": {"app.js->logger.js@1": {"module", ""}}}},
		{"module.exports members are unknown, destructured requires resolve", map[string]string{
			"util.js": "function helper() {}\nfunction other() {}\nmodule.exports = { helper, other }\n",
			"app.js":  "const util = require('./util')\nconst { helper } = require('./util')\nfunction main() {\n  util.other()\n  helper()\n}\n",
		}, map[string]map[string]goEdge{"call": {"main->other@4": lexEdge(""), "main->helper@5": lexEdge("util.js:helper:1")}}},
		{"ES imports resolve to exports only", map[string]string{
			"lib.js": "function hidden() {}\nfunction listed() {}\nexport function direct() {}\nexport { listed }\n",
			"app.js": "import { hidden, listed, direct } from './lib'\nimport * as lib from './lib'\nexport function main() {\n  hidden()\n  listed()\n  direct()\n  lib.hidden()\n  lib.listed()\n}\n",
		}, map[string]map[string]goEdge{"call": {
			"main->hidden@4": lexEdge(""), "main->listed@5": lexEdge("lib.js:listed:2"), "main->direct@6": lexEdge("lib.js:direct:3"),
			"main->hidden@7": lexEdge(""), "main->listed@8": lexEdge("lib.js:listed:2"),
		}}},
		{"route handler bound as a parameter", map[string]string{
			"routes.js": "function handler(req, res) {}\nexport function mount(app, handler) {\n  app.get('/x', handler)\n  handler()\n}\n",
		}, map[string]map[string]goEdge{"route": {"GET /x->handler@3": lexEdge("")}, "call": {"mount->handler@4": lexEdge("")}}},
		{"closures see their enclosing functions' parameters", map[string]string{
			"m.py": "def helper():\n    pass\n\ndef outer(helper):\n    def inner():\n        return helper()\n    return inner\n",
			"m.js": "function log(m) {}\nexport function process(items, log) {\n  const each = (x) => log(x)\n  items.forEach(each)\n}\n",
		}, map[string]map[string]goEdge{"call": {"inner->helper@6": lexEdge(""), "each->log@3": lexEdge("")}}},
		{"rust inline modules have their own scope", map[string]string{
			"src/lib.rs":    "pub mod config;\npub struct Config;\nimpl Config {\n    pub fn new() -> Self { Config }\n}\n",
			"src/config.rs": "pub struct Config;\nimpl Config {\n    pub fn new() -> Self { Config }\n}\n\npub fn build() -> Config { Config::new() }\n\n#[cfg(test)]\nmod tests {\n    use super::Config;\n    #[test]\n    fn builds() {\n        Config::new();\n    }\n}\n",
		}, map[string]map[string]goEdge{
			"import": {"src/config.rs->Config@10": lexEdge("")},
			"call":   {"builds->new@13": lexEdge(""), "build->new@6": lexEdge("src/config.rs:new:3")},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, root := goTypeFixture(t, tc.fixture)
			for kind, want := range tc.edges {
				expectEdges(t, goEdges(t, db, root, kind), want)
			}
		})
	}
}

func TestLexicalOverloadTakesImplementationBodyOnItsLine(t *testing.T) {
	for _, tc := range []struct {
		src  string
		body bool
	}{
		{"function f$(a: string): void; function f$(a: any) { g(a) }\n", true},
		{"export function f(a: string): void; export function f(a: number): void; export function f(a: any) { g(a) }\n", true},
		{"function fx(): void; function fxy() { g() }\n", false},
		{"declare function h(): void;\n", false},
	} {
		s := newLexSource("typescript", tc.src)
		decls := lexDeclarations("typescript", s)
		if len(decls) == 0 {
			t.Fatalf("%q: no declarations", tc.src)
		}
		if got := decls[0].bodyStart >= 0; got != tc.body {
			t.Errorf("%q: body %v, want %v", tc.src, got, tc.body)
		}
	}
}

func TestLexicalOverloadRejectsNonSiblingCandidates(t *testing.T) {
	for _, src := range []string{
		"function h(a: string): void; foo(function h() { wrong() });\n",
		"function h(a: string): void; (function h() { wrong() })();\n",
		"function h(a: string): void; function outer() { function h() { wrong() } }\n",
		"function f(a: string): void; function fé() { wrong() }\n",
		"function f(a: string): void; x = function f() { wrong() }\n",
	} {
		decls := lexDeclarations("typescript", newLexSource("typescript", src))
		if len(decls) == 0 || decls[0].bodyStart >= 0 {
			t.Errorf("%q borrowed a body", src)
		}
	}
	decls := lexDeclarations("typescript", newLexSource("typescript", "export function h(a: string): void; foo(function h() {}); export default async function h(a: any) { right(a) }\n"))
	if len(decls) == 0 || decls[0].bodyStart < 0 {
		t.Fatal("sibling implementation after export default async not found")
	}
}

// A function declared after a statement that ends on its line is a
// declaration of that line; function expressions, and declarations behind
// an unclosed or closing bracket, are not.
func TestLexicalDeclarationAfterStatementOnItsLine(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"foo(function h() { wrong() }); export function h(a: string): void; export function h(a: any) { right(a) }\n", "h"},
		{"import x from './x'; export function g() { x() }\n", "g"},
		{"if (a) { b() } async function g() {}\n", "g"},
		{"foo(function h() { wrong() });\n", ""},
		{"foo(a, function h() {});\n", ""},
		{"}); function g() {}\n", ""},
		{"foo(a; function g() {})\n", ""},
		{"x = function g() {}; y()\n", ""},
		{"const el = <p>{count} function calls</p>;\n", ""},
		{"const li = <li>Use a callback; function components re-render</li>;\n", ""},
		{"a(); function g<T>(x: T) { return x }\n", "g"},
		{"a(); function g <T extends Map<string, number>> (x: T) {}\n", "g"},
	} {
		decls := lexDeclarations("typescript", newLexSource("typescript", tc.src))
		var names []string
		for _, d := range decls {
			names = append(names, d.name)
		}
		if got := strings.Join(names, " "); got != tc.want {
			t.Errorf("%q declared %q, want %q", tc.src, got, tc.want)
		}
	}
	src := "foo(function h() { wrong() }); export function h(a: string): void; export function h(a: any) { right(a) }\n"
	decls := lexDeclarations("typescript", newLexSource("typescript", src))
	if len(decls) != 1 || !decls[0].exported || decls[0].bodyStart < strings.Index(src, "any") || decls[0].bodyStart > strings.Index(src, "right") || decls[0].offset != strings.Index(src, " export") {
		t.Fatalf("declaration after a statement: %+v", decls)
	}
}

// `function` must be followed by whitespace or `*` before the declared name:
// functionCall() is a call, not a declaration of Call.
func TestLexicalFunctionKeywordNeedsSeparator(t *testing.T) {
	for src, want := range map[string]string{
		"functionCall();\n":             "",
		"a(); functionCall();\n":        "",
		"function* gen() {}\n":          "gen",
		"function*gen() {}\n":           "gen",
		"async function\tf() {}\n":      "f",
		"a(); export function g() {}\n": "g",
	} {
		var names []string
		for _, d := range lexDeclarations("javascript", newLexSource("javascript", src)) {
			names = append(names, d.name)
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%q declared %q, want %q", src, got, want)
		}
	}
	src := "function h(a: string): void; functionh(() => { wrong() }); function h(a: any) { right(a) }\n"
	decls := lexDeclarations("typescript", newLexSource("typescript", src))
	if len(decls) != 1 || decls[0].bodyStart < strings.Index(src, "wrong") {
		t.Fatalf("overload implementation after functionh(): %+v", decls)
	}
}

func TestLargeDescribeRetainsNestedTests(t *testing.T) {
	padding := strings.Repeat("// padding line for large suite\n", 300) // > 9 KiB
	db, root := goTypeFixture(t, map[string]string{
		"src/core.ts":     "export function compute() { return 1 }\n",
		"src/big.test.ts": "import { describe, it } from 'vitest'\nimport { compute } from './core'\ndescribe('large', () => {\n" + padding + "  it('calls core', () => compute())\n})\n",
	})
	calls := goEdges(t, db, root, "call")
	if _, ok := calls["it->compute@304"]; !ok {
		t.Fatalf("nested test inside >8 KiB describe block was dropped: %+v", calls)
	}
}

func TestPythonAbsoluteImportsNeedAnImportRoot(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"app/__init__.py":             "",
		"app/logging.py":              "def info(m):\n    return m\n",
		"app/service.py":              "import logging\nfrom app.store import save\n\ndef run():\n    logging.info('x')\n    save()\n",
		"app/store.py":                "def save():\n    pass\n",
		"tools/yaml.py":               "def dump():\n    pass\n",
		"lib/src/kit.py":              "def cut():\n    pass\n",
		"lib/tests/check.py":          "import kit\nimport yaml\n\ndef check():\n    kit.cut()\n    yaml.dump()\n",
		"packages/a/core/__init__.py": "",
		"packages/a/core/x.py":        "def share():\n    pass\n",
		"packages/b/web/y.py":         "from core.x import share\n\ndef page():\n    share()\n",
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"run->info@5":   {"unresolved", ""}, // the standard library's
		"run->save@6":   {"lexical", "app/store.py:save:1"},
		"check->cut@5":  {"lexical", "lib/src/kit.py:cut:1"},
		"check->dump@6": {"unresolved", ""}, // an installed package
		"page->share@4": {"lexical", "packages/a/core/x.py:share:1"},
	})
}

func TestLexicalCallsOnSelfAreStoredWithoutTarget(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"repo.py":  "class Repo:\n    def get(self):\n        return self._load()\n\n    def _load(self):\n        return 1\n",
		"repo.ts":  "export class Store {\n  read() {\n    return this.fetch();\n  }\n  fetch() { return 1; }\n}\n",
		"Box.java": "class Box {\n  int open() {\n    return this.lift();\n  }\n  int lift() { return 1; }\n}\n",
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"get->_load@3":  {"unresolved", ""},
		"read->fetch@3": {"unresolved", ""},
		"open->lift@3":  {"unresolved", ""},
	})
}
