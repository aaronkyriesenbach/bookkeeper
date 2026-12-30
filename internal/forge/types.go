package forge

import "time"

type RepositoryID string

type Visibility string

const (
	VisibilityPublic   Visibility = "public"
	VisibilityPrivate  Visibility = "private"
	VisibilityInternal Visibility = "internal"
)

const (
	RepositoryFileName       = "bookkeeper.yaml"
	HiddenRepositoryFileName = ".bookkeeper.yaml"
)

type Actor struct {
	Login string
	IsBot bool
}

type Event struct {
	Actor Actor
	At    time.Time
}

type Repository struct {
	ID            RepositoryID
	Owner         string
	Name          string
	Visibility    Visibility
	Fork          bool
	Upstream      *Upstream
	Archived      bool
	DefaultBranch string
	Topics        []string
	CreatedAt     time.Time
	Creator       *Actor
	ForkCount     *int
	Revision      string
}

type Upstream struct {
	Owner         string
	Name          string
	DefaultBranch string
}

type Branch struct {
	Name                string
	Tip                 string
	HeadAuthor          Actor
	HeadAuthoredAt      time.Time
	Pushes              []Event
	Creations           []Event
	Default             bool
	Protected           bool
	OpenPullRequestHead bool
	OpenPullRequestBase bool
	Merged              MergeStatus
}

type MergeStatus struct {
	ContainedInDefault                         bool
	HeadOfPullRequestMergedIntoDefault         bool
	HeadOfPullRequestMergedIntoUpstreamDefault bool
}

type RepositoryFile struct {
	Name    string
	Content []byte
}

type Snapshot struct {
	Repository                Repository
	Branches                  []Branch
	OpenPullRequests          int
	IssueAndPullRequestEvents []Event
	DeletedBranchEvents       []Event
	Files                     []RepositoryFile
	UpstreamFiles             []RepositoryFile
}

type Capabilities struct {
	DeleteBranch      bool
	ArchiveRepository bool
	DeleteRepository  bool
}
