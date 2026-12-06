package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// A malformed message used to end the stdio session: the SDK closes the
// connection on the first frame it cannot decode. Each bad line now gets a
// JSON-RPC error and the session keeps serving.
func TestMCPStdioSurvivesMalformedInput(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clientOut, serverIn := io.Pipe()
	serverOut, clientIn := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- newMCPServer(root, filepath.Join(t.TempDir(), "graph.db")).Run(ctx, newFilteredStdioTransport(clientOut, clientIn))
	}()
	t.Cleanup(func() {
		cancel()
		serverIn.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	replies := bufio.NewScanner(serverOut)
	replies.Buffer(make([]byte, 1<<20), 1<<20)
	next := func() rpcReply {
		t.Helper()
		lines := make(chan []byte, 1)
		go func() {
			if replies.Scan() {
				lines <- append([]byte(nil), replies.Bytes()...)
			}
			close(lines)
		}()
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("server closed the session: %v", replies.Err())
			}
			var reply rpcReply
			if err := json.Unmarshal(line, &reply); err != nil {
				t.Fatalf("invalid reply %q: %v", line, err)
			}
			return reply
		case <-time.After(10 * time.Second):
			t.Fatal("no reply")
		}
		return rpcReply{}
	}
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(serverIn, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	expectError := func(code int, id string) {
		t.Helper()
		reply := next()
		if reply.Error == nil || reply.Error.Code != code || string(reply.ID) != id {
			t.Fatalf("want error %d for id %s, got %+v (id %s)", code, id, reply.Error, reply.ID)
		}
	}

	send("{bad json")
	expectError(jsonrpcParseError, "null")
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if reply := next(); string(reply.ID) != "1" || reply.Error != nil || !strings.Contains(string(reply.Result), `"trace-graph"`) {
		t.Fatalf("initialize after malformed input: %+v %s", reply, reply.Result)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`[{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`)
	expectError(jsonrpcInvalidRequest, "null")
	send(`{"jsonrpc":"1.0","id":"x","method":"tools/list"}`)
	expectError(jsonrpcInvalidRequest, `"x"`)
	send(`"just a string"`)
	expectError(jsonrpcInvalidRequest, "null")
	send("   ")
	send(`  {"jsonrpc":"2.0", "id":3, "method":"tools/list"}  `)
	if reply := next(); string(reply.ID) != "3" || reply.Error != nil || !strings.Contains(string(reply.Result), "graph_search") {
		t.Fatalf("tools/list after malformed input: %+v", reply)
	}
}

func TestMCPToolPanicIsContained(t *testing.T) {
	var diagnostics bytes.Buffer
	previous := mcpDiagnostics
	mcpDiagnostics = &diagnostics
	t.Cleanup(func() { mcpDiagnostics = previous })

	server := mcp.NewServer(&mcp.Implementation{Name: "t"}, nil)
	type empty struct{}
	mcp.AddTool(server, &mcp.Tool{Name: "explode"}, containTool("explode", func(context.Context, *mcp.CallToolRequest, empty) (*mcp.CallToolResult, empty, error) {
		var m map[string]int
		m["x"] = 1 // nil map write
		return nil, empty{}, nil
	}))
	mcp.AddTool(server, &mcp.Tool{Name: "fine"}, containTool("fine", func(context.Context, *mcp.CallToolRequest, empty) (*mcp.CallToolResult, empty, error) {
		return nil, empty{}, nil
	}))
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	session, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "explode"})
	if err != nil || !result.IsError {
		t.Fatalf("panicking tool: %v %+v", err, result)
	}
	if !strings.Contains(diagnostics.String(), "explode panicked") {
		t.Fatalf("panic not logged: %q", diagnostics.String())
	}
	if result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "fine"}); err != nil || result.IsError {
		t.Fatalf("server unusable after a contained panic: %v %+v", err, result)
	}
}

func TestReadMCPLineDiscardsOversizedLines(t *testing.T) {
	input := strings.Repeat("x", maxMCPLine+10) + "\n{}\n"
	r := bufio.NewReaderSize(strings.NewReader(input), 64<<10)
	line, tooLong, err := readMCPLine(r)
	if err != nil || !tooLong || line != nil {
		t.Fatalf("oversized line: %d bytes, %v, %v", len(line), tooLong, err)
	}
	line, tooLong, err = readMCPLine(r)
	if err != nil || tooLong || string(line) != "{}" {
		t.Fatalf("next line: %q %v %v", line, tooLong, err)
	}
	if _, _, err := readMCPLine(r); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
}

// FuzzMCPDecode checks the stdio input filter: every non-blank line is either
// forwarded as exactly one frame the SDK can decode (one JSON value followed
// by a newline) or answered with a JSON-RPC parse or invalid-request error.
func FuzzMCPDecode(f *testing.F) {
	for _, seed := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","result":{}}`,
		`{"jsonrpc":"2.0","id":1,"error":{"code":1,"message":"x"}}`,
		`{bad json`,
		`[{"jsonrpc":"2.0","id":1,"method":"x"}]`,
		`[]`,
		`{"jsonrpc":"2.0","id":{},"method":"x"}`,
		`{"jsonrpc":"2.0","id":1,"method":"x"} {"jsonrpc":"2.0","id":2,"method":"y"}`,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"\xff\"}",
		`null`, `1`, `"s"`, ` `, "",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		if bytes.ContainsAny(line, "\n") {
			return // lines are split before classification
		}
		message, response := classifyMCPLine(line)
		if message != nil && response != nil {
			t.Fatalf("both forwarded and answered: %q", line)
		}
		if message == nil && response == nil {
			if len(bytes.TrimSpace(line)) != 0 {
				t.Fatalf("non-blank line dropped silently: %q", line)
			}
			return
		}
		if response != nil {
			var reply rpcReply
			if err := json.Unmarshal(response, &reply); err != nil || reply.Error == nil || (reply.Error.Code != jsonrpcParseError && reply.Error.Code != jsonrpcInvalidRequest) || !bytes.HasSuffix(response, []byte("\n")) {
				t.Fatalf("bad error reply %q for %q", response, line)
			}
			return
		}
		if bytes.Count(message, []byte("\n")) != 1 || !bytes.HasSuffix(message, []byte("\n")) {
			t.Fatalf("forwarded frame is not one line: %q", message)
		}
		// The SDK frames with a json.Decoder and rejects any byte after the
		// value other than a line ending.
		source := bytes.NewReader(message)
		decoder := json.NewDecoder(source)
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			t.Fatalf("forwarded frame does not decode: %q: %v", message, err)
		}
		rest, _ := io.ReadAll(io.MultiReader(decoder.Buffered(), source))
		if string(rest) != "\n" {
			t.Fatalf("trailing data %q after %q", rest, raw)
		}
		if _, err := jsonrpc.DecodeMessage(raw); err != nil {
			t.Fatalf("forwarded frame is not a JSON-RPC message: %q: %v", raw, err)
		}
	})
}
