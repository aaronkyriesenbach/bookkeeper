package config_test

import (
	"strings"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const nearbySecret = "s3cr3t-token"

type leakCase struct {
	name     string
	document string
	want     string
}

func assertErrorOmitsSource(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("the invalid document was accepted")
	}
	if strings.Contains(err.Error(), nearbySecret) {
		t.Errorf("error quotes the source:\n%s", err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to mention %q", err, want)
	}
}

func TestParseErrorsOmitSource(t *testing.T) {
	const apprise = minimalForge + `
apprise:
  url: http://apprise:8000
  urls:
    - discord://webhook/` + nearbySecret + `
`
	cases := []leakCase{
		{"unknown key", apprise + "  tga: info\n", `unknown field "tga"`},
		{"syntax error", apprise + "  tag: [\n", "']'"},
		{"duplicate key", apprise + "  url: http://other:8000\n", `"url"`},
		{"type mismatch", apprise + "  maxBodyLength: many\n", "cannot unmarshal"},
		{"invalid boolean", apprise + "dryRun: maybe\n", "bool"},
		{"undefined alias", apprise + "  tag: *missing\n", "missing"},
		{"mapping as duration", apprise + "branches:\n  staleAfter:\n    token: " + nearbySecret + "\n", "invalid duration"},
		{"mapping as notices", apprise + "branches:\n  notices:\n    token: " + nearbySecret + "\n", "invalid notices"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.Parse([]byte(test.document))
			assertErrorOmitsSource(t, err, test.want)
		})
	}
}

func TestRepositoryFileErrorsOmitSource(t *testing.T) {
	const secretLine = "# " + nearbySecret + "\n"
	cases := []leakCase{
		{"unknown key", secretLine + "nope: true\n", `unknown field "nope"`},
		{"syntax error", secretLine + "ignore: [\n", "']'"},
		{"duplicate key", secretLine + "ignore: true\nignore: false\n", `"ignore"`},
		{"type mismatch", secretLine + "branches: " + nearbySecret + "\n", "string was used"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.ParseRepositoryConfig([]byte(test.document))
			assertErrorOmitsSource(t, err, test.want)

			upstream := []forge.RepositoryFile{{Name: forge.RepositoryFileName, Content: []byte(test.document)}}
			_, err = config.ResolveRepositoryFiles(nil, upstream)
			assertErrorOmitsSource(t, err, test.want)
		})
	}
}
