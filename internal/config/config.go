package config

import (
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

type Duration time.Duration

type Action string

const (
	ActionNotify  Action = "notify"
	ActionDelete  Action = "delete"
	ActionArchive Action = "archive"
)

type ForgeType string

const ForgeTypeGitHub ForgeType = "github"

type Notices struct {
	Durations []Duration
	Final     bool
}

type Config struct {
	DryRun           bool               `yaml:"dryRun"`
	Schedule         string             `yaml:"schedule"`
	Timezone         string             `yaml:"timezone"`
	MaxActionsPerRun int                `yaml:"maxActionsPerRun"`
	StateFile        string             `yaml:"stateFile"`
	Forge            ForgeConfig        `yaml:"forge"`
	Apprise          *Apprise           `yaml:"apprise"`
	IgnoredActors    []string           `yaml:"ignoredActors"`
	Branches         BranchSettings     `yaml:"branches"`
	Repositories     RepositorySettings `yaml:"repositories"`
	Rules            []Rule             `yaml:"rules"`
}

type ForgeConfig struct {
	Type     ForgeType `yaml:"type"`
	Accounts []Account `yaml:"accounts"`
}

type Account struct {
	Name           string `yaml:"name"`
	AppID          int64  `yaml:"appId"`
	PrivateKeyFile string `yaml:"privateKeyFile"`
}

type Apprise struct {
	URL           string   `yaml:"url"`
	Key           string   `yaml:"key"`
	Tag           string   `yaml:"tag"`
	URLs          []string `yaml:"urls"`
	MaxBodyLength int      `yaml:"maxBodyLength"`
}

type BranchSettings struct {
	StaleAfter      Duration `yaml:"staleAfter"`
	Notices         Notices  `yaml:"notices"`
	Action          Action   `yaml:"action"`
	IncludeUnmerged bool     `yaml:"includeUnmerged"`
	Ignore          []string `yaml:"ignore"`
}

type RepositorySettings struct {
	StaleAfter      Duration `yaml:"staleAfter"`
	Notices         Notices  `yaml:"notices"`
	Action          Action   `yaml:"action"`
	BlockOnOpenPRs  bool     `yaml:"blockOnOpenPRs"`
	IncludeArchived bool     `yaml:"includeArchived"`
}

type Rule struct {
	Match        Match                `yaml:"match"`
	Branches     *BranchOverrides     `yaml:"branches"`
	Repositories *RepositoryOverrides `yaml:"repositories"`
}

type Match struct {
	Fork       *bool            `yaml:"fork"`
	Visibility forge.Visibility `yaml:"visibility"`
	Branch     string           `yaml:"branch"`
}

type BranchOverrides struct {
	StaleAfter      *Duration `yaml:"staleAfter"`
	Notices         *Notices  `yaml:"notices"`
	Action          *Action   `yaml:"action"`
	IncludeUnmerged *bool     `yaml:"includeUnmerged"`
	Ignore          []string  `yaml:"ignore"`
}

type RepositoryOverrides struct {
	StaleAfter *Duration `yaml:"staleAfter"`
	Notices    *Notices  `yaml:"notices"`
}

type RepositoryConfig struct {
	Ignore   bool                   `yaml:"ignore"`
	Branches RepositoryBranchConfig `yaml:"branches"`
}

type RepositoryBranchConfig struct {
	Ignore []string `yaml:"ignore"`
}
