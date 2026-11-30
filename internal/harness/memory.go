package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// MemoryHandler answers one agent memory host call (memory_recall,
// memory_save, and memory_apply for dream conversations). The engine binds it
// to the conversation and its project: the model never chooses either.
type MemoryHandler func(context.Context, ProcessCall) (json.RawMessage, error)

// Memory host calls carry at most this much input and answer with at most
// this much output; recall across machines is bounded well below the
// timeout. A dream's memory_apply batch may hold up to 100 operations of up
// to 4,000 characters each (runtime/memory.mjs), so it gets its own bound.
const (
	maxMemoryInputBytes      = 32 << 10
	maxMemoryApplyInputBytes = 1 << 20
	maxMemoryResultBytes     = 24 << 10
	memoryCallTimeout        = 20 * time.Second
)

// validMemoryCall rejects a frame that breaks the worker protocol; that ends
// the turn. A well-formed call the daemon cannot run is answered as the
// tool's error instead (memoryCallProblem), so the agent can fix it.
func validMemoryCall(call *ProcessCall) error {
	if call == nil || call.ID == "" || len(call.ID) > 128 {
		return errors.New("invalid memory host call")
	}
	return nil
}

// memoryCallProblem is why a well-formed call cannot run, or "".
func memoryCallProblem(call ProcessCall) string {
	limit := maxMemoryInputBytes
	switch call.Operation {
	case "recall", "save":
	case "apply":
		limit = maxMemoryApplyInputBytes
	default:
		return fmt.Sprintf("unknown memory operation %q", call.Operation)
	}
	if len(call.Arguments) > limit {
		return fmt.Sprintf("the memory_%s input is %d bytes, more than the %d bytes allowed: shorten it and call again", call.Operation, len(call.Arguments), limit)
	}
	return ""
}

// replyMemory runs the handler and writes its memory-result line.
func replyMemory(ctx context.Context, writer io.Writer, handler MemoryHandler, call ProcessCall) {
	response := struct {
		Type   string          `json:"type"`
		ID     string          `json:"id"`
		Result json.RawMessage `json:"result,omitempty"`
		Error  string          `json:"error,omitempty"`
	}{Type: "memory-result", ID: call.ID}
	if problem := memoryCallProblem(call); problem != "" {
		response.Error = problem
	} else if handler == nil {
		response.Error = "agent memory is not available for this conversation"
	} else {
		bounded, cancel := context.WithTimeout(ctx, memoryCallTimeout)
		result, err := handler(bounded, call)
		cancel()
		switch {
		case err != nil:
			response.Error = err.Error()
		case len(result) > maxMemoryResultBytes || !json.Valid(result):
			response.Error = "invalid memory result"
		default:
			response.Result = result
		}
	}
	if ctx.Err() != nil {
		return
	}
	_ = json.NewEncoder(writer).Encode(response)
}
