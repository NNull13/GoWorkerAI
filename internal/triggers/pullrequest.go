package triggers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PullRequestSource is the manifest name of the GitHub pull request trigger source.
const PullRequestSource = "pull_request"

// PullRequests polls the open pull requests of a repository that ask to go into
// a branch. It reports each one of a person with write access once: when it is
// opened or, unless drafts count, when it stops being a draft. It only reads,
// with the logged-in `gh` command line.
type PullRequests struct {
	repository, branch string
	drafts             bool
	api                GitHubAPI
}

// NewPullRequests validates the repository ("owner/name"). The caller checks
// that branch is a valid name.
func NewPullRequests(repository, branch string, drafts bool) (*PullRequests, error) {
	if err := checkRepository(repository); err != nil {
		return nil, err
	}
	return &PullRequests{repository: repository, branch: branch, drafts: drafts, api: noGitHubAPI}, nil
}

// SourceKey identifies the repository and branch, so changing either restarts
// the trigger from the moment of publication.
func (p *PullRequests) SourceKey() string {
	return PullRequestSource + "/" + p.repository + "/" + p.branch
}

// WithAPI returns a copy that reads through api.
func (p *PullRequests) WithAPI(api GitHubAPI) *PullRequests {
	copied := *p
	if copied.api = api; api == nil {
		copied.api = noGitHubAPI
	}
	return &copied
}

// Fields returns representative values for validating input templates.
func (p *PullRequests) Fields() map[string]any {
	return map[string]any{
		"repository": p.repository, "number": 1, "title": "Example pull request", "body": "Example body",
		"url": "https://github.com/" + p.repository + "/pull/1", "author": "author",
		"branch": "feature", "base": p.branch, "commit": strings.Repeat("0", 40),
	}
}

