package runner_test

import (
	"errors"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
)

func TestASuccessfulReadClearsTheReadProblemDespiteAnInvalidRepositoryFile(t *testing.T) {
	h := newHarness(t, daily)
	snapshot := repository("1", "alice/one")
	alice := h.fake("alice", snapshot)
	failing := func(call fake.Call) error {
		if call.Method == fake.MethodInspect {
			return errors.New("the read failed")
		}
		return nil
	}

	alice.Intercept = failing
	if got := containing(h.run(at(1)), "the read failed"); len(got) != 1 {
		t.Fatalf("first failure reported %d times", len(got))
	}

	alice.Intercept = nil
	snapshot.Files = []forge.RepositoryFile{{Name: forge.RepositoryFileName, Content: []byte("surprise: true")}}
	alice.SetSnapshot(snapshot)
	if got := containing(h.run(at(2)), "invalid repository file"); len(got) != 1 {
		t.Fatalf("invalid file reported %d times", len(got))
	}

	alice.Intercept = failing
	if got := containing(h.run(at(3)), "the read failed"); len(got) != 1 {
		t.Errorf("recurrence reported %d times", len(got))
	}
}
