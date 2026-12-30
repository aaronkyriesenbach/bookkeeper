package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const (
	day  = config.Duration(24 * time.Hour)
	week = 7 * day
)

const minimalForge = `
forge:
  type: github
  accounts:
    - name: octo
      appId: 1
      privateKeyFile: /secrets/octo.pem
`

func mustParse(t *testing.T, document string) config.Config {
	t.Helper()
	parsed, err := config.Parse([]byte(document))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return parsed
}

func defaultNotices() config.Notices {
	return config.Notices{Durations: []config.Duration{30 * day, 7 * day, day}, Final: true}
}

func TestParseDefaults(t *testing.T) {
	got := mustParse(t, minimalForge)
	want := config.Config{
		DryRun:           true,
		Timezone:         "UTC",
		MaxActionsPerRun: 20,
		StateFile:        "/data/bookkeeper.db",
		Forge: config.ForgeConfig{
			Type:     config.ForgeTypeGitHub,
			Accounts: []config.Account{{Name: "octo", AppID: 1, PrivateKeyFile: "/secrets/octo.pem"}},
		},
		Branches: config.BranchSettings{
			StaleAfter: 90 * day,
			Notices:    defaultNotices(),
			Action:     config.ActionDelete,
		},
		Repositories: config.RepositorySettings{
			StaleAfter:     365 * day,
			Notices:        defaultNotices(),
			Action:         config.ActionArchive,
			BlockOnOpenPRs: true,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse(minimal)\n got %+v\nwant %+v", got, want)
	}
}

func TestParseNullValuesKeepDefaults(t *testing.T) {
	got := mustParse(t, minimalForge+`
dryRun:
timezone: ~
maxActionsPerRun: null
apprise:
branches:
repositories:
  blockOnOpenPRs:
  notices:
`)
	want := mustParse(t, minimalForge)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("null values changed the config\n got %+v\nwant %+v", got, want)
	}
}

