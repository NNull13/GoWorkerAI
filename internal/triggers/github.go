package triggers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// GitHubSource is the manifest name of the GitHub issue trigger source.
const GitHubSource = "github"

const (
	githubPageSize = 100
	githubMaxPages = 10
	githubMaxBody  = 16 << 10
	githubMaxTitle = 512
	githubMaxLabel = 100
)

var (
	// ErrNotFound reports that GitHub answered 404 to a read.
	ErrNotFound = errors.New("github resource not found")

	githubRepository = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	githubLogin      = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// GitHubAPI reads one GitHub REST path, such as "repos/OWNER/REPO/issues/events",
// and returns the JSON body. It returns ErrNotFound for a 404.
type GitHubAPI func(ctx context.Context, path string) ([]byte, error)

// GitHub polls the label events of a repository and reports each time a
// collaborator with write access put the label on an open issue, which
// includes opening the issue with the label. It only reads; credentials come
// from the logged-in `gh` command line, never from the manifest.
type GitHub struct {
	repository string
	label      string
	api        GitHubAPI
}

// NewGitHub validates the repository ("owner/name") and label.
func NewGitHub(repository, label string) (*GitHub, error) {
	if err := checkRepository(repository); err != nil {
		return nil, err
	}
	if label == "" || len(label) > githubMaxLabel || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("label must be 1 to %d characters without control characters", githubMaxLabel)
	}
	return &GitHub{repository: repository, label: label, api: noGitHubAPI}, nil
}

func checkRepository(repository string) error {
	if !githubRepository.MatchString(repository) || strings.Contains(repository, "..") {
		return errors.New("repository must be OWNER/NAME")
	}
	return nil
}

func noGitHubAPI(context.Context, string) ([]byte, error) {
	return nil, errors.New("no GitHub reader is configured")
}

// SourceKey identifies the repository and label, so changing either restarts
// the trigger from the moment of publication.
func (g *GitHub) SourceKey() string {
	return GitHubSource + "/" + g.repository + "/" + g.label
}

// Fields returns representative values for validating input templates.
func (g *GitHub) Fields() map[string]any {
	return map[string]any{
		"repository": g.repository, "number": 1, "title": "Example issue", "body": "Example body",
		"url": "https://github.com/" + g.repository + "/issues/1", "author": "author", "actor": "maintainer",
	}
}

// WithAPI returns a copy that reads through api.
func (g *GitHub) WithAPI(api GitHubAPI) *GitHub {
	if api == nil {
		api = noGitHubAPI
	}
	copied := *g
	copied.api = api
	return &copied
}

