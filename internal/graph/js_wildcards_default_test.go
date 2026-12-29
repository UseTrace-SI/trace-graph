//go:build !treesitter

package graph

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

func TestJSWildcardCombinesCompleteModules(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"one.js": "export function load() {}\nfunction hidden() {}\nexport function both() {}\n",
		"two.js": "export function save() {}\nexport const both = 0x10;\n",
		"api.js": `import { load } from './one.js'
export function local() { load() }
export * from './one.js';
export * as helpers from './two.js';
export {save as publish} from './two.js';
export * from './two.js';
`,
		"use.js": `import boot, { load, save, both, hidden, publish, helpers } from './api.js'
import * as api from './api.js'
function call() {
  load()
  save()
  both()
  hidden()
  publish()
  helpers.save()
  api.load()
  api.both()
  boot()
}
`,
	})
	one, two, none := lexEdge("one.js:load:1"), lexEdge("two.js:save:1"), lexEdge("")
	want := map[string]goEdge{
		"local->load@2": one,
		"call->load@4":  one, "call->save@5": two,
		"call->both@6": none, "call->hidden@7": none,
		"call->publish@8": two, "call->save@9": two,
		"call->load@10": one, "call->both@11": none, "call->boot@12": none,
	}
	expectEdges(t, goEdges(t, db, root, "call"), want)
}

func TestJSWildcardDoesNotGuessOnRefresh(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"one.ts":    "export function run() {}\n",
		"two.ts":    "export function other() {}\n",
		"api.ts":    "export * from './one'\nexport * from './two'\n",
		"client.ts": "import {run} from './api'\nfunction start() { run() }\n",
	})
	want := func(resolve bool) {
		t.Helper()
		target := ""
		if resolve {
			target = "one.ts:run:1"
		}
		if _, err := AnalyzeRepo(root, db); err != nil {
			t.Fatal(err)
		}
		expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"start->run@2": lexEdge(target)})
	}
	want(true)
	for _, body := range []string{
		"export function run() {}\n",
		"export const run = 1;\n",
		"export const x = 1, run = 0;\n",
		"export const {run} = other;\n",
		"export type { run } from './one'\n",
		"export { other as run } from './missing'\n",
		"export function other() {} export const run = 3;\n",
		"export * from './api'\n",
		"export * from './one'\nexport function extra() {}\n",
		"export function ok() {}\nexport { 'run' } from './other'\n",
		"export const other = 2;\nexport const run = (v) => v\n",
		"module.exports = {run}\n",
	} {
		revisionTestWrite(t, root, "two.ts", body)
		want(false)
	}
	revisionTestWrite(t, root, "two.ts", "export const other = 0x10;\n")
	want(true)
	if err := os.Remove(filepath.Join(root, "two.ts")); err != nil {
		t.Fatal(err)
	}
	want(false)
	revisionTestWrite(t, root, "two.ts", "export function work() {}\n")
	want(true)
}

func TestJSWildcardLocalOverridesLimitsAndLiterals(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"one.js":    "export function run() {}\n",
		"two.js":    "export function safe() {}\n",
		"api.js":    "export * from './one.js'\nexport * from './two.js'\n",
		"client.js": "import {run} from './api.js'\nfunction start() { run() }\n",
	})
	for _, tc := range []struct{ source, target string }{
		{"export const run = 5;\nexport * from './one.js';\n", ""},
		{"export function run() {}\nexport * from './one.js'\n", "api.js:run:1"},
		{"export { safe as run } from './two.js'\nexport * from './one.js'\n", "two.js:safe:1"},
		{"export * from './one.js';\nexport type * from './two.js';\n", ""},
		{"export * from './one.js';\nexport * from 'external';\n", ""},
		{"export * from './one.js'; export * from './missing.js';\n", ""},
		{"export * from './one.js';\nexport * from './tw\\o.js';\n", ""},
		{"export * from './one.js';\n" + strings.Repeat("export * from './two.js';\n", 16), ""},
		{"const text = \"export * from './no.js'\";\nexport /* note */ * from './one.js'\nexport * from './two.js'\n", "one.js:run:1"},
	} {
		revisionTestWrite(t, root, "api.js", tc.source)
		if _, err := AnalyzeRepo(root, db); err != nil {
			t.Fatal(err)
		}
		expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"start->run@2": lexEdge(tc.target)})
	}
}

func TestJSWildcardUsesCommittedSources(t *testing.T) {
	root := revisionTestRepo(t)
	revisionTestWrite(t, root, "one.js", "export function start() {}\n")
	revisionTestWrite(t, root, "two.js", "export function finish() {}\n")
	revisionTestWrite(t, root, "api.js", "export * from './one.js'\nexport * from './two.js'\n")
	revisionTestWrite(t, root, "use.js", "import {start} from './api.js'\nfunction run() { start() }\n")
	base := revisionTestCommit(t, root)
	revisionTestWrite(t, root, "two.js", "export const start = 1;\n")
	head := revisionTestCommit(t, root)
	revisionTestWrite(t, root, "one.js", "// No worktree source should be read.\n")
	ctx := context.Background()
	pair, err := PrepareRevisionPair(ctx, root, base, head)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, side := range []string{"base", "head", "base"} {
		if _, err := pair.AnalyzeForReview(ctx, side, db); err != nil {
			t.Fatal(err)
		}
		id := ""
		if side == "base" {
			id = "one.js:start:1"
		}
		expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"run->start@2": lexEdge(id)})
	}
}
