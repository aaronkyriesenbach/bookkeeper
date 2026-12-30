package store_test

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

var (
	epoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	item  = store.Item{Repository: "42", Branch: "feature/odd?#name"}
)

func openStore(t *testing.T, path string) *store.Store {
	t.Helper()
	opened, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return opened
}

func closeStore(t *testing.T, opened *store.Store) {
	t.Helper()
	if err := opened.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func sampleState() countdown.State {
	const day = config.Duration(24 * time.Hour)
	return countdown.State{
		Terms: countdown.Terms{
			Action:       config.ActionDelete,
			StaleAfter:   90 * day,
			Notices:      config.Notices{Durations: []config.Duration{30 * day, day}, Final: true},
			LastActivity: epoch,
		},
		Due:         epoch.Add(120 * 24 * time.Hour),
		ExpectedRun: epoch.Add(120 * 24 * time.Hour),
		Deliveries: []countdown.Delivery{
			{Entry: countdown.Entry{Before: 30 * day}, At: epoch.Add(90 * 24 * time.Hour)},
			{Entry: countdown.Entry{Final: true}, At: epoch.Add(119 * 24 * time.Hour)},
		},
		QueuedAnnounced: true,
	}
}

func TestCountdownSurvivesReopening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state ?#%.db")
	opened := openStore(t, path)
	if err := opened.RememberItem(item, epoch); err != nil {
		t.Fatal(err)
	}
	want := sampleState()
	if err := opened.SaveCountdown(item, want); err != nil {
		t.Fatal(err)
	}
	closeStore(t, opened)

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state file was not created at the given path: %v", err)
	}
	opened = openStore(t, path)
	defer closeStore(t, opened)
	got, found, err := opened.Countdown(item)
	if err != nil || !found {
		t.Fatalf("Countdown: found %v, err %v", found, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Countdown:\n got %+v\nwant %+v", got, want)
	}
	firstSeen, known, err := opened.FirstSeen(item)
	if err != nil || !known || !firstSeen.Equal(epoch) {
		t.Errorf("FirstSeen: %v %v %v", firstSeen, known, err)
	}
}

func TestFirstSeenIsNotOverwritten(t *testing.T) {
	opened := openStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer closeStore(t, opened)
	for _, at := range []time.Time{epoch, epoch.Add(time.Hour)} {
		if err := opened.RememberItem(item, at); err != nil {
			t.Fatal(err)
		}
	}
	firstSeen, _, err := opened.FirstSeen(item)
	if err != nil || !firstSeen.Equal(epoch) {
		t.Errorf("FirstSeen: %v %v", firstSeen, err)
	}
}

func TestForgetItemRemovesItsCountdownButKeepsTheAudit(t *testing.T) {
	opened := openStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer closeStore(t, opened)
	if err := opened.RememberItem(item, epoch); err != nil {
		t.Fatal(err)
	}
	if err := opened.SaveCountdown(item, sampleState()); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.StartAction(store.Action{Item: item, Action: config.ActionDelete, Tip: "abc", Started: epoch}); err != nil {
		t.Fatal(err)
	}
	if err := opened.ForgetItem(item); err != nil {
		t.Fatal(err)
	}
	if _, found, err := opened.Countdown(item); found || err != nil {
		t.Errorf("countdown still there: %v %v", found, err)
	}
	unfinished, err := opened.UnfinishedActions()
	if err != nil || len(unfinished) != 1 || unfinished[0].Tip != "abc" {
		t.Errorf("audit: %+v %v", unfinished, err)
	}
}

func TestOpenRefusesANewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	closeStore(t, openStore(t, path))
	setSchemaVersion(t, path)
	before := readFile(t, path)

	if _, err := store.Open(path); !errors.Is(err, store.ErrNewerSchema) {
		t.Errorf("Open: %v", err)
	}
	if _, err := store.OpenReadOnly(path); !errors.Is(err, store.ErrNewerSchema) {
		t.Errorf("OpenReadOnly: %v", err)
	}
	if string(readFile(t, path)) != string(before) {
		t.Error("a newer state file was changed")
	}
}

func setSchemaVersion(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func TestOpenTakesAnExclusiveLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	first := openStore(t, path)
	if _, err := store.Open(path); !errors.Is(err, store.ErrLocked) {
		t.Errorf("second Open: %v", err)
	}
	reader, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly while locked: %v", err)
	}
	closeStore(t, reader)
	closeStore(t, first)
	closeStore(t, openStore(t, path))
}

func TestOpenReadOnlyCannotWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	closeStore(t, openStore(t, path))
	before := readFile(t, path)

	reader, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.RememberItem(item, epoch); err == nil {
		t.Error("wrote through a read-only store")
	}
	closeStore(t, reader)
	if string(readFile(t, path)) != string(before) {
		t.Error("state file changed")
	}
}

func TestOpenReadOnlyCreatesNothing(t *testing.T) {
	directory := t.TempDir()
	reader, err := store.OpenReadOnly(filepath.Join(directory, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if items, err := reader.Items(); err != nil || len(items) != 0 {
		t.Errorf("Items: %v %v", items, err)
	}
	closeStore(t, reader)
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		t.Errorf("directory: %v %v", entries, err)
	}
}

func TestOpenReadOnlyTreatsAnEmptyFileAsNoState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, reader)
	if items, err := reader.Items(); err != nil || len(items) != 0 {
		t.Errorf("Items: %v %v", items, err)
	}
}

func TestOpenDoesNotCreateMissingDirectories(t *testing.T) {
	_, err := store.Open(filepath.Join(t.TempDir(), "unmounted", "state.db"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open: %v", err)
	}
}

func TestOpenRejectsAFileThatIsNotADatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, []byte("this is not a database, it is a note that is long enough"), 0o600); err != nil {
		t.Fatal(err)
	}
	if opened, err := store.Open(path); err == nil {
		closeStore(t, opened)
		t.Error("opened a text file")
	}
}

func TestProblemsStayUntilClearedAndReported(t *testing.T) {
	opened := openStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer closeStore(t, opened)
	problem := store.Problem{Key: store.ProblemKey{Kind: store.ProblemInspect, Item: store.Item{Repository: "1"}}, Message: "first"}
	record := func(message string) {
		t.Helper()
		problem.Message = message
		if err := opened.RecordProblem(problem, epoch); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(count int, reported bool) {
		t.Helper()
		problems, err := opened.Problems()
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) != count || count == 1 && problems[0].Reported != reported {
			t.Fatalf("problems: %+v, want %d reported %v", problems, count, reported)
		}
	}

	record("first")
	if err := opened.ClearProblem(problem.Key); err != nil {
		t.Fatal(err)
	}
	expect(1, false)
	if err := opened.MarkProblemReported(problem.Key); err != nil {
		t.Fatal(err)
	}
	expect(0, false)

	record("second")
	if err := opened.MarkProblemReported(problem.Key); err != nil {
		t.Fatal(err)
	}
	record("third")
	expect(1, true)
	if err := opened.ClearProblem(problem.Key); err != nil {
		t.Fatal(err)
	}
	expect(0, false)
	record("fourth")
	expect(1, false)
}
