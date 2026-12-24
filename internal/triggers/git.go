package triggers

import (
	"context"
	"errors"
	"strings"
	"time"
)

// GitSource is the manifest name of the source of commits on a branch.
const GitSource = "git"

const (
	// commitKeyLen keeps the key of a trigger item short with SHA-256 too.
	commitKeyLen     = 40
	maxCommitTitle   = 512
	maxCommitMessage = 16 << 10
	maxCommitAuthor  = 200
)

// Commit is a commit that reached the branch of a git trigger.
type Commit struct {
	Hash, Title, Message, Author string
	At                           time.Time
	// Files are the paths it changes, read only for conditions that need them.
	Files []string
}

// CommitLog returns the commits that reached the branch after the commit after,
// newest first, and the commit where they end: until, or the tip of the branch
// when until is empty. An empty after asks only for that commit.
type CommitLog func(ctx context.Context, after, until string) (end string, commits []Commit, err error)

// Git reports the commits that reach a local branch. Commits that arrive
// together make one item, named by the newest.
type Git struct {
	project, branch string
	conditions      Conditions
	log             CommitLog
}

// NewGit watches a branch of a project. Reading needs [Git.WithLog].
func NewGit(project, branch string) *Git {
	return &Git{project: project, branch: branch}
}

// Branch is the branch it watches.
func (g *Git) Branch() string { return g.branch }

// SourceKey identifies the branch, so changing it restarts the trigger from
// the commit the new one has.
func (g *Git) SourceKey() string { return GitSource + "/" + g.project + "/" + g.branch }

// WithLog returns a copy that reads through log.
func (g *Git) WithLog(log CommitLog) *Git {
	copied := *g
	copied.log = log
	return &copied
}

// WithConditions returns a copy whose items describe the newest commit that
// meets the conditions, if any does.
func (g *Git) WithConditions(c Conditions) *Git {
	copied := *g
	copied.conditions = c
	return &copied
}

// ReadsFiles reports whether the conditions need the files of each commit.
func (g *Git) ReadsFiles() bool { return g.conditions.reads(filesField) }

// Fields returns representative values for validating input templates.
func (g *Git) Fields() map[string]any {
	hash := strings.Repeat("0", commitKeyLen)
	fields := g.item(hash, []Commit{{Hash: hash, Title: "Example title", Message: "Example title", Author: "Author"}}).Fields
	delete(fields, filesField)
	return fields
}

// Poll reports the commits after cursor, the last commit handled. The first
// cursor is a time: the trigger then starts from the commit the branch has.
func (g *Git) Poll(ctx context.Context, cursor string, _ time.Time) (Poll, error) {
	if _, err := time.Parse(time.RFC3339, cursor); err == nil {
		cursor = ""
	}
	end, commits, err := g.log(ctx, cursor, "")
	if err != nil {
		return Poll{}, err
	}
	if len(commits) == 0 {
		return Poll{Cursor: commitKey(end)}, nil
	}
	return Poll{Item: g.item(cursor, commits)}, nil
}

// Resolve reads the commits from cursor to key again.
func (g *Git) Resolve(ctx context.Context, key, cursor string) (Item, error) {
	_, commits, err := g.log(ctx, cursor, key)
	if err != nil {
		return Item{}, err
	}
	if len(commits) == 0 {
		return Item{}, errors.New("the branch no longer has the commit")
	}
	return g.item(cursor, commits), nil
}

// Each returns an item per commit, newest first, as if each had arrived alone.
func (g *Git) Each(commits []Commit) []Item {
	items := make([]Item, len(commits))
	for i, c := range commits {
		previous := ""
		if i+1 < len(commits) {
			previous = commits[i+1].Hash
		}
		items[i] = g.item(previous, []Commit{c})
	}
	return items
}

func (g *Git) item(previous string, commits []Commit) Item {
	newest := commits[0]
	shown, fields := newest, newest.fields()
	for _, c := range commits {
		if candidate := c.fields(); g.conditions.Met(candidate) {
			shown, fields = c, candidate
			break
		}
	}
	fields["branch"], fields["commit"], fields["previous"], fields["count"] = g.branch, newest.Hash, previous, len(commits)
	return Item{Key: commitKey(newest.Hash), Fields: fields, Title: shown.Title, By: shown.Author, At: shown.At}
}

func (c Commit) fields() map[string]any {
	return map[string]any{
		"title": Trunc(maxCommitTitle, c.Title), "message": Trunc(maxCommitMessage, c.Message),
		"author": Trunc(maxCommitAuthor, c.Author), filesField: c.Files,
	}
}

func commitKey(hash string) string { return hash[:min(len(hash), commitKeyLen)] }
