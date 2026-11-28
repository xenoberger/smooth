package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// MCP over stdio, for both generations of the protocol: the 2026-07-28 revision, where every
// request names its version in _meta and there is no handshake, and the earlier ones, which
// open with initialize.
// ponytail: hand-rolled on encoding/json; take the official Go SDK when HTTP is wanted.

const modern = "2026-07-28"

var legacy = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const (
	metaVersion = "io.modelcontextprotocol/protocolVersion"
	metaCaps    = "io.modelcontextprotocol/clientCapabilities"
	metaServer  = "io.modelcontextprotocol/serverInfo"

	instructions = "Memory by directory: find before a task, show to read one fact, new to save what you verified. A directory reads its own memory, its ancestors' and the global one."
)

type object = map[string]any

var serverInfo = object{"name": "smooth", "version": version}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations object          `json:"annotations,omitempty"`
}

var readOnly = object{"readOnlyHint": true}

// tools is what a client that loads schemas up front pays for in every session: keep it short.
var tools = []tool{
	{"find", "Search memory before a task: ranked facts, one line each (id, project, date, heading). dir reads from that directory instead of the server's.",
		json.RawMessage(`{"type":"object","properties":{"terms":{"type":"array","items":{"type":"string"}},"project":{"type":"string"},"limit":{"type":"integer"},"dir":{"type":"string"}},"required":["terms"]}`), readOnly},
	{"show", "Read whole facts by the ids find printed, with later facts that cite or correct them.",
		json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","items":{"type":"string"}},"dir":{"type":"string"}},"required":["ids"]}`), readOnly},
	{"notes", "Standing notes: the projects; with project, its files; with file, that file's rules.",
		json.RawMessage(`{"type":"object","properties":{"project":{"type":"string"},"file":{"type":"string"},"dir":{"type":"string"}}}`), readOnly},
	{"new", "Save what you verified: body is the entry, markdown with one '## ' heading per fact followed by Trap, Evidence and Apply. Without body it writes a skeleton. Returns the path; never overwrites. global writes to the global memory.",
		json.RawMessage(`{"type":"object","properties":{"topic":{"type":"string"},"task":{"type":"string"},"body":{"type":"string"},"project":{"type":"string"},"global":{"type":"boolean"},"dir":{"type":"string"}},"required":["topic","task"]}`), nil},
	{"dirs", "List every directory that has a memory.",
		json.RawMessage(`{"type":"object","additionalProperties":false}`), readOnly},
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Meta            map[string]json.RawMessage `json:"_meta"`
		ProtocolVersion string                     `json:"protocolVersion"`
		Name            string                     `json:"name"`
		Arguments       json.RawMessage            `json:"arguments"`
	} `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// serve answers one JSON-RPC message per line until stdin closes. Nothing else reaches stdout.
func serve(e env, in io.Reader, out io.Writer) error {
	r := bufio.NewReader(in)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	for {
		line, err := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			if resp := e.answer(line); resp != nil {
				if werr := enc.Encode(resp); werr != nil {
					return werr
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// answer handles one message; a notification gets nil.
func (e env) answer(line []byte) object {
	fail := func(id json.RawMessage, code int, msg string, data any) object {
		if id == nil {
			id = json.RawMessage("null")
		}
		return object{"jsonrpc": "2.0", "id": id, "error": rpcError{code, msg, data}}
	}
	if line[0] == '[' {
		return fail(nil, -32600, "batches are not supported", nil)
	}
	var q request
	if err := json.Unmarshal(line, &q); err != nil {
		return fail(nil, -32700, "parse error: "+err.Error(), nil)
	}
	if q.ID == nil {
		return nil
	}
	var asked string
	if raw, ok := q.Params.Meta[metaVersion]; ok {
		_ = json.Unmarshal(raw, &asked)
	}
	stateless := asked != ""
	if stateless && asked != modern {
		return fail(q.ID, -32022, "Unsupported protocol version", object{"supported": []string{modern}, "requested": asked})
	}
	if _, ok := q.Params.Meta[metaCaps]; stateless && !ok {
		return fail(q.ID, -32602, "missing _meta "+metaCaps, nil)
	}
	done := func(result object) object {
		if stateless {
			result["resultType"] = "complete"
			result["_meta"] = object{metaServer: serverInfo}
		}
		return object{"jsonrpc": "2.0", "id": q.ID, "result": result}
	}
	cached := func(result object) object {
		if stateless {
			result["ttlMs"], result["cacheScope"] = 3600000, "public"
		}
		return done(result)
	}
	switch {
	case q.Method == "server/discover" && stateless:
		return cached(object{"supportedVersions": append([]string{modern}, legacy...), "capabilities": object{"tools": object{}}, "instructions": instructions})
	case q.Method == "server/discover":
		return fail(q.ID, -32602, "server/discover needs _meta "+metaVersion, nil)
	case q.Method == "initialize" && !stateless:
		v := legacy[0]
		for _, known := range legacy {
			if known == q.Params.ProtocolVersion {
				v = known
			}
		}
		return done(object{"protocolVersion": v, "capabilities": object{"tools": object{}}, "serverInfo": serverInfo, "instructions": instructions})
	case q.Method == "ping" && !stateless:
		return done(object{})
	case q.Method == "tools/list":
		return cached(object{"tools": tools})
	case q.Method == "tools/call":
		text, failed, known := e.call(q.Params.Name, q.Params.Arguments)
		if !known {
			return fail(q.ID, -32602, "Unknown tool: "+q.Params.Name, nil)
		}
		return done(object{"content": []object{{"type": "text", "text": text}}, "isError": failed})
	}
	return fail(q.ID, -32601, "method not found: "+q.Method, nil)
}

// call runs one tool and returns the text the command line would print.
func (e env) call(name string, raw json.RawMessage) (text string, failed, known bool) {
	var a struct {
		Terms   []string `json:"terms"`
		IDs     []string `json:"ids"`
		Project string   `json:"project"`
		File    string   `json:"file"`
		Dir     string   `json:"dir"`
		Topic   string   `json:"topic"`
		Task    string   `json:"task"`
		Body    *string  `json:"body"`
		Limit   int      `json:"limit"`
		Global  bool     `json:"global"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "bad arguments: " + err.Error(), true, true
		}
	}
	var err error
	switch name {
	case "find":
		text, err = e.find(a.Dir, a.Project, a.Limit, a.Terms)
	case "show":
		text, err = e.show(a.Dir, a.IDs)
	case "notes":
		var args []string
		if a.Project != "" {
			args = append(args, a.Project)
			if a.File != "" {
				args = append(args, a.File)
			}
		}
		text, err = e.notes(a.Dir, args)
	case "new":
		text, err = e.create(a.Dir, a.Global, a.Project, a.Topic, a.Task, a.Body)
	case "dirs":
		text, err = e.dirs()
	default:
		return "", false, false
	}
	var m miss
	switch {
	case errors.As(err, &m):
		return string(m), false, true
	case err != nil:
		return err.Error(), true, true
	}
	return text, false, true
}
