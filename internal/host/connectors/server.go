// Package connectors serves the daemon side of MCP connectors: AI apps that
// the account connected through the gateway call one tool, `dieter`, which
// runs this machine's dieter CLI as the operator. The CLI's own help is the
// documentation, so the tool follows every release without changes here.
package connectors

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dbpprt/dieter/internal/platform/buildinfo"
	"github.com/dbpprt/dieter/internal/security/connectorgrant"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxRequestBytes = 2 << 20

// Instructions tell the model what Dieter is and how to use the tool.
const Instructions = `Dieter runs coding agents (Claude Code, Codex and others) on the user's own machines and organizes their work as cards on boards, with projects, conversations, terminals, schedules and a shared memory.

This server exposes the user's dieter command-line interface as one tool, "dieter". It runs exactly what the user could type in a terminal on one of their online machines, as the user. Start with ["--help"], then ["<command>", "--help"]: help works at every level and is the reference for every command and flag. For "what needs me?" or "what is running?", call ["inbox"]: it covers every project and machine in one read. Read a reply it lists with ["inbox", "show", ID]. Both change nothing. Prefer reading state (list, show, context) before changing it, and tell the user what you changed.`

const toolDescription = `Run the dieter CLI on one of the user's machines and return its output. "args" are the arguments after "dieter", for example ["card", "list"] or ["card", "create", "--help"]. Use ["--help"] and ["<command>", "--help"] to discover commands; help works at every level. Commands that read input use "stdin". There is no terminal: interactive prompts fail, so pass flags instead. A call stops after timeout_seconds (default 50, at most 120) and returns the output so far. The first output line names the machine that ran the command.`

