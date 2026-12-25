package conversations

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
	"github.com/dbpprt/dieter/internal/platform/fsx"
	"github.com/dbpprt/dieter/internal/store/home"
)

const (
	// maxPresentations bounds a conversation's presentation history.
	maxPresentations = 100
	// maxPresentedBytes bounds the file copies kept for one conversation; the
	// newest versions stay.
	maxPresentedBytes = 64 << 20
	// presentedDir holds those copies inside the conversation's directory,
	// named by their revision.
	presentedDir = "presented"
)

// PresentContent records a presentation. content is the presented file, kept
// so this version stays readable after the file changes or its workspace is
// gone; nil keeps no copy.
func (s *Store) PresentContent(cardRef, turnID string, presentation model.ContentPresentation, content []byte) (model.ContentPresentation, error) {
	card, err := s.kanban.ResolveCard(cardRef)
	if err != nil {
		return model.ContentPresentation{}, err
	}
	directory := filepath.Join(s.Path(card.ID), presentedDir)
	var staged *fsx.Staged
	if content != nil {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return model.ContentPresentation{}, err
		}
		if staged, err = fsx.Stage(filepath.Join(directory, presentation.Revision), content, 0o600); err != nil {
			return model.ContentPresentation{}, err
		}
		defer staged.Discard()
	}
	presentation.ID = home.NewID("presentation_")
	messageID := presentation.MessageID
	presentation.MessageID, presentation.CreatedAt = "", ""

	// One lock for the copy, the event and the pruning: whoever learns of the
	// presentation finds its copy, and nobody prunes by an older history.
	release, err := s.home.BeginWriteFor("turn.present", home.ConversationChange)
	if err != nil {
		return model.ContentPresentation{}, err
	}
	defer release()
	// Removed meanwhile, it must not come back.
	if card, err = s.kanban.ResolveCard(card.ID); err != nil {
		return model.ContentPresentation{}, err
	}
	conversation, err := s.loadConversation(card.ID)
	if err != nil {
		return model.ContentPresentation{}, err
	}
	if staged != nil {
		if err := staged.Publish(); err != nil {
			return model.ContentPresentation{}, err
		}
	}
	if _, conversation, err = s.appendConversationEvent(card, conversation, "present-content", turnID, messageID, presentation); err != nil {
		return model.ContentPresentation{}, err
	}
	if staged != nil {
		prunePresented(directory, conversation.Presentations)
	}
	return *conversation.PresentedContent, nil
}

// PresentedFile returns the kept copy of a presented file. It only finds
// presentations of this conversation.
func (s *Store) PresentedFile(cardRef, presentationID string) (model.ContentPresentation, []byte, error) {
	conversation, err := s.Get(cardRef)
	if err != nil {
		return model.ContentPresentation{}, nil, err
	}
	for _, presentation := range conversation.Presentations {
		if presentation.ID != presentationID || presentation.Path == "" {
			continue
		}
		if presentation.Revision == "" {
			break
		}
		content, err := os.ReadFile(filepath.Join(s.Path(conversation.CardID), presentedDir, presentation.Revision))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return model.ContentPresentation{}, nil, err
		}
		return presentation, content, nil
	}
	return model.ContentPresentation{}, nil, fault.New(fault.NotFound, "this version is no longer kept")
}

// prunePresented removes the copies no presentation needs, and the oldest ones
// beyond maxPresentedBytes. What it cannot remove now, the next one does.
func prunePresented(directory string, presentations []model.ContentPresentation) {
	keep, total := map[string]bool{}, int64(0)
	for index := len(presentations) - 1; index >= 0; index-- {
		presentation := presentations[index]
		if presentation.Revision == "" || keep[presentation.Revision] {
			continue
		}
		if total += presentation.Size; total > maxPresentedBytes {
			break
		}
		keep[presentation.Revision] = true
	}
	entries, _ := os.ReadDir(directory)
	for _, entry := range entries {
		// Copies being staged by another process carry a temporary name.
		if len(entry.Name()) == len(fsx.Revision(nil)) && !keep[entry.Name()] {
			_ = os.Remove(filepath.Join(directory, entry.Name()))
		}
	}
}

func reducePresentation(conversation *model.Conversation, presentation model.ContentPresentation) {
	if presentation.MessageID == "" && len(conversation.Messages) > 0 {
		presentation.MessageID = conversation.Messages[len(conversation.Messages)-1].ID
	}
	presentation.Version = 1
	for index := len(conversation.Presentations) - 1; index >= 0; index-- {
		earlier := conversation.Presentations[index]
		if earlier.Path != presentation.Path || earlier.URL != presentation.URL {
			continue
		}
		presentation.Version = earlier.Version
		if earlier.Revision != presentation.Revision {
			presentation.Version++
		}
		break
	}
	conversation.PresentedContent = &presentation
	history := append(conversation.Presentations, presentation)
	if len(history) > maxPresentations {
		history = append([]model.ContentPresentation(nil), history[len(history)-maxPresentations:]...)
	}
	conversation.Presentations = history
}
