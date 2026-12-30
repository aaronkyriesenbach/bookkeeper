package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const botType = "Bot"

type actorKey struct {
	login string
	bot   bool
}

type newestByActor map[actorKey]forge.Event

func (n newestByActor) add(who forge.Actor, at time.Time) {
	key := actorKey{login: strings.ToLower(who.Login), bot: who.IsBot}
	if known, ok := n[key]; !ok || at.After(known.At) {
		n[key] = forge.Event{Actor: who, At: at}
	}
}

func (n newestByActor) addStamped(user *gh.User, at *gh.Timestamp) error {
	if at == nil {
		return errors.New("event has no time")
	}
	n.add(actor(user), at.Time)
	return nil
}

func (n newestByActor) events() []forge.Event {
	var events []forge.Event
	for _, event := range n {
		events = append(events, event)
	}
	slices.SortFunc(events, func(a, b forge.Event) int {
		return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Actor.Login, b.Actor.Login))
	})
	return events
}

func actor(user *gh.User) forge.Actor {
	return forge.Actor{Login: user.GetLogin(), IsBot: user.GetType() == botType}
}

type branchActivity struct {
	pushes    map[string]newestByActor
	creations map[string]newestByActor
	deletions newestByActor
}

func (a branchActivity) deletedBranchEvents(listed []listedBranch) []forge.Event {
	existing := map[string]bool{}
	for _, branch := range listed {
		existing[branch.name] = true
	}
	newest := maps.Clone(a.deletions)
	for _, byBranch := range []map[string]newestByActor{a.pushes, a.creations} {
		for branch, byActor := range byBranch {
			if existing[branch] {
				continue
			}
			for _, event := range byActor {
				newest.add(event.Actor, event.At)
			}
		}
	}
	return newest.events()
}

func (f *Forge) branchActivity(ctx context.Context, path string, filter url.Values) (branchActivity, error) {
	activity := branchActivity{
		pushes:    map[string]newestByActor{},
		creations: map[string]newestByActor{},
		deletions: newestByActor{},
	}
	query := url.Values{"per_page": {"100"}}
	maps.Copy(query, filter)
	err := f.getPages(ctx, path+"/activity?"+query.Encode(), func(body []byte) error {
		var page []*gh.RepositoryActivity
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, entry := range page {
			if entry.Timestamp == nil || entry.Ref == "" {
				return fmt.Errorf("activity %d is incomplete", entry.ID)
			}
			branch, isBranch := strings.CutPrefix(entry.Ref, "refs/heads/")
			if !isBranch {
				continue
			}
			who := forge.Actor{Login: entry.Actor.GetLogin(), IsBot: entry.Actor.GetType() == botType}
			if entry.ActivityType == "branch_deletion" {
				activity.deletions.add(who, entry.Timestamp.Time)
				continue
			}
			target := activity.pushes
			if entry.ActivityType == "branch_creation" {
				target = activity.creations
			}
			if target[branch] == nil {
				target[branch] = newestByActor{}
			}
			target[branch].add(who, entry.Timestamp.Time)
		}
		return nil
	})
	return activity, err
}
