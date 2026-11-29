package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/model"
	"google.golang.org/protobuf/proto"
)

// A long turn is one assistant message with hundreds of parts. Its activity
// keeps what clients read: the calls in flight, the last parts, trailing text
// for a result preview, and message IDs; never the finished history.
func TestActivityKeepsOnlyWhatClientsPreview(t *testing.T) {
	t.Parallel()
	var parts []model.UIMessagePart
	for index := range 300 {
		parts = append(parts,
			model.UIMessagePart{Type: "step-start"},
			model.UIMessagePart{Type: "reasoning", Text: strings.Repeat("thinking ", 40), State: "done"},
			model.UIMessagePart{Type: "dynamic-tool", ToolCallID: fmt.Sprintf("call_%d", index), ToolName: "Bash", State: "output-available",
				Input: json.RawMessage(`{"command":"ls"}`), Output: json.RawMessage(`"` + strings.Repeat("x", 2000) + `"`)},
		)
	}
	parts = append(parts,
		model.UIMessagePart{Type: "dynamic-tool", ToolCallID: "call_waiting", ToolName: "Edit", State: "approval-requested", Input: json.RawMessage(`{}`)},
		model.UIMessagePart{Type: "text", Text: "Earlier words.", State: "done"},
		model.UIMessagePart{Type: "data-peer-notice", Text: "A note", Data: json.RawMessage(`{"kind":"note"}`)},
		model.UIMessagePart{Type: "dynamic-tool", ToolCallID: "call_running", ToolName: "Read", State: "input-available", Input: json.RawMessage(`{"path":"a"}`)},
		model.UIMessagePart{Type: "step-start"},
		model.UIMessagePart{Type: "text", Text: "Closing words.", State: "streaming"},
	)
	conversation := model.Conversation{
		CardID: "c_long", Status: "running", LastSeq: 900, UpdatedAt: "2026-11-29T10:00:00Z",
		Messages: []model.UIMessage{
			{ID: "m_user", Role: "user", Parts: []model.UIMessagePart{{Type: "text", Text: "Work"}}},
			{ID: "m_reply", Role: "assistant", Parts: parts},
		},
		PendingTools: []model.PendingTool{
			{ID: "p_done", ToolCallID: "call_7", ToolName: "Bash", Input: json.RawMessage(`{"command":"ls"}`)},
			{ID: "p_running", ToolCallID: "call_running", ToolName: "Read", Input: json.RawMessage(`{"path":"a"}`)},
		},
		Subagents: []model.Subagent{{ID: "agent", Status: "running", Task: strings.Repeat("task ", 400), RecentOutput: []string{strings.Repeat("out ", 4000)}}},
	}
	full := protoConversation(conversation, &payloadPreviewCache{})
	activity := protoActivity(conversation, &payloadPreviewCache{})

	if size, before := proto.Size(activity), proto.Size(full); size > 8<<10 || size*20 > before {
		t.Fatalf("activity is %d bytes of a %d byte turn", size, before)
	}
	if len(activity.GetMessages()) != 2 || activity.GetMessages()[0].GetId() != "m_user" || activity.GetMessages()[1].GetId() != "m_reply" {
		t.Fatalf("activity lost messages: %v", activity.GetMessages())
	}
	var kept []string
	for _, part := range activity.GetMessages()[1].GetParts() {
		kept = append(kept, part.GetType()+":"+part.GetToolCallId()+part.GetText())
		if len(part.GetInputJson()) != 0 || len(part.GetOutputJson()) != 0 || len(part.GetDataJson()) != 0 {
			t.Fatalf("activity carries a payload: %v", part)
		}
	}
	want := []string{
		"dynamic-tool:call_waiting", "text:Earlier words.", "data-peer-notice:A note",
		"dynamic-tool:call_running", "step-start:", "text:Closing words.",
	}
	if strings.Join(kept, "|") != strings.Join(want, "|") {
		t.Fatalf("activity parts\n got %v\nwant %v", kept, want)
	}
	if tools := activity.GetPendingTools(); len(tools) != 1 || tools[0].GetId() != "p_running" {
		t.Fatalf("pending tools the transcript finished must go with their calls: %v", tools)
	}
	agent := activity.GetSubagents()[0]
	if len(agent.GetRecentOutput()) != 0 || len(agent.GetTask()) > activityBriefBytes || agent.GetStatus() != "running" {
		t.Fatalf("activity subagent is not a summary: %d output lines, %d byte task", len(agent.GetRecentOutput()), len(agent.GetTask()))
	}
}

// Trailing text is kept up to activityTextBytes, so a result preview (the end
// of the last reply's text) reads the same as from the full transcript.
func TestActivityKeepsTrailingTextForResultPreviews(t *testing.T) {
	t.Parallel()
	var parts []model.UIMessagePart
	for index := range 40 {
		parts = append(parts, model.UIMessagePart{Type: "text", Text: fmt.Sprintf("paragraph %02d %s", index, strings.Repeat("word ", 30)), State: "done"},
			model.UIMessagePart{Type: "dynamic-tool", ToolCallID: fmt.Sprintf("call_%d", index), State: "output-available"})
	}
	activity := protoActivity(model.Conversation{CardID: "c", Messages: []model.UIMessage{{ID: "m", Role: "assistant", Parts: parts}}}, &payloadPreviewCache{})
	var text int
	for _, part := range activity.GetMessages()[0].GetParts() {
		if part.GetType() == "text" {
			text += len(part.GetText())
		}
	}
	last := activity.GetMessages()[0].GetParts()
	if text < activityTextBytes || text > activityTextBytes+200 || !strings.HasPrefix(last[len(last)-2].GetText(), "paragraph 39") {
		t.Fatalf("activity keeps %d bytes of trailing text", text)
	}
}