// Input is the tool's argument object.
type Input struct {
	Args           []string `json:"args"`
	Stdin          string   `json:"stdin,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// inputSchema describes Input with one type per property, which every
// model provider's tool dialect accepts.
var inputSchema = &jsonschema.Schema{
	Type: "object",
	Properties: map[string]*jsonschema.Schema{
		"args": {
			Type: "array", Items: &jsonschema.Schema{Type: "string"},
			Description: `arguments after dieter, for example ["card", "list"]; ["--help"] lists every command`,
		},
		"stdin":           {Type: "string", Description: "text written to the command's standard input"},
		"timeout_seconds": {Type: "integer", Minimum: ptr(1.0), Maximum: ptr(MaxTimeout.Seconds()), Description: "stop the command after this many seconds (default 50, at most 120)"},
	},
	Required:             []string{"args"},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
}

// Server is the connector MCP server of one daemon.
type Server struct {
	Executor Executor
	Audit    *Audit
	// Machine returns this machine's display name for the output header.
	Machine func() string
	// Verify checks the grant the gateway forwarded with a call.
	Verify func(statement, signature []byte) (connectorgrant.Statement, error)
	Log    *slog.Logger

	once    sync.Once
	server  *mcp.Server
	handler http.Handler
}

// Handler serves stateless Streamable HTTP. Each request must carry a grant
// that an active trusted machine of the account signed. The MCP server is
// built on the first call, which reads the CLI's root help.
func (s *Server) Handler() http.Handler {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := s.grant(r.Header); err != nil {
			s.Log.Warn("connector call refused", "error", err)
			w.Header().Set(connectorgrant.RefusedHeader, "grant")
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		s.once.Do(s.build)
		s.handler.ServeHTTP(w, r)
	})
}

func (s *Server) build() {
	s.server = mcp.NewServer(&mcp.Implementation{Name: "dieter", Title: "Dieter", Version: buildinfo.ReleaseVersion}, &mcp.ServerOptions{Instructions: Instructions})
	mcp.AddTool(s.server, &mcp.Tool{
		Name: "dieter", Title: "Dieter CLI", Description: s.description(), InputSchema: inputSchema,
		Annotations: &mcp.ToolAnnotations{Title: "Dieter CLI", OpenWorldHint: ptr(true)},
	}, s.call)
	s.handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.server }, &mcp.StreamableHTTPOptions{
		Stateless: true, DisableLocalhostProtection: true, MaxRequestBodyBytes: maxRequestBytes, PropagateRequestCancellation: true,
	})
}

// description appends the CLI's root help, so the model sees the current
// commands without a first round trip.
func (s *Server) description() string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result := s.Executor.Run(ctx, Call{Args: []string{"--help"}, Timeout: 10 * time.Second})
	help := strings.TrimSpace(result.Stdout)
	if result.ExitCode != 0 || help == "" {
		return toolDescription
	}
	return toolDescription + "\n\n`dieter --help`:\n" + help
}

func (s *Server) grant(header http.Header) (connectorgrant.Statement, error) {
	statement, err := connectorgrant.DecodeHeader(header.Get(connectorgrant.StatementHeader))
	if err != nil {
		return connectorgrant.Statement{}, fmt.Errorf("connector grant is missing: %w", err)
	}
	signature, err := connectorgrant.DecodeHeader(header.Get(connectorgrant.SignatureHeader))
	if err != nil {
		return connectorgrant.Statement{}, fmt.Errorf("connector grant signature is missing: %w", err)
	}
	return s.Verify(statement, signature)
}

func (s *Server) call(ctx context.Context, request *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
	var header http.Header
	if request.Extra != nil {
		header = request.Extra.Header
	}
	grant, err := s.grant(header)
	if err != nil {
		return nil, nil, err
	}
	call := Call{Args: input.Args, Stdin: input.Stdin, Timeout: time.Duration(input.TimeoutSeconds) * time.Second}
	if input.TimeoutSeconds > int(MaxTimeout.Seconds()) {
		call.Timeout = MaxTimeout
	}
	if err := call.Validate(); err != nil {
		return errorResult(err.Error()), nil, nil
	}
	result := s.Executor.Run(ctx, call)
	if s.Audit != nil {
		entry := Entry{
			At: time.Now().UTC(), ConnectorID: grant.Grant, ClientHost: clientHost(grant.Client), Args: input.Args,
			ExitCode: result.ExitCode, DurationMillis: result.Duration.Milliseconds(), OutputBytes: result.OutputBytes, TimedOut: result.TimedOut,
		}
		if err := s.Audit.Append(entry); err != nil {
			s.Log.Warn("connector audit write failed", "error", err)
		}
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: s.format(result, call)}},
		IsError: result.ExitCode != 0 || result.TimedOut,
	}, nil, nil
}

func (s *Server) format(result Result, call Call) string {
	var text strings.Builder
	machine := "this machine"
	if s.Machine != nil && s.Machine() != "" {
		machine = s.Machine()
	}
	fmt.Fprintf(&text, "[ran on %s]\n", machine)
	text.WriteString(result.Stdout)
	if result.Stderr != "" {
		if result.Stdout != "" && !strings.HasSuffix(result.Stdout, "\n") {
			text.WriteString("\n")
		}
		text.WriteString(result.Stderr)
	}
	if result.Truncated {
		fmt.Fprintf(&text, "\n[output truncated: %d of %d bytes shown]", maxOutputBytes, result.OutputBytes)
	}
	switch {
	case result.TimedOut:
		timeout := call.Timeout
		if timeout == 0 {
			timeout = DefaultTimeout
		}
		fmt.Fprintf(&text, "\n[stopped after %d s]", int(timeout.Seconds()))
	case result.ExitCode != 0:
		fmt.Fprintf(&text, "\n[exit status %d]", result.ExitCode)
	}
	return text.String()
}

func errorResult(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: message}}, IsError: true}
}

func clientHost(clientID string) string {
	parsed, err := url.Parse(clientID)
	if err != nil {
		return ""
	}
	return parsed.Host
}

func ptr[T any](value T) *T { return &value }
