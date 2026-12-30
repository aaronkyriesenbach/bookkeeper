package github_test

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v94/github"
)

const (
	genericGraphQLError = "Something went wrong while executing your query"
	alreadyArchived     = "Repository was archived so is read-only."
	zeroOID             = "0000000000000000000000000000000000000000"
)

type tokenAnswer struct {
	Token       string            `json:"token"`
	ExpiresAt   string            `json:"expires_at"`
	Permissions map[string]string `json:"permissions,omitempty"`
}

type updateRefsRequest struct {
	Query     string `json:"query"`
	Variables struct {
		Input struct {
			RepositoryID string `json:"repositoryId"`
			RefUpdates   []struct {
				Name      string `json:"name"`
				BeforeOID string `json:"beforeOid"`
				AfterOID  string `json:"afterOid"`
			} `json:"refUpdates"`
		} `json:"input"`
	} `json:"variables"`
}

func (f *fakeGitHub) written() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.writes)
}

func (f *fakeGitHub) recordWrite(write string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, write)
}

func (f *fakeGitHub) updateRefs(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Header.Get("Authorization") != f.currentAuthorization() {
		f.t.Error("GraphQL mutation is not authenticated as the installation")
	}
	var request updateRefsRequest
	f.check(json.Unmarshal(body, &request))
	input := request.Variables.Input
	if !strings.Contains(request.Query, "updateRefs(input:$input)") || len(input.RefUpdates) != 1 {
		f.t.Errorf("unexpected mutation %s", body)
		return
	}
	update := input.RefUpdates[0]
	f.recordWrite("updateRefs " + input.RepositoryID + " " + update.Name + " " + update.BeforeOID + " " + update.AfterOID)
	failed := func(kind, message string) {
		_, err := io.WriteString(w, `{"data":{"updateRefs":null},"errors":[{"type":`+strconv.Quote(kind)+
			`,"message":`+strconv.Quote(message)+`}]}`)
		f.check(err)
	}
	name := strings.TrimPrefix(update.Name, "refs/heads/")
	for _, repository := range f.repositories {
		if repository.repository.GetNodeID() != input.RepositoryID {
			continue
		}
		index := slices.IndexFunc(repository.branches, func(b *gh.Branch) bool { return b.GetName() == name })
		if index < 0 || repository.branches[index].GetCommit().GetSHA() != update.BeforeOID || update.AfterOID != zeroOID {
			failed("", genericGraphQLError)
			return
		}
		if name == repository.repository.GetDefaultBranch() || repository.branches[index].GetProtected() {
			failed("UNPROCESSABLE", "Cannot delete a protected branch")
			return
		}
		repository.branches = slices.Delete(repository.branches, index, index+1)
		_, err := io.WriteString(w, `{"data":{"updateRefs":{"clientMutationId":null}}}`)
		f.check(err)
		return
	}
	failed("NOT_FOUND", "Could not resolve to a node")
}

func (f *fakeGitHub) changeRepository(w http.ResponseWriter, r *http.Request, body []byte, owner, name string) {
	if r.Header.Get("Authorization") != f.currentAuthorization() {
		f.t.Errorf("%s %s is not authenticated as the installation", r.Method, r.URL.Path)
	}
	f.recordWrite(strings.TrimSpace(r.Method + " " + r.URL.Path + " " + string(body)))
	repository := f.find(owner, name)
	if repository == nil {
		notFound(w, "Not Found")
		return
	}
	if r.Method == http.MethodDelete {
		f.repositories = slices.DeleteFunc(f.repositories, func(other *fakeRepository) bool { return other == repository })
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if repository.repository.GetArchived() {
		w.WriteHeader(http.StatusForbidden)
		_, err := io.WriteString(w, `{"message":`+strconv.Quote(alreadyArchived)+`}`)
		f.check(err)
		return
	}
	repository.repository.Archived = new(true)
	f.encode(w).repository(f, repository.repository)
}

func (r *fakeRepository) activityOf(ref string) []*gh.RepositoryActivity {
	if ref == "" {
		return r.activity
	}
	var entries []*gh.RepositoryActivity
	for _, entry := range r.activity {
		if entry.Ref == ref {
			entries = append(entries, entry)
		}
	}
	return entries
}

func (f *fakeGitHub) serveRef(w http.ResponseWriter, repository *fakeRepository, name string) {
	for _, branch := range repository.branches {
		if branch.GetName() == name {
			ref := "refs/heads/" + name
			f.encode(w).ref(f, &gh.Reference{Ref: &ref, Object: &gh.GitObject{SHA: branch.GetCommit().SHA}})
			return
		}
	}
	notFound(w, "Not Found")
}

func (f *fakeGitHub) singleRef(w http.ResponseWriter, repository *fakeRepository, ref string) {
	node := "null"
	for _, branch := range repository.branches {
		if "refs/heads/"+branch.GetName() == ref {
			node = refNode(repository, branch.GetName())
		}
	}
	_, err := io.WriteString(w, `{"data":{"repository":{"ref":`+node+`}}}`)
	f.check(err)
}
