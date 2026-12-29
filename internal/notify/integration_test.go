package notify_test

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/notify"
)

func integrationDigest() (notify.Digest, []notify.ID) {
	due := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	digest := notify.Digest{
		Notices: []notify.Notice{
			{ID: "exact", Item: notify.Item{Repository: "owner/repo", Branch: "feature/ünïcode-<b>&*_x_*"}, Action: config.ActionDelete, Due: notify.Due{Kind: notify.DueExact, At: due}},
			staleBranch("only", "owner/repo", "kept"),
		},
		Completed: []notify.CompletedAction{{ID: "gone", Item: notify.Item{Repository: "owner/other", Branch: "gone"}, Action: config.ActionDelete, Tip: "0123456789abcdef0123456789abcdef01234567"}},
		Problems:  []notify.Problem{{ID: "problem", Message: "integration \"quoted\" problem"}},
	}
	return digest, []notify.ID{"problem", "gone", "exact", "only"}
}

func TestAppriseIntegration(t *testing.T) {
	server := os.Getenv("BOOKKEEPER_APPRISE_URL")
	if server == "" {
		t.Skip("BOOKKEEPER_APPRISE_URL is not set")
	}
	saved := config.Apprise{URL: server, Key: "bookkeeper", Tag: "info", MaxBodyLength: 8000}
	send := func(t *testing.T, settings config.Apprise, digest notify.Digest) ([]notify.ID, error) {
		t.Helper()
		return newClient(t, settings).Send(context.Background(), digest)
	}

	t.Run("delivers to a saved configuration", func(t *testing.T) {
		digest, ids := integrationDigest()

		delivered, err := send(t, saved, digest)

		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		assertIDs(t, delivered, ids...)
	})

	t.Run("delivers a long digest in parts", func(t *testing.T) {
		var digest notify.Digest
		var ids []notify.ID
		for number := range 300 {
			id := notify.ID(strconv.Itoa(number))
			ids = append(ids, id)
			digest.Notices = append(digest.Notices, staleBranch(id, "owner/long", "branch-"+strconv.Itoa(number)))
		}

		delivered, err := send(t, saved, digest)

		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		assertIDs(t, delivered, ids...)
	})

	t.Run("delivers an item longer than the limit in pieces", func(t *testing.T) {
		settings := saved
		settings.MaxBodyLength = 40

		delivered, err := send(t, settings, notify.Digest{Problems: []notify.Problem{{ID: "long", Message: strings.TrimSpace(strings.Repeat("word ", 30))}}})

		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		assertIDs(t, delivered, "long")
	})

	for name, refused := range map[string]struct {
		change func(*config.Apprise)
		status string
	}{
		"unknown key":   {change: func(a *config.Apprise) { a.Key = "unknown" }, status: "status 404"},
		"unmatched tag": {change: func(a *config.Apprise) { a.Tag = "unmatched" }, status: "status 424"},
		"missing tag":   {change: func(a *config.Apprise) { a.Tag = "" }, status: "status 400"},
	} {
		t.Run(name+" is not delivery", func(t *testing.T) {
			settings := saved
			refused.change(&settings)
			digest, _ := integrationDigest()

			delivered, err := send(t, settings, digest)

			if err == nil || !strings.Contains(err.Error(), refused.status) {
				t.Errorf("error = %v, want %s", err, refused.status)
			}
			assertIDs(t, delivered)
		})
	}

	t.Run("delivers to stateless urls", func(t *testing.T) {
		sink := os.Getenv("BOOKKEEPER_APPRISE_SINK_URLS")
		if sink == "" {
			t.Skip("BOOKKEEPER_APPRISE_SINK_URLS is not set")
		}
		digest, ids := integrationDigest()

		delivered, err := send(t, config.Apprise{URL: server, URLs: slices.Collect(strings.FieldsSeq(sink)), MaxBodyLength: 8000}, digest)

		if err != nil {
			t.Fatalf("Send: %v", err)
		}
		assertIDs(t, delivered, ids...)
	})
}