// A compact delta sends a growing message from its first changed part and
// leaves out unchanged lists; the client's copy plus the delta is the current
// message. Neither snapshot is modified.
func TestCompactConversationDeltaSendsChangedPartsOnly(t *testing.T) {
	t.Parallel()
	message := func(parts int, lastState string) *dieterv1.UiMessage {
		value := &dieterv1.UiMessage{Id: "m_reply", Role: "assistant"}
		for index := range parts {
			state := "output-available"
			if index == parts-1 {
				state = lastState
			}
			value.Parts = append(value.Parts, &dieterv1.MessagePart{Type: "dynamic-tool", ToolCallId: fmt.Sprint(index), State: state, OutputPreview: strings.Repeat("o", 500)})
		}
		return value
	}
	agents := []*dieterv1.Subagent{{Id: "agent", Status: "running", RecentOutput: []string{strings.Repeat("r", 30_000)}}}
	snapshot := func(seq int64, reply *dieterv1.UiMessage, queue []*dieterv1.QueuedMessage) *dieterv1.ConversationSnapshot {
		return &dieterv1.ConversationSnapshot{Conversation: &dieterv1.Conversation{
			CardId: "c", Status: "running", LastSeq: seq, Subagents: agents, Queue: queue,
			Messages: []*dieterv1.UiMessage{{Id: "m_user", Role: "user", Parts: []*dieterv1.MessagePart{{Type: "text", Text: "Work"}}}, reply},
		}}
	}
	previous := snapshot(10, message(200, "input-available"), nil)
	current := snapshot(11, message(202, "input-available"), []*dieterv1.QueuedMessage{{Id: "q", Text: "next"}})
	current.Conversation.Messages[1].Parts[199].State = "output-available"
	before := proto.Clone(previous)
	after := proto.Clone(current)

	update := compactConversationDelta(previous, current)
	if !proto.Equal(previous, before) || !proto.Equal(current, after) {
		t.Fatal("a compact delta modified a snapshot")
	}
	full := conversationDelta(previous, current)
	if size := proto.Size(update); size*20 > proto.Size(full) {
		t.Fatalf("compact delta is %d of %d bytes", size, proto.Size(full))
	}
	kept := update.GetKept()
	if kept == nil || !kept.GetSubagents() || kept.GetQueue() || len(update.GetSubagents()) != 0 || len(update.GetQueue()) != 1 {
		t.Fatalf("kept lists: %v subagents=%d queue=%d", kept, len(update.GetSubagents()), len(update.GetQueue()))
	}
	if kept.GetBaseSeq() != 10 || kept.GetBaseUpdatedAt() != previous.GetConversation().GetUpdatedAt() {
		t.Fatalf("a compact delta must name the frame it is relative to: %v", kept)
	}
	if len(update.GetChangedMessages()) != 1 {
		t.Fatalf("changed messages: %v", update.GetChangedMessages())
	}
	changed := update.GetChangedMessages()[0]
	if changed.GetPartsOffset() != 199 || len(changed.GetParts()) != 3 {
		t.Fatalf("delta starts at part %d with %d parts", changed.GetPartsOffset(), len(changed.GetParts()))
	}
	merged := proto.Clone(previous.GetConversation().GetMessages()[1]).(*dieterv1.UiMessage)
	merged.Parts = append(merged.Parts[:changed.GetPartsOffset()], changed.GetParts()...)
	if !proto.Equal(merged, current.GetConversation().GetMessages()[1]) {
		t.Fatal("the client's message plus the delta is not the current message")
	}
	if resumed := compactConversationDelta(current, current); len(resumed.GetChangedMessages()) != 0 || !resumed.GetKept().GetSubagents() || !resumed.GetKept().GetQueue() {
		t.Fatalf("an unchanged frame resent data: %v", resumed)
	}
}

// A rescan rebuilds every owned card. One whose content did not change keeps
// its sequence, and the index holds the new value so later refreshes skip it
// without encoding it again.
func TestLocalIndexHoldsEqualValuesWithoutAdvancing(t *testing.T) {
	t.Parallel()
	index := &localChanges{entries: map[string]*localEntry{}, advanced: make(chan struct{})}
	first := &dieterv1.Card{Id: "c", Summary: "Doing it"}
	if err := index.apply(map[string]proto.Message{"card/c": first}); err != nil {
		t.Fatal(err)
	}
	sequence := index.sequence
	rescanned := proto.Clone(first).(*dieterv1.Card)
	if err := index.apply(map[string]proto.Message{"card/c": rescanned}); err != nil {
		t.Fatal(err)
	}
	if index.sequence != sequence || index.entries["card/c"].value() != proto.Message(rescanned) {
		t.Fatalf("an equal value advanced the index (%d → %d) or was not held", sequence, index.sequence)
	}
	changed := &dieterv1.Card{Id: "c", Summary: "Done"}
	if err := index.apply(map[string]proto.Message{"card/c": changed}); err != nil {
		t.Fatal(err)
	}
	if index.sequence != sequence+1 {
		t.Fatalf("a changed value did not advance the index: %d", index.sequence)
	}
}
