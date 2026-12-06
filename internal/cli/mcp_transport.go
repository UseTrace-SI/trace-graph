package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxMCPLine bounds one inbound JSON-RPC message. Tool arguments are at
// most a few kilobytes; the bound only stops a runaway client from making
// the server buffer without limit.
const maxMCPLine = 4 << 20

// JSON-RPC 2.0 error codes for messages the server never hands to the SDK.
const (
	jsonrpcParseError     = -32700
	jsonrpcInvalidRequest = -32600
)

// mcpDiagnostics receives server-side diagnostics such as contained panics.
// Standard output carries the protocol, so they go to standard error.
var mcpDiagnostics io.Writer = os.Stderr

// lockedWriter serializes whole-message writes from the SDK and from the
// input filter, so their newline-delimited messages never interleave.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (l *lockedWriter) Close() error { return nil }

// newFilteredStdioTransport serves MCP over newline-delimited JSON like
// mcp.StdioTransport, except that one malformed message no longer ends the
// session. The SDK closes the connection on the first frame it cannot
// decode, dropping every in-flight response; here each line is checked
// first, a bad one is answered with a JSON-RPC error, and only well-formed
// single messages reach the SDK.
func newFilteredStdioTransport(in io.Reader, out io.Writer) mcp.Transport {
	writer := &lockedWriter{w: out}
	reader, forward := io.Pipe()
	go filterMCPInput(in, forward, writer)
	return &mcp.IOTransport{Reader: reader, Writer: writer}
}

// filterMCPInput copies well-formed messages from in to forward, one per
// line, and answers the rest on reply. It closes forward at the end of in.
func filterMCPInput(in io.Reader, forward *io.PipeWriter, reply io.Writer) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fmt.Fprintf(mcpDiagnostics, "trace-graph mcp: input filter panic: %v\n%s", recovered, debug.Stack())
			forward.CloseWithError(fmt.Errorf("input filter panic: %v", recovered))
		}
	}()
	lines := bufio.NewReaderSize(in, 64<<10)
	for {
		line, tooLong, err := readMCPLine(lines)
		if len(line) > 0 || tooLong {
			var message, response []byte
			if tooLong {
				response = jsonrpcErrorResponse(nil, jsonrpcInvalidRequest, fmt.Sprintf("message exceeds %d bytes", maxMCPLine))
			} else {
				message, response = classifyMCPLine(line)
			}
			if response != nil {
				if _, werr := reply.Write(response); werr != nil {
					forward.CloseWithError(werr)
					return
				}
			}
			if message != nil {
				if _, werr := forward.Write(message); werr != nil {
					return // the session closed its end
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				forward.Close()
			} else {
				forward.CloseWithError(err)
			}
			return
		}
	}
}

// readMCPLine returns the next line without its line ending. A line longer
// than maxMCPLine is consumed and discarded, and reported as tooLong.
func readMCPLine(r *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		chunk, isPrefix, readErr := r.ReadLine()
		if !tooLong {
			if len(line)+len(chunk) > maxMCPLine {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if readErr != nil {
			return line, tooLong, readErr
		}
		if !isPrefix {
			return line, tooLong, nil
		}
	}
}

// classifyMCPLine decides what happens to one inbound line: message is the
// normalized frame to forward (a single JSON-RPC message, compacted, with a
// trailing newline) and response a JSON-RPC error to send back. Blank lines
// yield neither.
func classifyMCPLine(line []byte) (message, response []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if !json.Valid(trimmed) {
		return nil, jsonrpcErrorResponse(nil, jsonrpcParseError, "parse error: invalid JSON")
	}
	if trimmed[0] == '[' {
		// MCP 2025-06-18 removed JSON-RPC batching; the SDK ends the
		// session on a batch once that version is negotiated.
		return nil, jsonrpcErrorResponse(nil, jsonrpcInvalidRequest, "batch requests are not supported")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, jsonrpcErrorResponse(nil, jsonrpcParseError, "parse error: invalid JSON")
	}
	if _, err := jsonrpc.DecodeMessage(compact.Bytes()); err != nil {
		return nil, jsonrpcErrorResponse(requestID(trimmed), jsonrpcInvalidRequest, "invalid request: not a JSON-RPC 2.0 message")
	}
	compact.WriteByte('\n')
	return compact.Bytes(), nil
}

// requestID returns the id of an object message when it is a string or a
// number, so an invalid request can still be correlated; otherwise nil.
func requestID(message []byte) json.RawMessage {
	var envelope struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(message, &envelope) != nil || len(envelope.ID) == 0 {
		return nil
	}
	switch envelope.ID[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return envelope.ID
	}
	return nil
}

func jsonrpcErrorResponse(id json.RawMessage, code int, message string) []byte {
	if id == nil {
		id = json.RawMessage("null")
	}
	encoded, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{JSONRPC: "2.0", ID: id, Error: struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}{code, message}})
	if err != nil {
		encoded = []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":null,"error":{"code":%d,"message":"internal error"}}`, jsonrpcParseError))
	}
	return append(encoded, '\n')
}

// containTool turns a panic in a tool handler into a tool error, so one
// failing call cannot crash the server and drop every other session
// response. The stack goes to mcpDiagnostics.
func containTool[In, Out any](name string, handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, request *mcp.CallToolRequest, input In) (result *mcp.CallToolResult, output Out, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				fmt.Fprintf(mcpDiagnostics, "trace-graph mcp: %s panicked: %v\n%s", name, recovered, debug.Stack())
				var zero Out
				result, output, err = nil, zero, fmt.Errorf("internal error in %s; the server is still running", name)
			}
		}()
		return handler(ctx, request, input)
	}
}
