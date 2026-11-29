package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP over stdio through the official SDK, which answers both the 2026-07-28 revision and the
// earlier ones that open with initialize.

const instructions = "Memory by directory: find before a task, show to read one fact, new to save what you verified. A directory reads its own memory, its ancestors' and the global one."

// readOnly is set in full: the SDK writes both hints, so an unset one would read as false.
var readOnly = &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}

// tools is what a client that loads schemas up front pays for in every session: keep it short.
var tools = []*mcp.Tool{
	{Name: "find", Description: "Search memory before a task: ranked facts, one line each (id, project, date, heading). dir reads from that directory instead of the server's.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"terms":{"type":"array","items":{"type":"string"}},"project":{"type":"string"},"limit":{"type":"integer"},"dir":{"type":"string"}},"required":["terms"]}`), Annotations: readOnly},
	{Name: "show", Description: "Read whole facts by the ids find printed, with later facts that cite or correct them.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","items":{"type":"string"}},"dir":{"type":"string"}},"required":["ids"]}`), Annotations: readOnly},
	{Name: "notes", Description: "Standing notes: the projects; with project, its files; with file, that file's rules.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"project":{"type":"string"},"file":{"type":"string"},"dir":{"type":"string"}}}`), Annotations: readOnly},
	{Name: "new", Description: "Save what you verified: body is the entry, markdown with one '## ' heading per fact followed by Trap, Evidence and Apply. Without body it writes a skeleton. Returns the path; never overwrites. global writes to the global memory; assets are files or folders copied beside it.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"topic":{"type":"string"},"task":{"type":"string"},"body":{"type":"string"},"project":{"type":"string"},"global":{"type":"boolean"},"assets":{"type":"array","items":{"type":"string"}},"dir":{"type":"string"}},"required":["topic","task"]}`)},
	{Name: "dirs", Description: "List every directory that has a memory.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false}`), Annotations: readOnly},
}

// serve answers MCP on in and out until in closes. Nothing else reaches out.
func serve(e env, in io.Reader, out io.Writer) error {
	s := mcp.NewServer(&mcp.Implementation{Name: "smooth", Version: version}, &mcp.ServerOptions{
		Instructions: instructions,
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.TTLMs = 3600000 },
	})
	for _, t := range tools {
		s.AddTool(t, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			text, failed := e.call(t.Name, req.Params.Arguments)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: failed}, nil
		})
	}
	return s.Run(context.Background(), &mcp.IOTransport{Reader: io.NopCloser(in), Writer: nopCloser{out}})
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// call runs one tool and returns the text the command line would print.
func (e env) call(name string, raw json.RawMessage) (text string, failed bool) {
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
		Assets  []string `json:"assets"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "bad arguments: " + err.Error(), true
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
		text, err = e.create(a.Dir, a.Global, a.Project, a.Topic, a.Task, a.Body, a.Assets)
	case "dirs":
		text, err = e.dirs()
	}
	var m miss
	switch {
	case errors.As(err, &m):
		return string(m), false
	case err != nil:
		return err.Error(), true
	}
	return text, false
}
