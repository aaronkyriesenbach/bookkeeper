package config_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

func repositoryConfig(ignore bool, patterns ...string) config.RepositoryConfig {
	return config.RepositoryConfig{Ignore: ignore, Branches: config.RepositoryBranchConfig{Ignore: patterns}}
}

func TestParseRepositoryConfig(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    config.RepositoryConfig
	}{
		{"empty", "", repositoryConfig(false)},
		{"comment only", "# nothing yet\n", repositoryConfig(false)},
		{"document marker only", "---\n", repositoryConfig(false)},
		{"ignore repository", "ignore: true\n", repositoryConfig(true)},
		{"byte order mark", "\ufeffignore: true\n", repositoryConfig(true)},
		{"ignore branches", "ignore: false\nbranches:\n  ignore:\n    - \"experiment/*\"\n", repositoryConfig(false, "experiment/*")},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := config.ParseRepositoryConfig([]byte(test.content))
			if err != nil {
				t.Fatalf("ParseRepositoryConfig: %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestParseRepositoryConfigRejects(t *testing.T) {
	cases := map[string]string{
		"unknown key":        "ignored: true\n",
		"unknown branch key": "branches:\n  staleAfter: 1d\n",
		"central setting":    "dryRun: false\n",
		"non-string key":     "ignore: true\n1: x\n",
		"not a mapping":      "true\n",
		"string ignore":      "ignore: \"yes please\"\n",
		"scalar patterns":    "branches:\n  ignore: main\n",
		"bad glob":           "branches:\n  ignore: [\"[\"]\n",
		"empty glob":         "branches:\n  ignore: [\"\"]\n",
		"syntax error":       "ignore: [\n",
		"second document":    "ignore: false\n---\nignore: true\n",
		"duplicate key":      "ignore: true\nignore: false\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := config.ParseRepositoryConfig([]byte(content)); err == nil {
				t.Errorf("accepted %q as %+v", content, got)
			}
		})
	}
}

func TestResolveRepositoryFiles(t *testing.T) {
	file := func(name, content string) []forge.RepositoryFile {
		return []forge.RepositoryFile{{Name: name, Content: []byte(content)}}
	}
	cases := []struct {
		name     string
		own      []forge.RepositoryFile
		upstream []forge.RepositoryFile
		want     config.RepositoryConfig
	}{
		{name: "no files", want: repositoryConfig(false)},
		{
			name: "own only",
			own:  file(forge.HiddenRepositoryFileName, "branches: {ignore: [a]}"),
			want: repositoryConfig(false, "a"),
		},
		{
			name:     "upstream ignores the repository",
			own:      file(forge.RepositoryFileName, "ignore: false"),
			upstream: file(forge.RepositoryFileName, "ignore: true"),
			want:     repositoryConfig(true),
		},
		{
			name:     "own ignores the repository",
			own:      file(forge.RepositoryFileName, "ignore: true"),
			upstream: file(forge.HiddenRepositoryFileName, "ignore: false"),
			want:     repositoryConfig(true),
		},
		{
			name:     "branch patterns union",
			own:      file(forge.RepositoryFileName, "branches: {ignore: [a, shared]}"),
			upstream: file(forge.HiddenRepositoryFileName, "branches: {ignore: [shared, b]}"),
			want:     repositoryConfig(false, "a", "shared", "b"),
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := config.ResolveRepositoryFiles(test.own, test.upstream)
			if err != nil {
				t.Fatalf("ResolveRepositoryFiles: %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestResolveRepositoryFilesRejects(t *testing.T) {
	valid := forge.RepositoryFile{Name: forge.RepositoryFileName, Content: []byte("ignore: true")}
	hidden := forge.RepositoryFile{Name: forge.HiddenRepositoryFileName, Content: []byte("ignore: true")}
	invalid := forge.RepositoryFile{Name: forge.HiddenRepositoryFileName, Content: []byte("nope: true")}
	cases := []struct {
		name     string
		own      []forge.RepositoryFile
		upstream []forge.RepositoryFile
		want     []string
	}{
		{
			name: "both own filenames",
			own:  []forge.RepositoryFile{valid, hidden},
			want: []string{"own", forge.RepositoryFileName, forge.HiddenRepositoryFileName},
		},
		{
			name:     "both upstream filenames",
			own:      []forge.RepositoryFile{valid},
			upstream: []forge.RepositoryFile{valid, hidden},
			want:     []string{"upstream", forge.RepositoryFileName, forge.HiddenRepositoryFileName},
		},
		{
			name:     "invalid own file",
			own:      []forge.RepositoryFile{invalid},
			upstream: []forge.RepositoryFile{valid},
			want:     []string{"own", forge.HiddenRepositoryFileName, "nope"},
		},
		{
			name:     "invalid upstream file",
			own:      []forge.RepositoryFile{valid},
			upstream: []forge.RepositoryFile{invalid},
			want:     []string{"upstream", forge.HiddenRepositoryFileName, "nope"},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.ResolveRepositoryFiles(test.own, test.upstream)
			if err == nil {
				t.Fatal("ResolveRepositoryFiles accepted the files")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to mention %q", err, want)
				}
			}
		})
	}
}
