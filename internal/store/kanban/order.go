package kanban

import (
	"sort"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
	"github.com/dbpprt/dieter/internal/store/replica"
)

type cardRank struct{ lane, orderKey, id string }

func rankOf(c model.Card) cardRank { return cardRank{c.Lane, c.OrderKey, c.ID} }

func (a cardRank) less(b cardRank) bool {
	if a.lane != b.lane {
		return a.lane < b.lane
	}
	if a.orderKey != b.orderKey {
		return a.orderKey < b.orderKey
	}
	return a.id < b.id
}

func cardOrderLess(a, b model.Card) bool { return rankOf(a).less(rankOf(b)) }

func materializeCardPositions(cards []model.Card) {
	sort.SliceStable(cards, func(i, j int) bool { return cardOrderLess(cards[i], cards[j]) })
	for i := range cards {
		cards[i].Position = int64(i+1) * 1024
	}
}

// AppendToLane positions a board card at the end of its destination lane.
// Call under the central writer before saving a transition or accepted merge.
func (s *Store) AppendToLane(card *model.Card) error {
	board, err := s.ResolveBoard(card.ProjectID, card.BoardID)
	if err != nil {
		return err
	}
	if !ValidLane(board, card.Lane) {
		return fault.Invalidf("lane %q is not part of the %s workflow", card.Lane, board.Workflow)
	}
	card.Lane = canonicalLane(board, card.Lane)
	card.Position, card.OrderKey, err = s.appendPlacement(*card)
	return err
}

func (s *Store) orderKeyAt(card model.Card, position int64) (string, error) {
	peers, err := s.ListCards(CardFilter{Board: card.BoardID, Lane: card.Lane, Scope: card.Scope, Project: card.ProjectID})
	if err != nil {
		return "", err
	}
	left, right := "", ""
	for _, peer := range peers {
		if peer.ID == card.ID {
			continue
		}
		if peer.Position >= position {
			right = peer.OrderKey
			break
		}
		left = peer.OrderKey
	}
	return replica.OrderBetween(left, right)
}

// Visible neighbors are stable IDs. Hidden items between those neighbors retain
// their relative order. A missing side means the start/end of the complete lane.
func (s *Store) orderKeyBetweenItems(item model.Card, after, before string) (string, error) {
	anchor := func(id string) (string, error) {
		if id == "" {
			return "", nil
		}
		card, err := s.ResolveCard(id)
		if err != nil {
			return "", err
		}
		if card.ID == item.ID || card.ProjectID != item.ProjectID || card.BoardID != item.BoardID || card.Lane != item.Lane || card.Archived {
			return "", fault.New(fault.Invalid, "ordering anchor is no longer in the destination lane")
		}
		return card.OrderKey, nil
	}
	left, err := anchor(after)
	if err != nil {
		return "", err
	}
	right, err := anchor(before)
	if err != nil {
		return "", err
	}
	return replica.OrderBetween(left, right)
}
