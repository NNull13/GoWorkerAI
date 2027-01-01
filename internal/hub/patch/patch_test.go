package patch

import (
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const modified = "diff --git a/internal/app/app.go b/internal/app/app.go\n--- a/internal/app/app.go\n+++ b/internal/app/app.go\n@@ -1 +1 @@\n-old\n+new\n"

func TestParse(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, diff  string
		wantPaths   []string
		wantDeleted []string
		wantAdded   int
		wantUnread  bool
	}{
		{"modified", modified, []string{"internal/app/app.go"}, nil, 1, false},
		{"deleted", "diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-gone\n", []string{"old.go"}, []string{"old.go"}, 0, false},
		{"renamed", "diff --git a/a.go b/b.go\nsimilarity index 100%\nrename from a.go\nrename to b.go\n", []string{"a.go", "b.go"}, []string{"a.go"}, 0, false},
		{"quoted", "diff --git \"a/sp ace.go\" \"b/sp ace.go\"\n--- \"a/sp ace.go\"\n+++ \"b/sp ace.go\"\n@@ -0,0 +1 @@\n+x\n", []string{"sp ace.go"}, nil, 1, false},
		{"directory named with a b/ part", "diff --git a/sub b/f.go b/sub b/f.go\n--- a/sub b/f.go\n+++ b/sub b/f.go\n@@ -1 +1 @@\n-a\n+b\n", []string{"sub b/f.go"}, nil, 1, false},
		{"added line that looks like a header", "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,1 @@\n-old\n+++ b/x\n", []string{"a.go"}, nil, 1, false},
		{"empty", "", nil, nil, 0, false},
		{"not a patch", "changed", nil, nil, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Parse([]byte(tt.diff))
			var deleted []string
			for _, f := range got.Files {
				if f.Deleted {
					deleted = append(deleted, f.Path)
				}
			}
			paths := got.Paths()
			if len(paths) == 0 {
				paths = nil
			}
			if !slices.Equal(paths, tt.wantPaths) || !slices.Equal(deleted, tt.wantDeleted) || got.Added != tt.wantAdded || got.Unread != tt.wantUnread {
				t.Fatalf("Parse = %+v, want paths %q deleted %q added %d unread %v", got, tt.wantPaths, tt.wantDeleted, tt.wantAdded, tt.wantUnread)
			}
		})
	}
}

func TestChangedFiles(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, diff string
		want       []workflows.ChangedFile
	}{
		{"added", "diff --git a/new.go b/new.go\nnew file mode 100644\n--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+a\n+b\n",
			[]workflows.ChangedFile{{Path: "new.go", Status: workflows.ChangeAdded, Added: 2}}},
		{"modified", modified,
			[]workflows.ChangedFile{{Path: "internal/app/app.go", Status: workflows.ChangeModified, Added: 1, Removed: 1}}},
		{"deleted", "diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-x\n-y\n",
			[]workflows.ChangedFile{{Path: "old.go", Status: workflows.ChangeDeleted, Removed: 2}}},
		{"renamed", "diff --git a/a.go b/b.go\nsimilarity index 90%\nrename from a.go\nrename to b.go\n--- a/a.go\n+++ b/b.go\n@@ -1 +1 @@\n-old\n+new\n",
			[]workflows.ChangedFile{{Path: "b.go", Status: workflows.ChangeRenamed, From: "a.go", Added: 1, Removed: 1}}},
		{"quoted path", "diff --git \"a/sp ace.go\" \"b/sp ace.go\"\nnew file mode 100644\n--- /dev/null\n+++ \"b/sp ace.go\"\n@@ -0,0 +1 @@\n+x\n",
			[]workflows.ChangedFile{{Path: "sp ace.go", Status: workflows.ChangeAdded, Added: 1}}},
		{"empty", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := Parse([]byte(tt.diff)).ChangedFiles(); !slices.Equal(got, tt.want) {
				t.Fatalf("ChangedFiles = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestOmitsBinary(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, diff string
		want       bool
	}{
		{"nothing", "", false},
		{"named", "diff --git a/v b/v\nindex 0..1\nBinary files /dev/null and b/v differ\n", true},
		{"held", "diff --git a/v b/v\nGIT binary patch\nliteral 3\n", false},
		{"text that says so", "diff --git a/t b/t\n@@ -0,0 +1 @@\n+Binary files a and b differ\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := OmitsBinary([]byte(tt.diff)); got != tt.want {
				t.Errorf("OmitsBinary = %t, want %t", got, tt.want)
			}
		})
	}
}
