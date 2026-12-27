//go:build unix

package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	gitworkspace "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestSkillsInstallAndEvidence(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "init", "-q")
	testGit(t, repo, "config", "user.name", "Test")
	testGit(t, repo, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "add", "tracked")
	testGit(t, repo, "commit", "-qm", "base")
	work := filepath.Join(root, "work")
	ws := gitworkspace.New()
	if _, err := ws.Ensure(t.Context(), repo, work, "", ""); err != nil {
		t.Fatal(err)
	}
	doc := []byte("---\nname: review\ndescription: Review\n---\nReview.\n")
	step := agents.Step{Workspace: work, LogPath: filepath.Join(root, "run.log"), Skills: []skills.Skill{{Name: "review", Description: "Review", Files: []skills.File{{Path: "SKILL.md", Data: doc}}}}}
	cleanup, err := installSkills(step)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(work, ".agents", "skills", "review", "SKILL.md")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if status := testGit(t, work, "status", "--porcelain"); status != "" {
		t.Fatalf("status: %s", status)
	}
	// Evidence must exclude skills even if the workspace no longer ignores them.
	if err := os.WriteFile(filepath.Join(work, ".git", "info", "exclude"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	base := testGit(t, work, "rev-parse", "HEAD")
	diff, err := ws.Evidence(t.Context(), repo, work, root, base)
	if err != nil || len(diff) != 0 {
		t.Fatalf("evidence %q: %v", diff, err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("skill remains: %v", err)
	}
	if status := testGit(t, work, "status", "--porcelain"); status != "" {
		t.Fatalf("status after cleanup: %s", status)
	}
}

func TestSkillsRunCleanup(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "init", "-q")
	doc := []byte("---\nname: review\ndescription: Review\n---\nReview.\n")
	step := agents.Step{Workspace: repo, LogPath: filepath.Join(root, "run.log"), Prompt: "p", Skills: []skills.Skill{{Name: "review", Description: "Review", Files: []skills.File{{Path: "SKILL.md", Data: doc}}}}}
	_, err := agent(t, "codex-ok").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".agents", "skills", "review")); !os.IsNotExist(err) {
		t.Fatalf("skill remains: %v", err)
	}
}

func TestSkillsRejectExistingAndSymlink(t *testing.T) {
	doc := []byte("---\nname: review\ndescription: Review\n---\nReview.\n")
	for _, link := range []bool{false, true} {
		t.Run(strconv.FormatBool(link), func(t *testing.T) {
			root := t.TempDir()
			work := filepath.Join(root, "work")
			if err := os.Mkdir(work, 0700); err != nil {
				t.Fatal(err)
			}
			if link {
				if err := os.Symlink(root, filepath.Join(work, ".agents")); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(filepath.Join(work, ".agents", "skills", "review"), 0700); err != nil {
				t.Fatal(err)
			}
			step := agents.Step{Workspace: work, LogPath: filepath.Join(root, "run.log"), Skills: []skills.Skill{{Name: "review", Description: "Review", Files: []skills.File{{Path: "SKILL.md", Data: doc}}}}}
			if _, err := installSkills(step); err == nil {
				t.Fatal("accepted existing skill or symlink")
			}
			if !link {
				if _, err := os.Stat(filepath.Join(work, ".agents", "skills", "review")); err != nil {
					t.Fatalf("removed existing skill: %v", err)
				}
			}
		})
	}
}

// The daemon removes the skills after the agent, outside its sandbox. An agent that puts a link in the
// place of their folder must not make it delete the files of another one.
func TestSkillsCleanupStaysInTheWorkspace(t *testing.T) {
	t.Parallel()
	for link, below := range map[string]string{".agents": "skills", ".agents/skills": ""} {
		t.Run(link, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			work, outside := filepath.Join(root, "work"), filepath.Join(root, "outside")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			doc := []byte("---\nname: review\ndescription: Review\n---\nReview.\n")
			step := agents.Step{Workspace: work, Skills: []skills.Skill{{Name: "review", Description: "Review", Files: []skills.File{{Path: "SKILL.md", Data: doc}}}}}
			cleanup, err := installSkills(step)
			if err != nil {
				t.Fatal(err)
			}
			mine := filepath.Join(outside, below, "review", "SKILL.md")
			if err := os.MkdirAll(filepath.Dir(mine), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mine, doc, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(work, link)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(work, link)); err != nil {
				t.Fatal(err)
			}
			if err := cleanup(); err == nil {
				t.Error("the cleanup did not report the link")
			}
			if _, err := os.Stat(mine); err != nil {
				t.Errorf("the cleanup reached outside the workspace: %v", err)
			}
		})
	}
}

// An agent that already took the folder away left nothing to do.
func TestSkillsCleanupWithoutTheFolder(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	doc := []byte("---\nname: review\ndescription: Review\n---\nReview.\n")
	cleanup, err := installSkills(agents.Step{Workspace: work, Skills: []skills.Skill{{Name: "review", Description: "Review", Files: []skills.File{{Path: "SKILL.md", Data: doc}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(work, ".agents")); err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Error(err)
	}
}
