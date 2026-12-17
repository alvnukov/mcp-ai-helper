package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	basemcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/alvnukov/mcp-ai-helper/internal/command"
	"github.com/alvnukov/mcp-ai-helper/internal/config"
	"github.com/alvnukov/mcp-ai-helper/internal/evidence"
)

type rpcParams = map[string]interface{}

type rpcReply struct {
	Error  *struct{ Code int }
	Result struct {
		Capabilities      map[string]json.RawMessage
		SupportedVersions []string
		ProtocolVersion   string
		Tools             []struct {
			Name        string
			InputSchema rpcParams
		}
		Content []struct{ Text string }
		IsError bool
	}
}

// Go through the SDK dispatcher, including capability negotiation and schema
// validation. Calling a registered handler directly would skip both.
func callRPC(t *testing.T, srv *server.MCPServer, modern bool, method string, params rpcParams) rpcReply {
	t.Helper()
	client := rpcParams{"name": "test", "version": "1"}
	if modern {
		params["_meta"] = rpcParams{
			"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
			"io.modelcontextprotocol/clientInfo":         client,
			"io.modelcontextprotocol/clientCapabilities": rpcParams{},
		}
	} else if method == "initialize" {
		params = rpcParams{"clientInfo": client, "capabilities": rpcParams{}, "protocolVersion": "2025-11-25"}
	}
	frame, err := json.Marshal(rpcParams{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(srv.HandleMessage(t.Context(), frame))
	if err != nil {
		t.Fatal(err)
	}
	var reply rpcReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestMCPContractDiscovery(t *testing.T) {
	for _, modern := range []bool{false, true} {
		for _, guidance := range []bool{false, true} {
			cfg := allLayersConfig()
			cfg.Layers.Guidance.Enabled = &guidance
			srv := New(cfg)
			method := "initialize"
			if modern {
				method = "server/discover"
			}
			discovery := callRPC(t, srv, modern, method, rpcParams{})
			r := discovery.Result
			if discovery.Error != nil || modern && !slices.Contains(r.SupportedVersions, "2026-07-28") || !modern && r.ProtocolVersion != "2025-11-25" {
				t.Fatalf("%s negotiation failed: %+v", method, discovery)
			}
			for name, want := range map[string]bool{"tools": true, "resources": guidance, "prompts": guidance} {
				if _, ok := r.Capabilities[name]; ok != want {
					t.Fatalf("%s %s = %v, want %v", method, name, ok, want)
				}
			}
			list := callRPC(t, srv, modern, "tools/list", rpcParams{})
			var names []string
			for _, tool := range list.Result.Tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, toolNames(srv)) || slices.Contains(names, "tool_manifest") != guidance {
				t.Fatalf("%s inventory differs: %v", method, names)
			}
			if !guidance {
				continue
			}
			manifest := callRPC(t, srv, modern, "tools/call", rpcParams{"name": "tool_manifest"})
			var got struct{ Tools []string }
			if len(manifest.Result.Content) != 1 || json.Unmarshal([]byte(manifest.Result.Content[0].Text), &got) != nil || !slices.Equal(got.Tools, names) {
				t.Fatalf("%s: tool_manifest disagrees with tools/list", method)
			}
			hints := callRPC(t, srv, modern, "tools/call", rpcParams{"name": "assistant_guidance"}).Result.Content
			if len(hints) != 1 || !strings.Contains(hints[0].Text, strings.Join(names, ", ")) {
				t.Fatal("guidance must identify registered tools")
			}
		}
	}
}

// The SDK skips invalid schemas. Compiling each public schema here makes
// malformed declarations fail the build even on rarely enabled layers.
func TestMCPContractSchemas(t *testing.T) {
	repo := t.TempDir()
	cfg := allLayersConfig()
	cfg.Integrations.Jira.AllowedRepositories = []string{repo}
	cfg.Integrations.Confluence.AllowedRepositories = []string{repo}
	srv := NewForRepository(cfg, repo)
	list := callRPC(t, srv, true, "tools/list", rpcParams{})
	if len(list.Result.Tools) != len(srv.ListTools()) || srv.GetTool("jira_update") == nil || srv.GetTool("confluence") == nil {
		t.Fatal("expected the complete inventory including scoped integrations")
	}
	for _, tool := range list.Result.Tools {
		t.Run(tool.Name, func(t *testing.T) {
			c := jsonschema.NewCompiler()
			const uri = "urn:helper:schema"
			if err := c.AddResource(uri, tool.InputSchema); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Compile(uri); err != nil {
				t.Fatal(err)
			}
			props, _ := tool.InputSchema["properties"].(rpcParams)
			if tool.Name == "task" {
				statuses, _ := props["active_statuses"].(rpcParams)
				if statuses["type"] != "array" {
					t.Fatal("active_statuses must match the batch request's string slice")
				}
			}
			for key, value := range props {
				prop, _ := value.(rpcParams)
				if prop["type"] == "array" && prop["items"] == nil {
					t.Errorf("%s lacks an item schema", key)
				}
			}
		})
	}
}

func TestMCPContractCalls(t *testing.T) {
	srv := New(&config.Config{})
	dir := t.TempDir()
	for _, tc := range []struct {
		tool     string
		args     rpcParams
		failed   bool
		contains string
	}{
		{"file", rpcParams{"action": "list", "repo_path": dir}, false, "entries"},
		{"file", rpcParams{"action": "list"}, true, "repo_path"},
		{"run", rpcParams{"action": "schema"}, false, "step_tools"},
		{"run", rpcParams{"action": "workflow_status", "workflow_id": "unknown"}, true, "unknown workflow_id"},
		{"run", rpcParams{"action": "workflow", "preview": true}, true, "repo_path"},
		{"run", rpcParams{"action": "pipeline", "command": "echo test"}, true, "repo_path"},
		{"run", rpcParams{"action": "workflow", "repo_path": dir, "steps": []string{"bad"}, "preview": true}, true, "steps"},
		{"command", rpcParams{"action": "get", "command_id": "unknown", "mode": "missing"}, true, "mode"},
		{"command", rpcParams{"action": "list", "status": "failed"}, false, ""},
		{"language_detect", rpcParams{"paths": []int{42}}, true, "paths"},
	} {
		r := callRPC(t, srv, true, "tools/call", rpcParams{"name": tc.tool, "arguments": tc.args})
		if r.Error != nil || r.Result.IsError != tc.failed || len(r.Result.Content) != 1 || !strings.Contains(r.Result.Content[0].Text, tc.contains) {
			t.Errorf("%s %v: %+v", tc.tool, tc.args, r)
		}
	}
	if r := callRPC(t, srv, true, "tools/call", rpcParams{"name": "missing"}); r.Error == nil {
		t.Error("unknown tool must be a protocol error")
	}
}

func TestMCPContractHandlerErrors(t *testing.T) {
	srv := New(&config.Config{})
	for _, name := range []string{"raised", "panics"} {
		srv.AddTool(basemcp.NewTool(name), func(context.Context, basemcp.CallToolRequest) (*basemcp.CallToolResult, error) {
			if name == "panics" {
				panic("private diagnostic")
			}
			return nil, errors.New("operation failed")
		})
		r := callRPC(t, srv, false, "tools/call", rpcParams{"name": name})
		if r.Error != nil || !r.Result.IsError || len(r.Result.Content) != 1 || strings.Contains(r.Result.Content[0].Text, "private diagnostic") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestMCPContractCommandViews(t *testing.T) {
	record := command.Result{CommandID: "test", Status: "failed", ExitCode: 1, Command: "compile", StdoutTail: []string{"output"}, EvidenceLines: []evidence.Line{{Text: "error"}}, EvidenceDistilled: true}
	for _, mode := range []string{"", "result", "status", "tail", "evidence"} {
		res, err := commandView(record, mode)
		if err != nil {
			t.Fatal(err)
		}
		fields := resultMap(t, res)
		full := mode == "" || mode == "result"
		for key, want := range map[string]bool{"command_id": true, "status": true, "exit_code": true, "command": full, "stdout_tail": full || mode == "tail", "evidence_lines": full || mode == "evidence"} {
			if _, ok := fields[key]; ok != want {
				t.Errorf("%q: %s present=%v want %v", mode, key, ok, want)
			}
		}
	}
}

// Cancel the MCP wait only after the command has started. It cannot finish
// until the client receives a handle and releases the barrier.
func TestMCPContractCancelRunningWorkflow(t *testing.T) {
	dir := t.TempDir()
	srv := New(&config.Config{CommandPolicy: config.CommandPolicy{
		AllowedCWDs: []string{dir}, MaxLines: 20, MaxOutputBytes: 1024,
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := filepath.Join(dir, "release")
	started := filepath.Join(dir, "started")
	var req basemcp.CallToolRequest
	req.Params.Name = "run"
	req.Params.Arguments = rpcParams{
		"repo_path": dir, "action": "workflow", "mcp_wait_seconds": 10,
		"steps": []rpcParams{{"id": "barrier", "tool": "command", "args": rpcParams{
			"command":         "touch started && while test ! -f release; do sleep 0.05; done",
			"timeout_seconds": 10, "mcp_wait_seconds": 10,
		}}},
	}
	type reply struct {
		result *basemcp.CallToolResult
		err    error
	}
	done := make(chan reply, 1)
	go func() {
		result, err := srv.ListTools()["run"].Handler(ctx, req)
		done <- reply{result, err}
	}()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case early := <-done:
			t.Fatalf("workflow stopped before barrier: %v %+v", early.err, early.result)
		case <-deadline:
			t.Fatal("workflow did not reach barrier")
		case <-tick.C:
		}
	}
	cancel()
	var id string
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		state := resultMap(t, got.result)
		id, _ = state["workflow_id"].(string)
		if id == "" || state["status"] != "running" {
			t.Fatalf("missing running handle: %v", state)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not release the MCP wait")
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := callRPC(t, srv, true, "tools/call", rpcParams{"name": "run", "arguments": rpcParams{
		"action": "workflow_status", "workflow_id": id, "wait_seconds": 5,
	}})
	var final struct {
		WorkflowID string `json:"workflow_id"`
		Status     string
	}
	if len(r.Result.Content) != 1 || json.Unmarshal([]byte(r.Result.Content[0].Text), &final) != nil || final.WorkflowID != id || final.Status != "ok" {
		t.Fatalf("detached execution did not survive cancelled wait: %+v", r)
	}
}
