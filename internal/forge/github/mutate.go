package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const (
	branchRefPrefix        = "refs/heads/"
	deletedRefOID          = "0000000000000000000000000000000000000000"
	alreadyArchivedMessage = "Repository was archived so is read-only."
	readPermission         = "read"
	writePermission        = "write"
	updateRefsMutation     = `mutation($input:UpdateRefsInput!){updateRefs(input:$input){clientMutationId}}`
)

type refUpdate struct {
	Name      string `json:"name"`
	BeforeOID string `json:"beforeOid"`
	AfterOID  string `json:"afterOid"`
}

type updateRefsInput struct {
	RepositoryID string      `json:"repositoryId"`
	RefUpdates   []refUpdate `json:"refUpdates"`
}

type updateRefsVariables struct {
	Input updateRefsInput `json:"input"`
}

type updateRefsRequest struct {
	Query     string              `json:"query"`
	Variables updateRefsVariables `json:"variables"`
}

type archiveRequest struct {
	Archived bool `json:"archived"`
}

type permissionLevels struct {
	contents       string
	pullRequests   string
	issues         string
	administration string
}

func canRead(level string) bool {
	return level == readPermission || level == writePermission
}

func grantedCapabilities(granted permissionLevels) forge.Capabilities {
	if !canRead(granted.contents) || !canRead(granted.pullRequests) || !canRead(granted.issues) {
		return forge.Capabilities{}
	}
	return forge.Capabilities{
		DeleteBranch:      granted.contents == writePermission,
		ArchiveRepository: granted.administration == writePermission,
		DeleteRepository:  granted.administration == writePermission,
	}
}

func (f *Forge) Capabilities() forge.Capabilities {
	return f.capabilities
}

func (f *Forge) DeleteBranch(ctx context.Context, repository forge.Repository, branch forge.Branch) error {
	if err := f.deleteBranch(ctx, repository, branch); err != nil {
		return fmt.Errorf("delete branch %s of %s/%s: %w", branch.Name, repository.Owner, repository.Name, err)
	}
	return nil
}

func (f *Forge) ArchiveRepository(ctx context.Context, repository forge.Repository) error {
	if err := f.archiveRepository(ctx, repository); err != nil {
		return fmt.Errorf("archive repository %s/%s: %w", repository.Owner, repository.Name, err)
	}
	return nil
}

func (f *Forge) DeleteRepository(ctx context.Context, repository forge.Repository) error {
	if err := f.deleteRepository(ctx, repository); err != nil {
		return fmt.Errorf("delete repository %s/%s: %w", repository.Owner, repository.Name, err)
	}
	return nil
}

func (f *Forge) deleteBranch(ctx context.Context, repository forge.Repository, branch forge.Branch) error {
	if !f.capabilities.DeleteBranch {
		return errors.ErrUnsupported
	}
	if branch.Name == "" || branch.Tip == "" || branch.Tip == deletedRefOID {
		return errors.New("the branch has no name or no evaluated tip")
	}
	detail, err := f.confirmRepository(ctx, repository)
	if err != nil {
		return err
	}
	if detail.GetNodeID() == "" {
		return errors.New("the repository answer has no node ID")
	}
	failure := f.updateRefs(ctx, updateRefsInput{
		RepositoryID: detail.GetNodeID(),
		RefUpdates:   []refUpdate{{Name: branchRefPrefix + branch.Name, BeforeOID: branch.Tip, AfterOID: deletedRefOID}},
	})
	if failure == nil {
		return nil
	}
	tip, err := f.branchTip(ctx, repository, branch.Name)
	if err == nil && tip != branch.Tip {
		return fmt.Errorf("%w: now at %s: %w", forge.ErrTipMoved, tip, failure)
	}
	return failure
}

func (f *Forge) archiveRepository(ctx context.Context, repository forge.Repository) error {
	if !f.capabilities.ArchiveRepository {
		return errors.ErrUnsupported
	}
	if err := f.confirmUnchanged(ctx, repository); err != nil {
		return err
	}
	path := repositoryPath(repository.Owner, repository.Name)
	request, err := f.client.NewRequest(ctx, http.MethodPatch, path, archiveRequest{Archived: true})
	if err != nil {
		return err
	}
	body, err := f.change(request, http.StatusOK)
	if status, message := errorAnswer(err); status == http.StatusForbidden && message == alreadyArchivedMessage {
		current, readErr := f.confirmRepository(ctx, repository)
		if readErr == nil && current.GetArchived() {
			return nil
		}
		return errors.Join(err, readErr)
	}
	if err != nil {
		return err
	}
	var answer gh.Repository
	if err := json.Unmarshal(body, &answer); err != nil {
		return err
	}
	if repositoryID(&answer) != repository.ID || !answer.GetArchived() {
		return errors.New("the answer does not show the repository as archived")
	}
	return nil
}