func TestParseEveryKey(t *testing.T) {
	got := mustParse(t, `---
dryRun: false
schedule: "0 */6 * * *"
timezone: America/New_York
maxActionsPerRun: 5
stateFile: /tmp/state.db
forge:
  type: github
  accounts:
    - name: octo
      appId: 123456
      privateKeyFile: /secrets/octo.pem
    - name: example-org
      appId: 234567
      privateKeyFile: /secrets/example-org.pem
apprise:
  url: http://apprise.apprise.svc:8000
  key: bookkeeper
  tag: info
  maxBodyLength: 100
ignoredActors: [renovate-bot]
branches:
  staleAfter: 48h
  notices:
    - 2w
    - final
    - 12h
  action: notify
  includeUnmerged: true
  ignore:
    - "release/*"
repositories:
  staleAfter: 52w
  notices: []
  action: delete
  blockOnOpenPRs: false
  includeArchived: true
rules:
  - match:
      fork: true
      visibility: internal
    branches:
      staleAfter: 180d
    repositories:
      notices: [1d]
`)
	fork := true
	staleAfter := 180 * day
	want := config.Config{
		Schedule:         "0 */6 * * *",
		Timezone:         "America/New_York",
		MaxActionsPerRun: 5,
		StateFile:        "/tmp/state.db",
		Forge: config.ForgeConfig{
			Type: config.ForgeTypeGitHub,
			Accounts: []config.Account{
				{Name: "octo", AppID: 123456, PrivateKeyFile: "/secrets/octo.pem"},
				{Name: "example-org", AppID: 234567, PrivateKeyFile: "/secrets/example-org.pem"},
			},
		},
		Apprise: &config.Apprise{
			URL:           "http://apprise.apprise.svc:8000",
			Key:           "bookkeeper",
			Tag:           "info",
			MaxBodyLength: 100,
		},
		IgnoredActors: []string{"renovate-bot"},
		Branches: config.BranchSettings{
			StaleAfter:      2 * day,
			Notices:         config.Notices{Durations: []config.Duration{2 * week, day / 2}, Final: true},
			Action:          config.ActionNotify,
			IncludeUnmerged: true,
			Ignore:          []string{"release/*"},
		},
		Repositories: config.RepositorySettings{
			StaleAfter:      52 * week,
			Notices:         config.Notices{},
			Action:          config.ActionDelete,
			IncludeArchived: true,
		},
		Rules: []config.Rule{{
			Match:        config.Match{Fork: &fork, Visibility: forge.VisibilityInternal},
			Branches:     &config.BranchOverrides{StaleAfter: &staleAfter},
			Repositories: &config.RepositoryOverrides{Notices: &config.Notices{Durations: []config.Duration{day}}},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse(full)\n got %+v\nwant %+v", got, want)
	}
}

func TestParseAppriseWithURLsDefaultsMaxBodyLength(t *testing.T) {
	got := mustParse(t, minimalForge+`
dryRun: false
apprise:
  url: https://apprise.example.com
  urls:
    - "json://localhost"
`)
	want := &config.Apprise{
		URL:           "https://apprise.example.com",
		URLs:          []string{"json://localhost"},
		MaxBodyLength: 8000,
	}
	if !reflect.DeepEqual(got.Apprise, want) {
		t.Errorf("Apprise = %+v, want %+v", got.Apprise, want)
	}
}

func TestParseAnchorsAndMergeKeys(t *testing.T) {
	got := mustParse(t, minimalForge+`
branches:
  staleAfter: &age 30d
  notices: &notices [2d, final]
repositories:
  staleAfter: *age
  notices: *notices
`)
	want := config.Notices{Durations: []config.Duration{2 * day}, Final: true}
	if got.Repositories.StaleAfter != 30*day || !reflect.DeepEqual(got.Repositories.Notices, want) {
		t.Errorf("Repositories = %+v", got.Repositories)
	}
}

func TestParseAcceptsNotices(t *testing.T) {
	cases := []struct {
		notices string
		want    config.Notices
	}{
		{"[]", config.Notices{}},
		{"[30d]", config.Notices{Durations: []config.Duration{30 * day}}},
		{"[1d, final]", config.Notices{Durations: []config.Duration{day}, Final: true}},
		{"[final, 30d, 1d]", config.Notices{Durations: []config.Duration{30 * day, day}, Final: true}},
		{`["1w", "final"]`, config.Notices{Durations: []config.Duration{week}, Final: true}},
		{"\n    - 3h\n    - final", config.Notices{Durations: []config.Duration{config.Duration(3 * time.Hour)}, Final: true}},
	}
	for _, test := range cases {
		got := mustParse(t, minimalForge+"branches:\n  notices: "+test.notices+"\n").Branches.Notices
		if got.Final != test.want.Final || !slices.Equal(got.Durations, test.want.Durations) {
			t.Errorf("notices %q = %+v, want %+v", test.notices, got, test.want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	apprise := "apprise:\n  url: http://apprise:8000\n  key: bookkeeper\n"
	account := func(fields string) string {
		return "forge:\n  type: github\n  accounts:\n    - " + fields + "\n"
	}
	cases := []struct {
		name     string
		document string
		want     string
	}{
		{"empty file", "", "forge.accounts"},
		{"comment only", "# nothing\n", "forge.accounts"},
		{"not a mapping", "- a\n- b\n", ""},
		{"syntax error", "dryRun: [\n", ""},
		{"second document", minimalForge + "---\ndryRun: false\n", "one YAML document"},
		{"duplicate key", minimalForge + "dryRun: true\ndryRun: false\n", "already"},
		{"unknown top key", minimalForge + "dryrun: false\n", "dryrun"},
		{"unknown forge key", minimalForge + "      token: x\n", "token"},
		{"unknown apprise key", minimalForge + apprise + "  format: text\n", "format"},
		{"unknown branches key", minimalForge + "branches:\n  blockOnOpenPRs: true\n", "blockOnOpenPRs"},
		{"unknown repositories key", minimalForge + "repositories:\n  ignore: [a]\n", "ignore"},
		{"unknown match key", minimalForge + "rules:\n  - match: {name: x}\n", "name"},
		{"rule cannot set repository action", minimalForge + "rules:\n  - match: {fork: true}\n    repositories:\n      action: delete\n", "action"},
		{"non-string key", minimalForge + "branches:\n  ignore: [keep]\n  1: x\n", "key"},
		{"boolean key", minimalForge + "true: x\n", "key"},
		{"null key", minimalForge + "~: x\n", "key"},
		{"quoted boolean", minimalForge + "dryRun: \"false\"\n", "bool"},
		{"missing forge type", "forge:\n  accounts:\n    - {name: a, appId: 1, privateKeyFile: k}\n", "forge.type"},
		{"unknown forge type", "forge:\n  type: gitea\n  accounts:\n    - {name: a, appId: 1, privateKeyFile: k}\n", "forge.type"},
		{"no accounts", "forge:\n  type: github\n  accounts: []\n", "forge.accounts"},
		{"account without name", account("{appId: 1, privateKeyFile: k}"), "name"},
		{"account without app id", account("{name: a, privateKeyFile: k}"), "appId"},
		{"account with negative app id", account("{name: a, appId: -1, privateKeyFile: k}"), "appId"},
		{"account without key file", account("{name: a, appId: 1}"), "privateKeyFile"},
		{"null account", account("~"), "name"},
		{"repeated account", account("{name: a, appId: 1, privateKeyFile: k}\n    - {name: A, appId: 2, privateKeyFile: k}"), "repeated"},
		{"unknown timezone", minimalForge + "timezone: Mars/Olympus\n", "timezone"},
		{"empty timezone", minimalForge + "timezone: \"\"\n", "timezone"},
		{"host timezone", minimalForge + "timezone: Local\n", "timezone"},
		{"zero cap", minimalForge + "maxActionsPerRun: 0\n", "maxActionsPerRun"},
		{"empty state file", minimalForge + "stateFile: \"\"\n", "stateFile"},
		{"six field schedule", minimalForge + "schedule: \"0 0 */6 * * *\"\n", "schedule"},
		{"four field schedule", minimalForge + "schedule: \"0 * * *\"\n", "schedule"},
		{"descriptor schedule", minimalForge + "schedule: \"@daily\"\n", "schedule"},
		{"schedule with timezone", minimalForge + "schedule: \"TZ=UTC 0 * * * *\"\n", "schedule"},
		{"schedule with tabbed timezone", minimalForge + "schedule: \"TZ=UTC\\t0\\t*\\t*\\t*\\t*\"\n", "schedule"},
		{"schedule out of range", minimalForge + "schedule: \"0 25 * * *\"\n", "schedule"},
		{"schedule that never runs", minimalForge + "schedule: \"0 0 30 2 *\"\n", "schedule"},
		{"live run without apprise", minimalForge + "dryRun: false\n", "apprise is required"},
		{"live run with empty apprise", minimalForge + "dryRun: false\napprise: {}\n", "apprise is required"},
		{"apprise without url", minimalForge + "apprise:\n  key: k\n", "apprise.url"},
		{"apprise with relative url", minimalForge + "apprise:\n  url: apprise:8000\n  key: k\n", "apprise.url"},
		{"apprise without key or urls", minimalForge + "apprise:\n  url: http://a\n", "key or"},
		{"apprise with key and urls", minimalForge + apprise + "  urls: [\"json://x\"]\n", "key or"},
		{"apprise tag with urls", minimalForge + "apprise:\n  url: http://a\n  urls: [\"json://x\"]\n  tag: t\n", "apprise.tag"},
		{"apprise empty url entry", minimalForge + "apprise:\n  url: http://a\n  urls: [\"\"]\n", "apprise.urls"},
		{"apprise zero body length", minimalForge + apprise + "  maxBodyLength: 0\n", "maxBodyLength"},
		{"empty ignored actor", minimalForge + "ignoredActors: [\"\"]\n", "ignoredActors"},
		{"duration without unit", minimalForge + "branches:\n  staleAfter: 90\n", "duration"},
		{"duration in minutes", minimalForge + "branches:\n  staleAfter: 90m\n", "duration"},
		{"fractional duration", minimalForge + "branches:\n  staleAfter: 1.5d\n", "duration"},
		{"negative duration", minimalForge + "branches:\n  staleAfter: -1d\n", "duration"},
		{"compound duration", minimalForge + "branches:\n  staleAfter: 1d12h\n", "duration"},
		{"overflowing duration", minimalForge + "branches:\n  staleAfter: 999999999w\n", "duration"},
		{"zero stale after", minimalForge + "branches:\n  staleAfter: 0d\n", "branches.staleAfter"},
		{"zero repository stale after", minimalForge + "repositories:\n  staleAfter: 0h\n", "repositories.staleAfter"},
		{"final only", minimalForge + "branches:\n  notices: [final]\n", "branches.notices"},
		{"duplicate notice", minimalForge + "branches:\n  notices: [1d, 1d]\n", "branches.notices"},
		{"equal notices", minimalForge + "repositories:\n  notices: [1d, 24h]\n", "repositories.notices"},
		{"duplicate final", minimalForge + "branches:\n  notices: [1d, final, final]\n", "final"},
		{"zero notice", minimalForge + "branches:\n  notices: [0d]\n", "branches.notices"},
		{"scalar notices", minimalForge + "branches:\n  notices: 1d\n", ""},
		{"null notice", minimalForge + "branches:\n  notices: [1d, ~]\n", "duration"},
		{"branch archive", minimalForge + "branches:\n  action: archive\n", "branches.action"},
		{"unknown branch action", minimalForge + "branches:\n  action: purge\n", "branches.action"},
		{"empty repository action", minimalForge + "repositories:\n  action: \"\"\n", "repositories.action"},
		{"bad ignore glob", minimalForge + "branches:\n  ignore: [\"release/[\"]\n", "branches.ignore"},
		{"empty ignore glob", minimalForge + "branches:\n  ignore: [\"\"]\n", "branches.ignore"},
		{"rule without match", minimalForge + "rules:\n  - branches: {staleAfter: 1d}\n", "rules[0].match"},
		{"null rule", minimalForge + "rules:\n  - ~\n", "rules[0].match"},
		{"rule visibility", minimalForge + "rules:\n  - match: {visibility: secret}\n", "rules[0].match.visibility"},
		{"rule match glob", minimalForge + "rules:\n  - match: {branch: \"[\"}\n", "rules[0].match.branch"},
		{"rule ignore glob", minimalForge + "rules:\n  - match: {fork: true}\n    branches: {ignore: [\"{\"]}\n", "rules[0].branches.ignore"},
		{"rule branch action", minimalForge + "rules:\n  - match: {fork: true}\n    branches: {action: archive}\n", "rules[0].branches.action"},
		{"rule stale after", minimalForge + "rules:\n  - match: {fork: true}\n    branches: {staleAfter: 0d}\n", "rules[0].branches.staleAfter"},
		{"rule branch notices", minimalForge + "rules:\n  - match: {fork: true}\n    branches: {notices: [final]}\n", "rules[0].branches.notices"},
		{"rule repository notices", minimalForge + "rules:\n  - match: {fork: true}\n    repositories: {notices: [1d, 1d]}\n", "rules[0].repositories.notices"},
		{"rule repository stale after", minimalForge + "rules:\n  - match: {fork: true}\n    repositories: {staleAfter: 0d}\n", "rules[0].repositories.staleAfter"},
		{"branch rule with repositories", minimalForge + "rules:\n  - match: {branch: x}\n    repositories: {staleAfter: 1d}\n", "rules[0].repositories"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.Parse([]byte(test.document))
			if err == nil {
				t.Fatalf("Parse accepted:\n%s", test.document)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %q, want it to mention %q", err, test.want)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(minimalForge), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got, mustParse(t, minimalForge)) {
		t.Errorf("Load = %+v", got)
	}
}

func TestLoadErrorsNameTheFile(t *testing.T) {
	invalid := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(invalid, []byte("nope: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{invalid, filepath.Join(t.TempDir(), "missing.yaml")} {
		_, err := config.Load(path)
		if err == nil || !strings.Contains(err.Error(), filepath.Base(path)) {
			t.Errorf("Load(%s) error = %v", path, err)
		}
	}
}

func TestLoadExampleConfig(t *testing.T) {
	got, err := config.Load("../../config.example.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !got.DryRun || len(got.Forge.Accounts) != 2 || got.Apprise == nil || len(got.Rules) != 1 {
		t.Errorf("example config = %+v", got)
	}
}
