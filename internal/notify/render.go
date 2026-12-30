package notify

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
)

const (
	generalHeading = "General"
	dueTimeLayout  = "2006-01-02 15:04 MST"
	dueDateLayout  = "2006-01-02"
)

type entry struct {
	id   ID
	line string
}

type section struct {
	heading string
	entries []entry
}

type message struct {
	body string
	ids  []ID
}

func sections(digest Digest, location *time.Location) []section {
	byRepository := map[string][]entry{}
	add := func(repository string, id ID, line string) {
		byRepository[repository] = append(byRepository[repository], entry{id: id, line: "- " + line})
	}
	for _, completed := range digest.Completed {
		add(completed.Item.Repository, completed.ID, completedLine(completed))
	}
	for _, notice := range digest.Notices {
		add(notice.Item.Repository, notice.ID, noticeLine(notice, location))
	}
	for _, queued := range digest.Queued {
		add(queued.Item.Repository, queued.ID, fmt.Sprintf("%s is queued to be %s in a later run", subject(queued.Item), pastTense(queued.Action)))
	}
	for _, problem := range digest.Problems {
		add(problem.Repository, problem.ID, "problem: "+strings.Join(strings.Fields(problem.Message), " "))
	}
	var result []section
	for _, repository := range slices.Sorted(maps.Keys(byRepository)) {
		heading := repository
		if heading == "" {
			heading = generalHeading
		}
		result = append(result, section{heading: heading, entries: byRepository[repository]})
	}
	return result
}

func subject(item Item) string {
	if item.Branch == "" {
		return "repository"
	}
	return "branch " + item.Branch
}

func pastTense(action config.Action) string {
	if action == config.ActionArchive {
		return "archived"
	}
	return "deleted"
}

func completedLine(completed CompletedAction) string {
	line := pastTense(completed.Action) + " " + subject(completed.Item)
	if completed.Tip != "" {
		line += " (was " + completed.Tip + ")"
	}
	return line
}

func noticeLine(notice Notice, location *time.Location) string {
	if notice.Action == config.ActionNotify {
		return subject(notice.Item) + " is stale; no action will be taken"
	}
	line := subject(notice.Item) + " will be " + pastTense(notice.Action)
	switch notice.Due.Kind {
	case DueNextRun:
		return line + " on the next run"
	case DueOnOrAfter:
		return line + " on or after " + notice.Due.At.In(location).Format(dueDateLayout)
	default:
		return line + " at " + notice.Due.At.In(location).Format(dueTimeLayout)
	}
}

func split(sections []section, maxBodyLength int) []message {
	var messages []message
	var current message
	flush := func() {
		if current.body != "" {
			messages = append(messages, current)
			current = message{}
		}
	}
	for _, section := range sections {
		headed := false
		for _, entry := range section.entries {
			addition := "\n" + entry.line
			if !headed {
				addition = "\n\n" + section.heading + addition
			}
			if current.body != "" && utf8.RuneCountInString(current.body+addition) <= maxBodyLength {
				current.body += addition
				current.ids = append(current.ids, entry.id)
				headed = true
				continue
			}
			flush()
			alone := section.heading + "\n" + entry.line
			if utf8.RuneCountInString(alone) <= maxBodyLength {
				current = message{body: alone, ids: []ID{entry.id}}
				headed = true
				continue
			}
			for piece := range slices.Chunk([]rune(alone), maxBodyLength) {
				messages = append(messages, message{body: string(piece), ids: []ID{entry.id}})
			}
			headed = false
		}
	}
	flush()
	return messages
}