func (f *Forge) deleteRepository(ctx context.Context, repository forge.Repository) error {
	if !f.capabilities.DeleteRepository {
		return errors.ErrUnsupported
	}
	if err := f.confirmUnchanged(ctx, repository); err != nil {
		return err
	}
	path := repositoryPath(repository.Owner, repository.Name)
	request, err := f.client.NewRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	_, err = f.change(request, http.StatusNoContent)
	return err
}

func repositoryID(detail *gh.Repository) forge.RepositoryID {
	if detail.ID == nil {
		return ""
	}
	return forge.RepositoryID(strconv.FormatInt(*detail.ID, 10))
}

func (f *Forge) confirmRepository(ctx context.Context, expected forge.Repository) (*gh.Repository, error) {
	if expected.ID == "" || !strings.EqualFold(expected.Owner, f.account) {
		return nil, fmt.Errorf("refusing a repository without an ID or not owned by %s", f.account)
	}
	detail, err := f.getRepository(ctx, expected.Owner, expected.Name)
	if err != nil {
		return nil, err
	}
	if repositoryID(detail) != expected.ID ||
		!strings.EqualFold(detail.GetOwner().GetLogin(), expected.Owner) ||
		!strings.EqualFold(detail.GetName(), expected.Name) {
		return nil, fmt.Errorf("the name now leads to repository %q (%s/%s), not %q",
			repositoryID(detail), detail.GetOwner().GetLogin(), detail.GetName(), expected.ID)
	}
	return detail, nil
}

func (f *Forge) confirmUnchanged(ctx context.Context, evaluated forge.Repository) error {
	if evaluated.Revision == "" {
		return errors.New("refusing a repository that was not inspected")
	}
	detail, err := f.confirmRepository(ctx, evaluated)
	if err != nil {
		return err
	}
	revision, err := repositoryRevision(detail)
	if err != nil {
		return err
	}
	if revision != evaluated.Revision {
		return forge.ErrRepositoryChanged
	}
	return nil
}

func (f *Forge) change(request *http.Request, want int) (body []byte, err error) {
	client := f.client.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	received := response.Body
	defer func() { err = errors.Join(err, received.Close()) }()
	if response.StatusCode != want {
		if err := gh.CheckResponse(response); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("unexpected status %d", response.StatusCode)
	}
	return io.ReadAll(response.Body)
}

func (f *Forge) updateRefs(ctx context.Context, input updateRefsInput) error {
	request, err := f.client.NewRequest(ctx, http.MethodPost, "graphql",
		updateRefsRequest{Query: updateRefsMutation, Variables: updateRefsVariables{Input: input}})
	if err != nil {
		return err
	}
	body, err := f.change(request, http.StatusOK)
	if err != nil {
		return err
	}
	var answer struct {
		Data struct {
			UpdateRefs *struct{} `json:"updateRefs"`
		} `json:"data"`
		Errors []graphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return err
	}
	if len(answer.Errors) > 0 {
		return fmt.Errorf("GraphQL: %s: %s", answer.Errors[0].Type, answer.Errors[0].Message)
	}
	if answer.Data.UpdateRefs == nil {
		return errors.New("GraphQL answer does not confirm the update")
	}
	return nil
}

func (f *Forge) branchTip(ctx context.Context, repository forge.Repository, branch string) (string, error) {
	segments := strings.Split(branch, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	path := repositoryPath(repository.Owner, repository.Name) + "/git/ref/heads/" + strings.Join(segments, "/")
	var ref gh.Reference
	err := f.getOne(ctx, path, func(body []byte) error {
		return json.Unmarshal(body, &ref)
	})
	if err != nil {
		return "", err
	}
	if ref.GetRef() != branchRefPrefix+branch || ref.GetObject().GetSHA() == "" {
		return "", fmt.Errorf("answer for ref of branch %q is incomplete", branch)
	}
	return ref.GetObject().GetSHA(), nil
}
