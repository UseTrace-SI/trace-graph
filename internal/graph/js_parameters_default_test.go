//go:build !treesitter

package graph

import "testing"

func TestJSParametersIncludeDestructuredDefaults(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"lib.js": "export function create() {}\nexport function read() {}\n",
		"api.js": `import {create, read} from './lib.js'
function run ({
  optional = false,
  dispatcher = create(),
  source: alias = read()
} = {}) { alias() }
function array([first = create(), second = read()]) { first() }
function shadow({ optional = false, create, callback = create() }) { create() }
function self({read = read()}) { read() }
function renamed({read: local = read()}) { local() }
`,
		"typed.ts": `import {create} from './lib.js'
function typed({loader = create()}: { loader: () => void, typeOnly(): number }) {
   loader()
}
`,
	})
	create, read, none := lexEdge("lib.js:create:1"), lexEdge("lib.js:read:2"), lexEdge("")
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"run->create@4": create, "run->read@5": read, "run->alias@6": none,
		"array->create@7": create, "array->read@7": read, "array->first@7": none,
		"shadow->create@8": {resolution: "unresolved", target: "|"},
		"self->read@9":     {resolution: "unresolved", target: "|"},
		"renamed->read@10": read, "renamed->local@10": none,
		"typed->create@2": create, "typed->loader@3": none,
	})
}

func TestJSParameterWritesCannotChangeExternalFunctions(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"api.js": `function connect() {}
function test() {}
function changed() {}
function reload() {}
class Client {
  constructor(url, {
     timeout,
     connect,
     test: callback
  } = {}) {
    connect = mock
    test = fake
    connect()
  }
}
function local(reload) { reload = custom }
function update() { changed = mocked }
function run() {
  connect()
  test()
  changed()
  reload()
}
`,
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{
		"constructor->connect@13": lexEdge(""),
		"run->connect@19":         lexEdge("api.js:connect:1"),
		"run->test@20":            lexEdge(""), "run->changed@21": lexEdge(""),
		"run->reload@22": lexEdge("api.js:reload:4"),
	})
}

func TestJSReturnBeforeHoistedHelper(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"api.js": `function request(response) {
  dispatch()
  return response

  function dispatch() {
    return send(response)
    function send(value) { return value }
  }
}
function expression() {
  save()
  return (
    function save() {}
  )
}
function operator() {
  read()
  return value ||
    function read() {}
}
function ended() {
  finish()
  return value;
  function finish() {}
}
`,
	})
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"ended->finish@22": lexEdge("api.js:finish:24"),
		"request->dispatch@2": lexEdge("api.js:dispatch:5"),
		"dispatch->send@6":    lexEdge("api.js:send:7"),
		"expression->save@11": lexEdge(""), "operator->read@17": lexEdge(""),
	})
}
