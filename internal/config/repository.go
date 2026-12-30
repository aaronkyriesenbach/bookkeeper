package config

import (
	"errors"
	"fmt"
	"slices"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

func ParseRepositoryConfig(content []byte) (RepositoryConfig, error) {
	var parsed RepositoryConfig
	if err := decodeStrict(content, &parsed); err != nil {
		return RepositoryConfig{}, err
	}
	if err := validateGlobs("branches.ignore", parsed.Branches.Ignore); err != nil {
		return RepositoryConfig{}, err
	}
	return parsed, nil
}

func ResolveRepositoryFiles(own, upstream []forge.RepositoryFile) (RepositoryConfig, error) {
	ownConfig, ownErr := parseRepositoryFiles("own", own)
	upstreamConfig, upstreamErr := parseRepositoryFiles("upstream", upstream)
	if err := errors.Join(ownErr, upstreamErr); err != nil {
		return RepositoryConfig{}, err
	}
	combined := ownConfig
	combined.Ignore = ownConfig.Ignore || upstreamConfig.Ignore
	for _, pattern := range upstreamConfig.Branches.Ignore {
		if !slices.Contains(combined.Branches.Ignore, pattern) {
			combined.Branches.Ignore = append(combined.Branches.Ignore, pattern)
		}
	}
	return combined, nil
}

func parseRepositoryFiles(side string, files []forge.RepositoryFile) (RepositoryConfig, error) {
	switch {
	case len(files) == 0:
		return RepositoryConfig{}, nil
	case len(files) > 1:
		return RepositoryConfig{}, fmt.Errorf("%s repository has both %s and %s",
			side, forge.RepositoryFileName, forge.HiddenRepositoryFileName)
	}
	parsed, err := ParseRepositoryConfig(files[0].Content)
	if err != nil {
		return RepositoryConfig{}, fmt.Errorf("%s repository file %s: %w", side, files[0].Name, err)
	}
	return parsed, nil
}
