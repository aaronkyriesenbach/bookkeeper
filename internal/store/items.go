package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

type Item struct {
	Repository forge.RepositoryID
	Branch     string
}

func (s *Store) FirstSeen(item Item) (time.Time, bool, error) {
	var text string
	err := s.db.QueryRow("SELECT first_seen FROM items WHERE repository_id = ? AND branch = ?",
		string(item.Repository), item.Branch).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read first seen: %w", err)
	}
	at, err := decodeTime(text)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read first seen: %w", err)
	}
	return at, true, nil
}

func (s *Store) RememberItem(item Item, firstSeen time.Time) error {
	_, err := s.db.Exec("INSERT INTO items (repository_id, branch, first_seen) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
		string(item.Repository), item.Branch, encodeTime(firstSeen))
	if err != nil {
		return fmt.Errorf("remember item: %w", err)
	}
	return nil
}

func (s *Store) Items() (items []Item, err error) {
	rows, err := s.db.Query("SELECT repository_id, branch FROM items ORDER BY repository_id, branch")
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var repository, branch string
		if err := rows.Scan(&repository, &branch); err != nil {
			return nil, fmt.Errorf("list items: %w", err)
		}
		items = append(items, Item{Repository: forge.RepositoryID(repository), Branch: branch})
	}
	return items, rows.Err()
}

func (s *Store) ForgetItem(item Item) error {
	err := s.transaction(func(tx *sql.Tx) error { return forgetItem(tx, item) })
	if err != nil {
		return fmt.Errorf("forget item: %w", err)
	}
	return nil
}

func forgetItem(tx *sql.Tx, item Item) error {
	_, err := tx.Exec("DELETE FROM items WHERE repository_id = ? AND branch = ?", string(item.Repository), item.Branch)
	return err
}

func (s *Store) Countdown(item Item) (countdown.State, bool, error) {
	state, found, err := s.readCountdown(item)
	if err != nil {
		return countdown.State{}, false, fmt.Errorf("read countdown: %w", err)
	}
	return state, found, nil
}

func (s *Store) readCountdown(item Item) (state countdown.State, found bool, err error) {
	var action, durations, lastActivity, due, expectedRun string
	var staleAfter int64
	var final, queued bool
	err = s.db.QueryRow(`SELECT action, stale_after, notice_durations, notice_final, last_activity, due, expected_run,
		queued_announced FROM countdowns WHERE repository_id = ? AND branch = ?`, string(item.Repository), item.Branch).
		Scan(&action, &staleAfter, &durations, &final, &lastActivity, &due, &expectedRun, &queued)
	if errors.Is(err, sql.ErrNoRows) {
		return countdown.State{}, false, nil
	}
	if err != nil {
		return countdown.State{}, false, err
	}
	state.Terms.Action = config.Action(action)
	state.Terms.StaleAfter = config.Duration(staleAfter)
	state.Terms.Notices.Final = final
	state.QueuedAnnounced = queued
	if state.Terms.Notices.Durations, err = decodeDurations(durations); err != nil {
		return countdown.State{}, false, err
	}
	if state.Terms.LastActivity, err = decodeTime(lastActivity); err != nil {
		return countdown.State{}, false, err
	}
	if state.Due, err = decodeTime(due); err != nil {
		return countdown.State{}, false, err
	}
	if state.ExpectedRun, err = decodeTime(expectedRun); err != nil {
		return countdown.State{}, false, err
	}
	if state.Deliveries, err = s.readDeliveries(item); err != nil {
		return countdown.State{}, false, err
	}
	return state, true, nil
}

func (s *Store) readDeliveries(item Item) (deliveries []countdown.Delivery, err error) {
	rows, err := s.db.Query(`SELECT notice_before, notice_final, delivered_at FROM deliveries
		WHERE repository_id = ? AND branch = ? ORDER BY position`, string(item.Repository), item.Branch)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var before int64
		var final bool
		var deliveredAt string
		if err := rows.Scan(&before, &final, &deliveredAt); err != nil {
			return nil, err
		}
		at, err := decodeTime(deliveredAt)
		if err != nil {
			return nil, err
		}
		entry := countdown.Entry{Before: config.Duration(before), Final: final}
		deliveries = append(deliveries, countdown.Delivery{Entry: entry, At: at})
	}
	return deliveries, rows.Err()
}

func (s *Store) SaveCountdown(item Item, state countdown.State) error {
	err := s.transaction(func(tx *sql.Tx) error {
		if err := deleteCountdown(tx, item); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO countdowns (repository_id, branch, action, stale_after, notice_durations,
			notice_final, last_activity, due, expected_run, queued_announced) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			string(item.Repository), item.Branch, string(state.Terms.Action), int64(state.Terms.StaleAfter),
			encodeDurations(state.Terms.Notices.Durations), state.Terms.Notices.Final,
			encodeTime(state.Terms.LastActivity), encodeTime(state.Due), encodeTime(state.ExpectedRun),
			state.QueuedAnnounced)
		if err != nil {
			return err
		}
		for position, delivery := range state.Deliveries {
			_, err := tx.Exec(`INSERT INTO deliveries (repository_id, branch, position, notice_before, notice_final,
				delivered_at) VALUES (?, ?, ?, ?, ?, ?)`, string(item.Repository), item.Branch, position,
				int64(delivery.Entry.Before), delivery.Entry.Final, encodeTime(delivery.At))
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save countdown: %w", err)
	}
	return nil
}

func (s *Store) DeleteCountdown(item Item) error {
	err := s.transaction(func(tx *sql.Tx) error { return deleteCountdown(tx, item) })
	if err != nil {
		return fmt.Errorf("delete countdown: %w", err)
	}
	return nil
}

func deleteCountdown(tx *sql.Tx, item Item) error {
	_, err := tx.Exec("DELETE FROM countdowns WHERE repository_id = ? AND branch = ?", string(item.Repository), item.Branch)
	return err
}

func encodeDurations(durations []config.Duration) string {
	texts := make([]string, len(durations))
	for index, duration := range durations {
		texts[index] = strconv.FormatInt(int64(duration), 10)
	}
	return strings.Join(texts, ",")
}

func decodeDurations(text string) ([]config.Duration, error) {
	if text == "" {
		return nil, nil
	}
	var durations []config.Duration
	for part := range strings.SplitSeq(text, ",") {
		value, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, err
		}
		durations = append(durations, config.Duration(value))
	}
	return durations, nil
}
