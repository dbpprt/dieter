package kanban

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/replication/crdt"
	"github.com/dbpprt/dieter/internal/store/home"
	"github.com/dbpprt/dieter/internal/store/replica"
)

// placementCard checks the same readiness dependencies as SharedCard without
// projecting labels, summary frontiers or owner-only data. The caller has
// already checked that the archive register is present.
func placementCard(data replica.PeerData, id string, placement json.RawMessage) (model.Card, bool, error) {
	var card model.Card
	identity, ok := crdt.Selected(data.Record(crdt.Key("item", id+".identity")))
	if !ok || len(placement) == 0 {
		return card, false, data.Err()
	}
	if _, ok := crdt.Selected(data.Record(crdt.Key("item", id+".title"))); !ok {
		return card, false, data.Err()
	}
	if err := json.Unmarshal(identity, &card); err != nil {
		return card, false, err
	}
	if err := json.Unmarshal(placement, &card); err != nil {
		return card, false, err
	}
	card.ProjectID = CanonicalProjectID(data, card.ProjectID)
	return card, cardDependenciesReady(data, card), data.Err()
}

// appendPlacement runs under the caller's central writer. A single pinned,
// paged pass computes both the new position and the open-ended order interval.
// Explicit positions still use the full directory's materialized ranks.
func (s *Store) appendPlacement(item model.Card) (int64, string, error) {
	started := time.Now()
	defer func() { s.home.WriterPhases().Directory += time.Since(started) }()
	_, data, err := s.replica.Snapshot()
	if err != nil {
		return 0, "", err
	}
	defer data.Close()
	projectID := CanonicalProjectID(data, item.ProjectID)
	var count int64
	var last string
	err = data.EachMatching("item/", ".placement", func(r crdt.Record) error {
		s.home.WriterPhases().Scanned++
		id, _ := crdt.SplitField(r.ID)
		raw, ok := crdt.Selected(r)
		if !ok || id == item.ID {
			return nil
		}
		var dest struct{ BoardID, Lane string }
		if err := json.Unmarshal(raw, &dest); err != nil {
			return err
		}
		if dest.BoardID != item.BoardID || dest.Lane != item.Lane {
			return nil
		}
		archive := replica.SelectedField(data.Record(crdt.Key("item", id+".archived")), "archived")
		if len(archive) == 0 || bytes.Equal(archive, []byte("true")) {
			return data.Err()
		}
		peer, ready, err := placementCard(data, id, raw)
		if err != nil {
			return err
		}
		if ready && peer.Scope == item.Scope && peer.ProjectID == projectID {
			count++
			s.home.WriterPhases().Matched++
			last = max(last, peer.OrderKey)
		}
		return nil
	})
	if err != nil {
		return 0, "", err
	}
	order, err := replica.OrderBetween(last, "")
	return (count + 1) * 1024, order, err
}

type directoryMode int

const (
	liveDirectory directoryMode = iota
	fullDirectory
	// Global state hides archives but historically ranks active cards among
	// all items. Keep only a lightweight sort key for each ready archived item.
	globalDirectory
)

type cardDirectory struct {
	items   []model.Card
	paths   map[string]string
	scanned int
}

// Cold usage accounting may replay a transcript. Only hydrate returned
// cards, after the directory read transaction has been released.
func (s *Store) addDirectoryDetails(ctx context.Context, d cardDirectory, items []model.Card) error {
	for i := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, ok := d.paths[items[i].ID]; ok {
			s.addOwnerDetails(&items[i])
		}
	}
	return nil
}

