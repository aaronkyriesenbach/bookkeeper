package config

import (
	"fmt"
	"os"
	"time"
)

const (
	defaultTimezone         = "UTC"
	defaultMaxActionsPerRun = 20
	defaultStateFile        = "/data/bookkeeper.db"
	defaultMaxBodyLength    = 8000

	defaultBranchStaleAfter     = Duration(90 * 24 * time.Hour)
	defaultRepositoryStaleAfter = Duration(365 * 24 * time.Hour)
)

func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	loaded, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return loaded, nil
}

func Parse(data []byte) (Config, error) {
	parsed := defaultConfig()
	if err := decodeStrict(data, &parsed); err != nil {
		return Config{}, err
	}
	if parsed.Apprise != nil && parsed.Apprise.unset() {
		parsed.Apprise = nil
	}
	if err := parsed.validate(); err != nil {
		return Config{}, err
	}
	return parsed, nil
}

func defaultConfig() Config {
	return Config{
		DryRun:           true,
		Timezone:         defaultTimezone,
		MaxActionsPerRun: defaultMaxActionsPerRun,
		StateFile:        defaultStateFile,
		Apprise:          &Apprise{MaxBodyLength: defaultMaxBodyLength},
		Branches: BranchSettings{
			StaleAfter: defaultBranchStaleAfter,
			Notices:    defaultNotices(),
			Action:     ActionDelete,
		},
		Repositories: RepositorySettings{
			StaleAfter:     defaultRepositoryStaleAfter,
			Notices:        defaultNotices(),
			Action:         ActionArchive,
			BlockOnOpenPRs: true,
		},
	}
}

func defaultNotices() Notices {
	const day = Duration(24 * time.Hour)
	return Notices{Durations: []Duration{30 * day, 7 * day, day}, Final: true}
}

func (a Apprise) unset() bool {
	return a.URL == "" && a.Key == "" && a.Tag == "" && a.URLs == nil && a.MaxBodyLength == defaultMaxBodyLength
}
