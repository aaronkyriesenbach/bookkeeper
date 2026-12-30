package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

type ActionResult string

const (
	ResultDone     ActionResult = "done"
	ResultFailed   ActionResult = "failed"
	ResultTipMoved ActionResult = "tip moved"
	ResultNotDone  ActionResult = "not done"
	ResultUnknown  ActionResult = "unknown"
)

type Action struct {
	ID             int64
	Account        string
	Item           Item
	RepositoryName string
	Action         config.Action
	Tip            string
	Started        time.Time
}

const actionColumns = "id, account, repository_id, repository, branch, action, tip, started"

func (s *Store) StartAction(action Action) (int64, error) {
	inserted, err := s.db.Exec(`INSERT INTO actions (account, repository_id, repository, branch, action, tip, started)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, action.Account, string(action.Item.Repository), action.RepositoryName,
		action.Item.Branch, string(action.Action), action.Tip, encodeTime(action.Started))
	if err != nil {
		return 0, fmt.Errorf("record action before attempting it: %w", err)
	}
	return inserted.LastInsertId()
}

func (s *Store) FinishAction(action Action, result ActionResult, finished time.Time) error {
	err := s.transaction(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE actions SET result = ?, finished = ? WHERE id = ?",
			string(result), encodeTime(finished), action.ID)
		switch {
		case err != nil || result != ResultDone:
			return err
		case action.Action == config.ActionDelete:
			return forgetItem(tx, action.Item)
		}
		return deleteCountdown(tx, action.Item)
	})
	if err != nil {
		return fmt.Errorf("record action result: %w", err)
	}
	return nil
}

func (s *Store) UnfinishedActions() ([]Action, error) {
	return s.actions("SELECT " + actionColumns + " FROM actions WHERE result = '' ORDER BY id")
}

func (s *Store) UnreportedActions() ([]Action, error) {
	return s.actions("SELECT "+actionColumns+" FROM actions WHERE result = ? AND reported = 0 ORDER BY id", string(ResultDone))
}

func (s *Store) MarkActionReported(id int64) error {
	if _, err := s.db.Exec("UPDATE actions SET reported = 1 WHERE id = ?", id); err != nil {
		return fmt.Errorf("mark action reported: %w", err)
	}
	return nil
}

func (s *Store) LastActionResult(item Item) (ActionResult, bool, error) {
	var result string
	err := s.db.QueryRow("SELECT result FROM actions WHERE repository_id = ? AND branch = ? ORDER BY id DESC LIMIT 1",
		string(item.Repository), item.Branch).Scan(&result)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read last action: %w", err)
	}
	return ActionResult(result), true, nil
}

func (s *Store) actions(query string, arguments ...string) (actions []Action, err error) {
	var rows *sql.Rows
	if len(arguments) == 1 {
		rows, err = s.db.Query(query, arguments[0])
	} else {
		rows, err = s.db.Query(query)
	}
	if err != nil {
		return nil, fmt.Errorf("list actions: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var action Action
		var repository, kind, started string
		err := rows.Scan(&action.ID, &action.Account, &repository, &action.RepositoryName, &action.Item.Branch,
			&kind, &action.Tip, &started)
		if err != nil {
			return nil, fmt.Errorf("list actions: %w", err)
		}
		action.Item.Repository = forge.RepositoryID(repository)
		action.Action = config.Action(kind)
		if action.Started, err = decodeTime(started); err != nil {
			return nil, fmt.Errorf("list actions: %w", err)
		}
		actions = append(actions, action)
	}
	return actions, rows.Err()
}
