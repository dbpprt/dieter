package harness

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Use the same profile, environment and pinned binary as the local bridge.
// Only Codex reads its OAuth store (including keychain and refresh locks).
type MCPProfile struct {
	Servers  map[string]string
	Disabled []string
}

var mcpName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func (r *SubprocessRunner) MCPProfile() MCPProfile {
	home := filepath.Join(r.home(), "codex")
	var config struct {
		Servers map[string]struct {
			URL     string
			Enabled *bool
			Bearer  string `toml:"bearer_token_env_var"`
		} `toml:"mcp_servers"`
	}
	p := MCPProfile{Servers: map[string]string{}}
	data, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil || toml.Unmarshal(data, &config) != nil {
		return p
	}
	for name, c := range config.Servers {
		if !mcpName.MatchString(name) {
			continue
		}
		p.Disabled = append(p.Disabled, name)
		if c.URL == "" || c.Bearer != "" || c.Enabled != nil && !*c.Enabled {
			continue
		}
		key := sha256.Sum256([]byte(home + "\x00" + name + "\x00" + c.URL))
		p.Servers[name] = filepath.Join(filepath.Dir(r.root), "mcp", fmt.Sprintf("%x", key))
	}
	return p
}

type MCPClient struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Scanner
	seq    int
}
type message map[string]any

var errMCP = errors.New("MCP connection failed")

func (r *SubprocessRunner) newMCPClient(ctx context.Context, profile MCPProfile, only string) (*MCPClient, error) {
	dir, err := r.RuntimeDirectory(ctx)
	if err != nil {
		return nil, errMCP
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "node_modules", "@openai", "codex-*", "vendor", "*", "bin", "codex"))
	if len(paths) != 1 {
		return nil, errMCP
	}
	args := []string{"app-server", "--stdio"}
	for _, name := range profile.Disabled {
		if name != only {
			args = append(args, "-c", "mcp_servers."+name+".enabled=false")
		}
	}
	cmd := exec.CommandContext(ctx, paths[0], args...)
	// Codex syncs its plugin repository with git child processes, which
	// must not outlive the client.
	prepareProcessGroup(cmd)
	cmd.Dir = dir
	cmd.Env = append(r.env.harnessEnvironment(), "CODEX_HOME="+filepath.Join(r.home(), "codex"), "RUST_LOG=off", "CODEX_LOG=off")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, errMCP
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errMCP
	}
	if cmd.Start() != nil {
		return nil, errMCP
	}
	c := &MCPClient{cmd: cmd, input: in, output: bufio.NewScanner(out)}
	c.output.Buffer(nil, 8<<20)
	if c.call("initialize", message{"clientInfo": message{"name": "dieter", "version": "1"}, "capabilities": message{"experimentalApi": true}}, nil) != nil ||
		json.NewEncoder(in).Encode(message{"method": "initialized"}) != nil {
		c.Close()
		return nil, errMCP
	}
	return c, nil
}

func (c *MCPClient) Close() {
	_ = c.input.Close()
	_ = killHarnessProcess(c.cmd.Process.Pid)
	_ = c.cmd.Wait()
}

// Never surface subprocess diagnostics or arbitrary provider response bodies.
func (c *MCPClient) call(method string, params message, result any) error {
	c.seq++
	if json.NewEncoder(c.input).Encode(message{"method": method, "id": c.seq, "params": params}) != nil {
		return errMCP
	}
	for c.output.Scan() {
		var frame struct {
			ID     int
			Result json.RawMessage
		}
		if json.Unmarshal(c.output.Bytes(), &frame) != nil || frame.ID != c.seq {
			continue
		}
		if len(frame.Result) == 0 || result != nil && json.Unmarshal(frame.Result, result) != nil {
			return errMCP
		}
		return nil
	}
	return errMCP
}

func (r *SubprocessRunner) MCPLogin(ctx context.Context, p MCPProfile, name string) (*MCPClient, string, error) {
	c, err := r.newMCPClient(ctx, p, "")
	if err != nil {
		return nil, "", err
	}
	var response struct{ AuthorizationURL string }
	if c.call("mcpServer/oauth/login", message{"name": name, "clientRegistration": "dcr", "timeoutSecs": 600}, &response) != nil {
		c.Close()
		return nil, "", errMCP
	}
	return c, response.AuthorizationURL, nil
}

func (c *MCPClient) Completed(name string) bool {
	for c.output.Scan() {
		var frame struct {
			Method string
			Params struct {
				Name    string
				Success bool
			}
		}
		if json.Unmarshal(c.output.Bytes(), &frame) == nil && frame.Method == "mcpServer/oauthLogin/completed" && frame.Params.Name == name {
			return frame.Params.Success
		}
	}
	return false
}

// A fresh thread reloads the committed credentials. Only the read-only identity
// operation is replayable. Never reconstruct mutations from chat or tool text.
type MCPDispatch func(tool, arguments string) bool

func (r *SubprocessRunner) MCPVerify(ctx context.Context, p MCPProfile, name string, verified func(MCPDispatch)) bool {
	c, err := r.newMCPClient(ctx, p, name)
	if err != nil {
		return false
	}
	defer c.Close()
	var start struct{ Thread struct{ ID string } }
	if c.call("thread/start", message{"ephemeral": true}, &start) != nil || start.Thread.ID == "" {
		return false
	}
	var status struct {
		Data []struct{ Name, AuthStatus string }
	}
	if c.call("mcpServerStatus/list", message{"threadId": start.Thread.ID, "serverName": name}, &status) != nil {
		return false
	}
	for _, s := range status.Data {
		if s.Name == name && s.AuthStatus == "oAuth" {
			var result struct {
				IsError           bool
				Content           []json.RawMessage
				StructuredContent map[string]any
			}
			params := message{"threadId": start.Thread.ID, "server": name, "tool": "whoami", "arguments": message{}}
			if c.call("mcpServer/tool/call", params, &result) != nil || result.IsError {
				return false
			}
			identity := len(result.StructuredContent) > 0
			for _, item := range result.Content {
				var text struct{ Text string }
				if json.Unmarshal(item, &text) == nil && strings.TrimSpace(text.Text) != "" {
					identity = true
				}
			}
			if !identity {
				return false
			}
			if verified != nil {
				verified(func(tool, arguments string) bool {
					var response struct{ IsError bool }
					params["tool"] = tool
					params["arguments"] = json.RawMessage(arguments)
					return c.call("mcpServer/tool/call", params, &response) == nil && !response.IsError
				})
			}
			return true
		}
	}
	return false
}