func (s *Store) directory(ctx context.Context, mode directoryMode) (cardDirectory, error) {
	paths := map[string]string{}
	dirs := []string{s.home.CardDir()}
	if mode != liveDirectory {
		dirs = append(dirs, s.home.ArchivedCardDir())
	}
	for _, dir := range dirs {
		files, err := home.ListMarkdown(dir)
		if err != nil {
			return cardDirectory{}, err
		}
		for _, path := range files {
			id := strings.TrimSuffix(filepath.Base(path), ".md")
			if _, ok := paths[id]; !ok {
				paths[id] = path
			}
		}
	}
	d := cardDirectory{paths: paths}
	var hidden []cardRank
	if err := s.directorySnapshot(ctx, mode, &d, &hidden); err != nil {
		return cardDirectory{}, err
	}
	materializeCardPositions(d.items)
	// Preserve the global rank without retaining a model.Card for every
	// archived item. Sort only after closing the read transaction.
	if len(hidden) != 0 {
		sort.Slice(hidden, func(i, j int) bool { return hidden[i].less(hidden[j]) })
		offset := 0
		for i := range d.items {
			key := rankOf(d.items[i])
			for offset < len(hidden) && hidden[offset].less(key) {
				offset++
			}
			d.items[i].Position += int64(offset) * 1024
		}
	}
	return d, nil
}

func (s *Store) cardDirectory(includeArchived bool) (cardDirectory, error) {
	mode := liveDirectory
	if includeArchived {
		mode = fullDirectory
	}
	return s.directory(context.Background(), mode)
}

func (s *Store) directorySnapshot(ctx context.Context, mode directoryMode, d *cardDirectory, hidden *[]cardRank) error {
	_, data, err := s.replica.Snapshot()
	if err != nil {
		return err
	}
	defer data.Close()
	d.items = []model.Card{}
	var archived map[string]*archivePlacement
	if mode == globalDirectory {
		archived = make(map[string]*archivePlacement)
	}
	// An item without an archive register is incomplete. Start with that
	// register so an archived replica never requires a full card projection.
	err = data.EachMatching("item/", ".archived", func(r crdt.Record) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		d.scanned++
		archive := replica.SelectedField(r, "archived")
		if len(archive) == 0 {
			return nil
		}
		id, _ := crdt.SplitField(r.ID)
		if bytes.Equal(archive, []byte("true")) && mode != fullDirectory {
			if mode == globalDirectory {
				archived[id] = &archivePlacement{}
			}
			return nil
		}
		var local model.Card
		if path, ok := d.paths[id]; ok {
			var readErr error
			local, readErr = readCardFile(path)
			if errors.Is(readErr, home.ErrNotFound) {
				delete(d.paths, id)
			} else if readErr != nil {
				return readErr
			}
		}
		card, ready, err := SharedCard(data, id, local)
		if err != nil {
			return err
		}
		if ready {
			d.items = append(d.items, card)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(archived) != 0 {
		*hidden, err = archiveRanks(ctx, data, archived)
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Reading three registers per archived item as individual SQL queries can
// monopolize the writer on a cold global view. Scan each register in bounded
// pages on the same snapshot. Keep only the fields needed to sort ready items.
// Join by ID because dotted IDs can interleave fields in lexical key order.
type archivePlacement struct {
	board, lane, order     string
	hasPlacement, hasTitle bool
}

func archiveRanks(ctx context.Context, data replica.PeerData, archived map[string]*archivePlacement) ([]cardRank, error) {
	ranks := make([]cardRank, 0, len(archived))
	for _, field := range []string{"title", "placement", "identity"} {
		err := data.EachMatching("item/", "."+field, func(r crdt.Record) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			id, _ := crdt.SplitField(r.ID)
			entry := archived[id]
			if entry == nil {
				return nil
			}
			value, ok := crdt.Selected(r)
			if !ok {
				return nil
			}
			switch field {
			case "title":
				entry.hasTitle = true
			case "placement":
				var placement struct{ BoardID, Lane, OrderKey string }
				if err := json.Unmarshal(value, &placement); err != nil {
					return err
				}
				entry.board, entry.lane, entry.order = placement.BoardID, placement.Lane, placement.OrderKey
				entry.hasPlacement = true
			case "identity":
				if !entry.hasPlacement || !entry.hasTitle {
					return nil
				}
				var card model.Card
				if err := json.Unmarshal(value, &card); err != nil {
					return err
				}
				card.ProjectID = CanonicalProjectID(data, card.ProjectID)
				card.BoardID = entry.board
				if cardDependenciesReady(data, card) {
					ranks = append(ranks, cardRank{entry.lane, entry.order, id})
				}
			}
			return data.Err()
		})
		if err != nil {
			return nil, err
		}
	}
	return ranks, nil
}