type githubEvent struct {
	ID        int64     `json:"id"`
	Name      string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
	Actor     struct {
		Login string `json:"login"`
	} `json:"actor"`
	Label struct {
		Name string `json:"name"`
	} `json:"label"`
	Issue struct {
		Number      int             `json:"number"`
		State       string          `json:"state"`
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		HTMLURL     string          `json:"html_url"`
		PullRequest json.RawMessage `json:"pull_request"`
		User        struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"issue"`
}

// labeled reports whether the event put the configured label on an open issue.
func (g *GitHub) labeled(e githubEvent) bool {
	return e.Name == "labeled" && strings.EqualFold(e.Label.Name, g.label) && e.Issue.State == "open" &&
		e.Issue.Number > 0 && len(e.Issue.PullRequest) == 0
}

// Poll returns the oldest eligible event after cursor. The cursor is the ID
// of the last handled event, or the publication time before the first one.
// Events that do not qualify are passed over by returning a newer cursor.
func (g *GitHub) Poll(ctx context.Context, cursor string, _ time.Time) (Poll, error) {
	afterID, afterTime := int64(0), time.Time{}
	if id, err := strconv.ParseInt(cursor, 10, 64); err == nil {
		afterID = id
	} else if afterTime, err = time.Parse(time.RFC3339, cursor); err != nil {
		return Poll{}, fmt.Errorf("parse github cursor: %w", err)
	}
	fresh := func(e githubEvent) bool {
		return e.ID > afterID && (afterTime.IsZero() || e.CreatedAt.UTC().Truncate(time.Minute).After(afterTime.UTC().Truncate(time.Minute)))
	}
	var events []githubEvent
	for page := 1; page <= githubMaxPages; page++ {
		batch, err := repositoryEvents(ctx, g.api, g.repository, page)
		if err != nil {
			return Poll{}, err
		}
		reached := len(batch) < githubPageSize
		for _, e := range batch {
			if fresh(e) {
				events = append(events, e)
			} else {
				// Events come newest first, so older ones follow.
				reached = true
			}
		}
		if reached {
			break
		}
	}
	slices.SortFunc(events, func(a, b githubEvent) int { return cmpInt64(a.ID, b.ID) })
	trusted := make(map[string]bool)
	for _, e := range events {
		if !g.labeled(e) {
			continue
		}
		ok, err := canWrite(ctx, g.api, g.repository, e.Actor.Login, trusted)
		if err != nil {
			return Poll{}, err
		}
		if ok {
			return Poll{Item: g.item(e)}, nil
		}
	}
	if len(events) == 0 {
		return Poll{}, nil
	}
	return Poll{Cursor: strconv.FormatInt(events[len(events)-1].ID, 10)}, nil
}

// Resolve reads the event of a pending key again and checks it still
// qualifies, so an issue closed or a collaborator removed while the item waited
// for a limit is dropped.
func (g *GitHub) Resolve(ctx context.Context, key, _ string) (Item, error) {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil || id <= 0 {
		return Item{}, errors.New("github event key is not an event ID")
	}
	body, err := g.api(ctx, "repos/"+g.repository+"/issues/events/"+key)
	if err != nil {
		return Item{}, fmt.Errorf("read github event: %w", err)
	}
	var e githubEvent
	if err := json.Unmarshal(body, &e); err != nil {
		return Item{}, errors.New("github event is not valid JSON")
	}
	if e.ID != id || !g.labeled(e) {
		return Item{}, errors.New("github event no longer qualifies")
	}
	ok, err := canWrite(ctx, g.api, g.repository, e.Actor.Login, map[string]bool{})
	if err != nil {
		return Item{}, err
	}
	if !ok {
		return Item{}, errors.New("github event actor is not a collaborator")
	}
	return g.item(e), nil
}

// Recent returns the last times that the label was put on something, newest
// first. It looks at the newest page of events.
func (g *GitHub) Recent(ctx context.Context) ([]Item, error) {
	events, err := repositoryEvents(ctx, g.api, g.repository, 1)
	if err != nil {
		return nil, err
	}
	var items []Item
	trusted := make(map[string]bool)
	for _, e := range events {
		if e.Name != "labeled" || !strings.EqualFold(e.Label.Name, g.label) || e.Issue.Number <= 0 {
			continue
		}
		item := g.item(e)
		if len(e.Issue.PullRequest) > 0 {
			item.Refused = RefusedPullRequest
		} else if e.Issue.State != "open" {
			item.Refused = RefusedClosedIssue
		} else if ok, err := canWrite(ctx, g.api, g.repository, e.Actor.Login, trusted); err != nil {
			return nil, err
		} else if !ok {
			item.Refused = RefusedActor
		}
		if items = append(items, item); len(items) == MaxRecent {
			break
		}
	}
	return items, nil
}

// repositoryEvents reads a page of what happened to issues and pull requests, newest first.
func repositoryEvents(ctx context.Context, api GitHubAPI, repository string, page int) ([]githubEvent, error) {
	query := url.Values{"per_page": {strconv.Itoa(githubPageSize)}, "page": {strconv.Itoa(page)}}
	body, err := api(ctx, "repos/"+repository+"/issues/events?"+query.Encode())
	if err != nil {
		return nil, fmt.Errorf("read github events: %w", err)
	}
	var events []githubEvent
	if err := json.Unmarshal(body, &events); err != nil {
		return nil, errors.New("github events are not valid JSON")
	}
	return events, nil
}

// canWrite reports whether login has write or admin permission. Results are
// cached in seen for one poll.
func canWrite(ctx context.Context, api GitHubAPI, repository, login string, seen map[string]bool) (bool, error) {
	if ok, done := seen[login]; done {
		return ok, nil
	}
	if !githubLogin.MatchString(login) {
		return false, nil
	}
	body, err := api(ctx, "repos/"+repository+"/collaborators/"+login+"/permission")
	if errors.Is(err, ErrNotFound) {
		seen[login] = false
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read github permission: %w", err)
	}
	var permission struct {
		Permission string `json:"permission"`
	}
	if err := json.Unmarshal(body, &permission); err != nil {
		return false, errors.New("github permission is not valid JSON")
	}
	ok := permission.Permission == "write" || permission.Permission == "admin"
	seen[login] = ok
	return ok, nil
}

func (g *GitHub) item(e githubEvent) Item {
	return Item{Key: strconv.FormatInt(e.ID, 10), Title: e.Issue.Title, By: e.Actor.Login, At: e.CreatedAt, Fields: map[string]any{
		"repository": g.repository, "number": e.Issue.Number,
		"title": Trunc(githubMaxTitle, e.Issue.Title), "body": Trunc(githubMaxBody, e.Issue.Body),
		"url": e.Issue.HTMLURL, "author": e.Issue.User.Login, "actor": e.Actor.Login,
	}}
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
