package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

type ProblemKind string

const (
	ProblemAccount        ProblemKind = "account"
	ProblemInspect        ProblemKind = "inspect"
	ProblemRepositoryFile ProblemKind = "repositoryFile"
	ProblemExpired        ProblemKind = "expired"
	ProblemAction         ProblemKind = "action"
	ProblemUnknownOutcome ProblemKind = "unknownOutcome"
	ProblemDelivery       ProblemKind = "delivery"
)

type ProblemKey struct {
	Kind    ProblemKind
	Account string
	Item    Item
}

type Problem struct {
	Key            ProblemKey
	RepositoryName string
	Message        string
	Reported       bool
}

const deleteSettledProblems = "DELETE FROM problems WHERE cleared = 1 AND reported = 1"

func (s *Store) RecordProblem(problem Problem, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO problems (kind, account, repository_id, branch, repository, message, first_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, account, repository_id, branch)
		DO UPDATE SET repository = excluded.repository, message = excluded.message, cleared = 0`,
		string(problem.Key.Kind), problem.Key.Account, string(problem.Key.Item.Repository), problem.Key.Item.Branch,
		problem.RepositoryName, problem.Message, encodeTime(at))
	if err != nil {
		return fmt.Errorf("record problem: %w", err)
	}
	return nil
}

func (s *Store) Problems() (problems []Problem, err error) {
	rows, err := s.db.Query(`SELECT kind, account, repository_id, branch, repository, message, reported FROM problems
		ORDER BY repository, branch, kind, account`)
	if err != nil {
		return nil, fmt.Errorf("list problems: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var problem Problem
		var kind, repository string
		err := rows.Scan(&kind, &problem.Key.Account, &repository, &problem.Key.Item.Branch,
			&problem.RepositoryName, &problem.Message, &problem.Reported)
		if err != nil {
			return nil, fmt.Errorf("list problems: %w", err)
		}
		problem.Key.Kind = ProblemKind(kind)
		problem.Key.Item.Repository = forge.RepositoryID(repository)
		problems = append(problems, problem)
	}
	return problems, rows.Err()
}

func (s *Store) ClearProblem(key ProblemKey) error {
	return s.settleProblem("UPDATE problems SET cleared = 1 WHERE kind = ? AND account = ? AND repository_id = ? AND branch = ?", key)
}

func (s *Store) MarkProblemReported(key ProblemKey) error {
	return s.settleProblem("UPDATE problems SET reported = 1 WHERE kind = ? AND account = ? AND repository_id = ? AND branch = ?", key)
}

func (s *Store) settleProblem(update string, key ProblemKey) error {
	err := s.transaction(func(tx *sql.Tx) error {
		_, err := tx.Exec(update, string(key.Kind), key.Account, string(key.Item.Repository), key.Item.Branch)
		if err != nil {
			return err
		}
		_, err = tx.Exec(deleteSettledProblems)
		return err
	})
	if err != nil {
		return fmt.Errorf("update problem: %w", err)
	}
	return nil
}

func (s *Store) Schedule() (string, error) {
	var value string
	err := s.db.QueryRow("SELECT value FROM meta WHERE name = 'schedule'").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read schedule in force: %w", err)
	}
	return value, nil
}

func (s *Store) SetSchedule(value string) error {
	_, err := s.db.Exec(`INSERT INTO meta (name, value) VALUES ('schedule', ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, value)
	if err != nil {
		return fmt.Errorf("record schedule in force: %w", err)
	}
	return nil
}
