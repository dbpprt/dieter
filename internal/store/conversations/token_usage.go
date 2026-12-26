package conversations

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/store/home"
)

const maxUsageSummaries = 4096

type cardUsageCacheEntry struct {
	snapshot, events os.FileInfo
	usage            model.TokenUsage
}

// A cold directory must not decode every conversation to sum a few counters.
// This optional first checkpoint field is valid only for the exact journal end
// it describes. Older snapshots and any uncheckpointed suffix use normal replay.
type checkpointUsage struct {
	CardID   string            `json:"cardId"`
	Version  int               `json:"version"`
	Offset   int64             `json:"offset"`
	Boundary string            `json:"boundary"`
	Usage    *model.TokenUsage `json:"usage"`
}

func readCheckpointUsage(dir, id string, events os.FileInfo) (model.TokenUsage, bool) {
	if events == nil || events.Size() == 0 {
		return model.TokenUsage{}, false
	}
	file, err := os.Open(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		return model.TokenUsage{}, false
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 2048))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return model.TokenUsage{}, false
	}
	if key, err := decoder.Token(); err != nil || key != "checkpointUsage" {
		return model.TokenUsage{}, false
	}
	var summary checkpointUsage
	if decoder.Decode(&summary) != nil || summary.CardID != id || summary.Version != ProjectionVersion || summary.Offset != events.Size() || summary.Boundary == "" || summary.Usage == nil {
		return model.TokenUsage{}, false
	}
	boundary, err := conversationEventBoundary(filepath.Join(dir, "events.ndjson"), summary.Offset)
	return *summary.Usage, err == nil && boundary == summary.Boundary
}

// Cache only small summaries. Never hold usageMu across a transcript replay:
// appends to unrelated cards update their summaries under the central writer.
func (s *Store) TokenUsage(cardID string) *model.TokenUsage {
	if !home.ValidFileID(cardID) {
		return nil
	}
	dir := s.Path(cardID)
	var snapshot, events os.FileInfo
	for {
		var err error
		snapshot, events, err = conversationStatusFiles(dir)
		if err != nil {
			return &model.TokenUsage{Partial: true}
		}
		if snapshot == nil && events == nil {
			return nil
		}
		s.usageMu.Lock()
		entry, ok := s.usageCache[cardID]
		if ok && sameFileRevision(entry.snapshot, snapshot) && sameFileRevision(entry.events, events) {
			s.usageMu.Unlock()
			return &entry.usage
		}
		// One cold reader per card. Waiters re-stat both files because an
		// appender can publish a newer summary while the first reader replays.
		if done := s.usageReads[cardID]; done != nil {
			s.usageMu.Unlock()
			<-done
			continue
		}
		if s.usageReads == nil {
			s.usageReads = make(map[string]chan struct{})
		}
		done := make(chan struct{})
		s.usageReads[cardID] = done
		s.usageMu.Unlock()
		defer func() {
			s.usageMu.Lock()
			delete(s.usageReads, cardID)
			close(done)
			s.usageMu.Unlock()
		}()
		break
	}

	var usage model.TokenUsage
	var valid bool
	if snapshot != nil {
		usage, valid = readCheckpointUsage(dir, cardID, events)
	}
	if valid {
		if err := s.kanban.RequireLocalConversation(cardID); err != nil {
			return &model.TokenUsage{Partial: true}
		}
	} else {
		conversation, err := s.loadConversation(cardID)
		if err != nil {
			return &model.TokenUsage{Partial: true}
		}
		usage = conversationTokenUsage(conversation)
	}
	afterSnapshot, afterEvents, err := conversationStatusFiles(dir)
	if err == nil && sameFileRevision(snapshot, afterSnapshot) && sameFileRevision(events, afterEvents) {
		s.cacheTokenUsage(cardID, cardUsageCacheEntry{snapshot, events, usage})
	}
	return &usage
}

func (s *Store) cacheTokenUsage(id string, entry cardUsageCacheEntry) {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	if s.usageCache == nil {
		s.usageCache = make(map[string]cardUsageCacheEntry)
	}
	if _, ok := s.usageCache[id]; !ok && len(s.usageCache) >= maxUsageSummaries {
		for key := range s.usageCache {
			delete(s.usageCache, key)
			break
		}
	}
	s.usageCache[id] = entry
}

func conversationTokenUsage(conversation model.Conversation) model.TokenUsage {
	var result model.TokenUsage
	seen := map[string]bool{}
	for _, seed := range conversation.ForkSeed {
		seen[seed.ID] = true
	}
	for _, message := range conversation.Messages {
		if message.Role != "assistant" || seen[message.ID] {
			continue
		}
		if message.ID != "" {
			seen[message.ID] = true
		}
		var metadata struct {
			TotalUsage json.RawMessage `json:"totalUsage"`
			Usage      json.RawMessage `json:"usage"`
		}
		_ = json.Unmarshal(message.Metadata, &metadata)
		var usage struct {
			Input  *int64 `json:"inputTokens"`
			Output *int64 `json:"outputTokens"`
			Total  *int64 `json:"totalTokens"`
		}
		cumulative := len(metadata.TotalUsage) > 0 && string(metadata.TotalUsage) != "null"
		raw := metadata.TotalUsage
		if !cumulative {
			raw = metadata.Usage
		}
		if json.Unmarshal(raw, &usage) != nil {
			result.MissingMessages++
			result.Partial = true
			continue
		}
		valid := func(n *int64) bool { return n != nil && *n >= 0 }
		hasInput, hasOutput, hasTotal := valid(usage.Input), valid(usage.Output), valid(usage.Total)
		if !hasInput && !hasOutput && !hasTotal {
			result.MissingMessages++
			result.Partial = true
			continue
		}
		add := func(target *int64, value int64) {
			if value > math.MaxInt64-*target {
				*target = math.MaxInt64
				result.Partial = true
			} else {
				*target += value
			}
		}
		var total int64
		if hasInput {
			add(&result.InputTokens, *usage.Input)
			add(&total, *usage.Input)
		}
		if hasOutput {
			add(&result.OutputTokens, *usage.Output)
			add(&total, *usage.Output)
		}
		if hasTotal {
			total = *usage.Total
		}
		add(&result.TotalTokens, total)
		result.ReportedMessages++
		result.Partial = result.Partial || !cumulative || !hasInput || !hasOutput
	}
	return result
}

// MessageTokenUsage is the provider-reported usage of one assistant message,
// for the provider account's token ledger.
func (s *Store) MessageTokenUsage(cardID, messageID string) (model.TokenUsage, bool) {
	if messageID == "" {
		return model.TokenUsage{}, false
	}
	conversation, err := s.loadConversation(cardID)
	if err != nil {
		return model.TokenUsage{}, false
	}
	for _, message := range conversation.Messages {
		if message.ID == messageID && message.Role == "assistant" {
			usage := conversationTokenUsage(model.Conversation{Messages: []model.UIMessage{message}})
			return usage, usage.ReportedMessages > 0
		}
	}
	return model.TokenUsage{}, false
}
