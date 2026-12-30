package policy

import (
	"slices"
	"strings"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

func (input Input) clockStart(activity, firstSeen time.Time) time.Time {
	if !activity.IsZero() {
		return activity
	}
	return input.notAfterNow(firstSeen)
}

func (input Input) notAfterNow(at time.Time) time.Time {
	if at.After(input.Now) {
		return input.Now
	}
	return at
}

func (input Input) branchActivity(branch forge.Branch) time.Time {
	events := []forge.Event{{Actor: branch.HeadAuthor, At: branch.HeadAuthoredAt}}
	events = append(events, branch.Pushes...)
	events = append(events, branch.Creations...)
	return input.newestHumanEvent(events)
}

func (input Input) repositoryActivity() time.Time {
	snapshot := input.Snapshot
	var creator forge.Actor
	if named := snapshot.Repository.Creator; named != nil {
		creator = *named
	}
	events := slices.Concat(snapshot.IssueAndPullRequestEvents, snapshot.DeletedBranchEvents)
	events = append(events, forge.Event{Actor: creator, At: snapshot.Repository.CreatedAt})
	newest := input.newestHumanEvent(events)
	for _, branch := range snapshot.Branches {
		if activity := input.branchActivity(branch); activity.After(newest) {
			newest = activity
		}
	}
	return newest
}

func (input Input) newestHumanEvent(events []forge.Event) time.Time {
	var newest time.Time
	for _, event := range events {
		if at := input.notAfterNow(event.At); !input.isBot(event.Actor) && at.After(newest) {
			newest = at
		}
	}
	return newest
}

func (input Input) isBot(actor forge.Actor) bool {
	if actor.IsBot {
		return true
	}
	return actor.Login != "" && slices.ContainsFunc(input.IgnoredActors, func(login string) bool {
		return strings.EqualFold(login, actor.Login)
	})
}