type pullRequest struct {
	Number    int       `json:"number"`
	State     string    `json:"state"`
	Draft     bool      `json:"draft"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// moment places a pull request in time: when it counts, and its number for two
// in the same second. A cursor that only says when has the highest number, so
// what happened by then is behind it.
type moment struct {
	at     time.Time
	number int
}

func parseMoment(text string) (moment, error) {
	when, number, numbered := strings.Cut(text, "/")
	at, err := time.Parse(time.RFC3339, when)
	m := moment{at: at.UTC(), number: int(^uint(0) >> 1)}
	if err == nil && numbered {
		m.number, err = strconv.Atoi(number)
	}
	if err != nil {
		return moment{}, fmt.Errorf("parse pull request cursor: %w", err)
	}
	return m, nil
}

func (m moment) String() string {
	return m.at.UTC().Format(time.RFC3339) + "/" + strconv.Itoa(m.number)
}

func (m moment) compare(other moment) int {
	return cmp.Or(m.at.Compare(other.at), cmp.Compare(m.number, other.number))
}

// Poll returns the oldest pull request that counts after cursor: the key of the
// last one, or a time. Without one, the cursor moves to the last change seen.
func (p *PullRequests) Poll(ctx context.Context, cursor string, _ time.Time) (Poll, error) {
	after, err := parseMoment(cursor)
	if err != nil {
		return Poll{}, err
	}
	changed, err := p.changedSince(ctx, after.at)
	if err != nil {
		return Poll{}, err
	}
	type candidate struct {
		moment
		pullRequest
	}
	var candidates []candidate
	var ready map[int]time.Time
	last := after.at
	for _, pr := range changed {
		if pr.UpdatedAt.After(last) {
			last = pr.UpdatedAt
		}
		if pr.Draft && !p.drafts {
			continue
		}
		at := moment{pr.CreatedAt, pr.Number}
		if at.compare(after) <= 0 && !p.drafts {
			// It may have been a draft until now.
			if ready == nil {
				if ready, err = p.readySince(ctx, after.at); err != nil {
					return Poll{}, err
				}
			}
			at.at = ready[pr.Number]
		}
		if at.compare(after) > 0 {
			candidates = append(candidates, candidate{at, pr})
		}
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return a.compare(b.moment) })
	trusted := make(map[string]bool)
	for _, c := range candidates {
		ok, err := canWrite(ctx, p.api, p.repository, c.User.Login, trusted)
		if err != nil {
			return Poll{}, err
		}
		if ok {
			return Poll{Item: p.item(c.pullRequest, c.moment)}, nil
		}
	}
	if last.After(after.at) {
		return Poll{Cursor: last.UTC().Format(time.RFC3339)}, nil
	}
	return Poll{}, nil
}

// Resolve reads the pull request of a pending key again and checks that it
// still counts, so one that was closed while it waited for a limit is dropped.
func (p *PullRequests) Resolve(ctx context.Context, key, _ string) (Item, error) {
	at, err := parseMoment(key)
	if err != nil {
		return Item{}, err
	}
	body, err := p.api(ctx, "repos/"+p.repository+"/pulls/"+strconv.Itoa(at.number))
	if err != nil {
		return Item{}, fmt.Errorf("read pull request: %w", err)
	}
	var pr pullRequest
	if err := json.Unmarshal(body, &pr); err != nil {
		return Item{}, errors.New("pull request is not valid JSON")
	}
	if pr.Number != at.number || pr.State != "open" || pr.Base.Ref != p.branch || pr.Draft && !p.drafts {
		return Item{}, errors.New("pull request no longer qualifies")
	}
	ok, err := canWrite(ctx, p.api, p.repository, pr.User.Login, map[string]bool{})
	if err != nil {
		return Item{}, err
	}
	if !ok {
		return Item{}, errors.New("pull request author is not a collaborator")
	}
	return p.item(pr, at), nil
}

// Recent returns the open pull requests that changed last.
func (p *PullRequests) Recent(ctx context.Context) ([]Item, error) {
	open, err := p.list(ctx, 1)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, MaxRecent)
	trusted := make(map[string]bool)
	for _, pr := range open[:min(len(open), MaxRecent)] {
		item := p.item(pr, moment{pr.CreatedAt, pr.Number})
		if pr.Draft && !p.drafts {
			item.Refused = RefusedDraft
		} else if ok, err := canWrite(ctx, p.api, p.repository, pr.User.Login, trusted); err != nil {
			return nil, err
		} else if !ok {
			item.Refused = RefusedAuthor
		}
		items = append(items, item)
	}
	return items, nil
}

func (p *PullRequests) item(pr pullRequest, at moment) Item {
	return Item{Key: at.String(), Title: pr.Title, By: pr.User.Login, At: at.at, Fields: map[string]any{
		"repository": p.repository, "number": pr.Number, "title": Trunc(githubMaxTitle, pr.Title), "body": Trunc(githubMaxBody, pr.Body),
		"url": pr.HTMLURL, "author": pr.User.Login, "branch": pr.Head.Ref, "base": pr.Base.Ref, "commit": pr.Head.SHA,
	}}
}

// changedSince lists the open pull requests with a change since a time, that included.
func (p *PullRequests) changedSince(ctx context.Context, since time.Time) ([]pullRequest, error) {
	var changed []pullRequest
	for page := 1; page <= githubMaxPages; page++ {
		batch, err := p.list(ctx, page)
		if err != nil {
			return nil, err
		}
		for _, pr := range batch {
			// They come last changed first.
			if pr.UpdatedAt.Before(since) {
				return changed, nil
			}
			changed = append(changed, pr)
		}
		if len(batch) < githubPageSize {
			break
		}
	}
	return changed, nil
}

func (p *PullRequests) list(ctx context.Context, page int) ([]pullRequest, error) {
	query := url.Values{
		"state": {"open"}, "base": {p.branch}, "sort": {"updated"}, "direction": {"desc"},
		"per_page": {strconv.Itoa(githubPageSize)}, "page": {strconv.Itoa(page)},
	}
	body, err := p.api(ctx, "repos/"+p.repository+"/pulls?"+query.Encode())
	if err != nil {
		return nil, fmt.Errorf("read pull requests: %w", err)
	}
	var batch []pullRequest
	if err := json.Unmarshal(body, &batch); err != nil {
		return nil, errors.New("pull requests are not valid JSON")
	}
	return batch, nil
}

// readySince says when each pull request last stopped being a draft since a time.
func (p *PullRequests) readySince(ctx context.Context, since time.Time) (map[int]time.Time, error) {
	ready := make(map[int]time.Time)
	for page := 1; page <= githubMaxPages; page++ {
		events, err := repositoryEvents(ctx, p.api, p.repository, page)
		if err != nil {
			return nil, err
		}
		for _, e := range events {
			// They come newest first.
			if e.CreatedAt.Before(since) {
				return ready, nil
			}
			if _, later := ready[e.Issue.Number]; e.Name == "ready_for_review" && !later {
				ready[e.Issue.Number] = e.CreatedAt
			}
		}
		if len(events) < githubPageSize {
			break
		}
	}
	return ready, nil
}
