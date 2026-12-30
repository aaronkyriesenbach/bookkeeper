package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNewerSchema = errors.New("state file has a newer schema than this version of bookkeeper")
	ErrOlderSchema = errors.New("state file needs a schema migration, which a dry run does not do")
	ErrLocked      = errors.New("state file is locked by another bookkeeper")
)

const (
	driverName = "sqlite"
	memoryName = ":memory:"
	lockSuffix = ".lock"
)

var migrations = []string{
	`CREATE TABLE items (
		repository_id TEXT NOT NULL,
		branch TEXT NOT NULL,
		first_seen TEXT NOT NULL,
		PRIMARY KEY (repository_id, branch)
	);
	CREATE TABLE countdowns (
		repository_id TEXT NOT NULL,
		branch TEXT NOT NULL,
		action TEXT NOT NULL,
		stale_after INTEGER NOT NULL,
		notice_durations TEXT NOT NULL,
		notice_final INTEGER NOT NULL,
		last_activity TEXT NOT NULL,
		due TEXT NOT NULL,
		expected_run TEXT NOT NULL,
		queued_announced INTEGER NOT NULL,
		PRIMARY KEY (repository_id, branch),
		FOREIGN KEY (repository_id, branch) REFERENCES items (repository_id, branch) ON DELETE CASCADE
	);
	CREATE TABLE deliveries (
		repository_id TEXT NOT NULL,
		branch TEXT NOT NULL,
		position INTEGER NOT NULL,
		notice_before INTEGER NOT NULL,
		notice_final INTEGER NOT NULL,
		delivered_at TEXT NOT NULL,
		PRIMARY KEY (repository_id, branch, position),
		FOREIGN KEY (repository_id, branch) REFERENCES countdowns (repository_id, branch) ON DELETE CASCADE
	);
	CREATE TABLE actions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account TEXT NOT NULL,
		repository_id TEXT NOT NULL,
		repository TEXT NOT NULL,
		branch TEXT NOT NULL,
		action TEXT NOT NULL,
		tip TEXT NOT NULL,
		started TEXT NOT NULL,
		finished TEXT NOT NULL DEFAULT '',
		result TEXT NOT NULL DEFAULT '',
		reported INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX actions_by_item ON actions (repository_id, branch);
	CREATE TABLE problems (
		kind TEXT NOT NULL,
		account TEXT NOT NULL,
		repository_id TEXT NOT NULL,
		branch TEXT NOT NULL,
		repository TEXT NOT NULL,
		message TEXT NOT NULL,
		first_seen TEXT NOT NULL,
		reported INTEGER NOT NULL DEFAULT 0,
		cleared INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (kind, account, repository_id, branch)
	);
	CREATE TABLE meta (
		name TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	PRAGMA user_version = 1;`,
}

type Store struct {
	db   *sql.DB
	lock *os.File
}

func Open(path string) (*Store, error) {
	lock, err := acquireLock(path + lockSuffix)
	if err != nil {
		return nil, err
	}
	name, err := dataSourceName(path, url.Values{"_pragma": {"foreign_keys(1)", "busy_timeout(5000)", "synchronous(FULL)"}})
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	opened, err := open(name)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	opened.lock = lock
	if err := opened.migrate(); err != nil {
		return nil, errors.Join(fmt.Errorf("state file %s: %w", path, err), opened.Close())
	}
	return opened, nil
}

func OpenReadOnly(path string) (*Store, error) {
	switch _, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return openEmpty()
	case err != nil:
		return nil, fmt.Errorf("state file: %w", err)
	}
	name, err := dataSourceName(path, url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(5000)"}})
	if err != nil {
		return nil, err
	}
	opened, err := open(name)
	if err != nil {
		return nil, err
	}
	version, err := opened.schemaVersion()
	switch {
	case err != nil:
	case version > len(migrations):
		err = ErrNewerSchema
	case version == 0:
		if err = opened.Close(); err == nil {
			return openEmpty()
		}
	case version < len(migrations):
		err = ErrOlderSchema
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("state file %s: %w", path, err), opened.Close())
	}
	return opened, nil
}

func (s *Store) Close() error {
	err := s.db.Close()
	if s.lock != nil {
		err = errors.Join(err, s.lock.Close())
	}
	return err
}

func openEmpty() (*Store, error) {
	opened, err := open(memoryName + "?_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if err := opened.migrate(); err != nil {
		return nil, errors.Join(err, opened.Close())
	}
	return opened, nil
}

func open(dataSource string) (*Store, error) {
	db, err := sql.Open(driverName, dataSource)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	db.SetMaxOpenConns(1)
	return &Store{db: db}, nil
}

func dataSourceName(path string, query url.Values) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("state file: %w", err)
	}
	return (&url.URL{Scheme: "file", Path: absolute, RawQuery: query.Encode()}).String(), nil
}

func acquireLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock state: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = ErrLocked
		}
		return nil, errors.Join(fmt.Errorf("lock state %s: %w", path, err), file.Close())
	}
	return file, nil
}

func (s *Store) schemaVersion() (int, error) {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

func (s *Store) migrate() error {
	version, err := s.schemaVersion()
	if err != nil {
		return err
	}
	if version > len(migrations) {
		return ErrNewerSchema
	}
	for index := version; index < len(migrations); index++ {
		err := s.transaction(func(tx *sql.Tx) error {
			_, err := tx.Exec(migrations[index])
			return err
		})
		if err != nil {
			return fmt.Errorf("migrate to schema %d: %w", index+1, err)
		}
	}
	return nil
}

func (s *Store) transaction(change func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := change(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

func encodeTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func decodeTime(text string) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, text)
}
