package git

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

const (
	// keyLen keeps the key of a trigger item short with SHA-256 too.
	keyLen     = 40
	maxMessage = 16 << 10
	maxAuthor  = 200
)

// Commit is a commit that reached the branch of a git trigger.
type Commit struct {
	Hash, Title, Message, Author string
	At                           time.Time
	// Files are the paths it changes, read only for conditions that need them.
	Files []string
}

// Log returns the commits that reached the branch after the commit after,
// newest first, and the commit where they end: until, or the tip of the branch
// when until is empty. An empty after asks only for that commit.
type Log func(ctx context.Context, after, until string) (end string, commits []Commit, err error)

// Source reports the commits that reach a local branch. Commits that arrive
// together make one item, named by the newest.
type Source struct {
	project, branch string
	conditions      triggers.Conditions
	log             Log
}

// New watches a branch of a project. Reading needs [Source.WithLog].
func New(project, branch string) *Source {
	return &Source{project: project, branch: branch}
}

// SourceKey identifies the branch, so changing it restarts the trigger from
// the commit the new one has.
func (g *Source) SourceKey() string { return triggers.GitSource + "/" + g.project + "/" + g.branch }

// WithLog returns a copy that reads through log.
func (g *Source) WithLog(log Log) *Source {
	copied := *g
	copied.log = log
	return &copied
}

// WithConditions returns a copy whose items describe the newest commit that
// meets the conditions, if any does.
func (g *Source) WithConditions(c triggers.Conditions) *Source {
	copied := *g
	copied.conditions = c
	return &copied
}

// ReadsFiles reports whether the conditions need the files of each commit.
func (g *Source) ReadsFiles() bool { return g.conditions.Reads(triggers.FilesField) }

// Fields returns representative values for validating input templates.
func (g *Source) Fields() map[string]any {
	hash := strings.Repeat("0", keyLen)
	fields := g.item(hash, []Commit{{Hash: hash, Title: "Example title", Message: "Example title", Author: "Author"}}).Fields
	delete(fields, triggers.FilesField)
	return fields
}

// triggers.Poll reports the commits after cursor, the last commit handled. The first
// cursor is a time: the trigger then starts from the commit the branch has.
func (g *Source) Poll(ctx context.Context, cursor string, _ time.Time) (triggers.Poll, error) {
	if _, err := time.Parse(time.RFC3339, cursor); err == nil {
		cursor = ""
	}
	end, commits, err := g.log(ctx, cursor, "")
	if err != nil {
		return triggers.Poll{}, err
	}
	if len(commits) == 0 {
		return triggers.Poll{Cursor: commitKey(end)}, nil
	}
	return triggers.Poll{Item: g.item(cursor, commits)}, nil
}

// Resolve reads the commits from cursor to key again.
func (g *Source) Resolve(ctx context.Context, key, cursor string) (triggers.Item, error) {
	_, commits, err := g.log(ctx, cursor, key)
	if err != nil {
		return triggers.Item{}, err
	}
	if len(commits) == 0 {
		return triggers.Item{}, errors.New("the branch no longer has the commit")
	}
	return g.item(cursor, commits), nil
}

// Each returns an item per commit, newest first, as if each had arrived alone.
func (g *Source) Each(commits []Commit) []triggers.Item {
	items := make([]triggers.Item, len(commits))
	for i, c := range commits {
		previous := ""
		if i+1 < len(commits) {
			previous = commits[i+1].Hash
		}
		items[i] = g.item(previous, []Commit{c})
	}
	return items
}

func (g *Source) item(previous string, commits []Commit) triggers.Item {
	newest := commits[0]
	shown, fields := newest, newest.fields()
	for _, c := range commits {
		if candidate := c.fields(); g.conditions.Met(candidate) {
			shown, fields = c, candidate
			break
		}
	}
	fields["branch"], fields["commit"], fields["previous"], fields["count"] = g.branch, newest.Hash, previous, len(commits)
	return triggers.Item{Key: commitKey(newest.Hash), Fields: fields, Title: shown.Title, By: shown.Author, At: shown.At}
}

func (c Commit) fields() map[string]any {
	return map[string]any{
		"title": triggers.Trunc(triggers.MaxTitle, c.Title), "message": triggers.Trunc(maxMessage, c.Message),
		"author": triggers.Trunc(maxAuthor, c.Author), triggers.FilesField: c.Files,
	}
}

func commitKey(hash string) string { return hash[:min(len(hash), keyLen)] }
