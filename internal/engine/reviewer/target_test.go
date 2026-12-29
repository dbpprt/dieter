package reviewer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/testkit"
)

func selectProject(t *testing.T, repo string, target model.CodeReviewTarget, budget int) Selection {
	t.Helper()
	w := model.Workspace{Path: repo, Mode: model.WorkspaceModeProject}
	s, err := Select(t.Context(), w, filepath.Join(t.TempDir(), "review"), t.TempDir(), target, nil, budget)
	if err != nil {
		t.Fatal(err)
	}
	if budget > 0 {
		if err := s.Checkout(t.Context()); err != nil {
			s.Close()
			t.Fatal(err)
		}
	}
	t.Cleanup(s.Close)
	return s
}

func TestReviewPinnedTargetsIgnoreTheActiveCheckout(t *testing.T) {
	t.Parallel()
	repo := testkit.GitRepo(t)
	run := func(args ...string) string { return testkit.RunGit(t, repo, args...) }
	root := run("rev-parse", "HEAD")
	run("switch", "-c", "stack/parent")
	write(t, repo, "parent", "shared\n")
	run("add", "parent")
	run("commit", "-m", "parent")
	parent := run("rev-parse", "HEAD")
	run("switch", "-c", "stack/child")
	write(t, repo, "first", "included\n")
	run("add", "first")
	run("commit", "-m", "first")
	first := run("rev-parse", "HEAD")
	write(t, repo, "second", "included\n")
	run("add", "second")
	run("commit", "-m", "second")
	second := run("rev-parse", "HEAD")
	run("switch", "stack/parent")
	write(t, repo, "parent", "later\n")
	run("commit", "-am", "advance parent")
	write(t, repo, "second", "local edits\n")
	for _, tc := range []struct {
		target     model.CodeReviewTarget
		base, head string
		files      []string
	}{
		{model.CodeReviewTarget{Kind: "branch", Head: "stack/child", Base: "stack/parent"}, parent, second, []string{"first", "second"}},
		{model.CodeReviewTarget{Kind: "commit", Head: second[:10]}, first, second, []string{"second"}},
		{model.CodeReviewTarget{Kind: "commit", Head: root}, EmptyTree, root, []string{"README.md"}},
	} {
		selection := selectProject(t, repo, tc.target, 4096)
		s := selection.Scope
		if s.Live || s.HeadSHA != tc.head || selection.Commit != tc.head || selection.Change.Base != tc.base || !slices.Equal(s.Files, tc.files) || strings.Contains(selection.Change.Rendered, "local edits") {
			t.Fatalf("scope=%+v change=%+v", s, selection.Change)
		}
		if tc.head == second {
			data, err := os.ReadFile(filepath.Join(selection.Dir, "second"))
			if err != nil || string(data) != "included\n" {
				t.Fatalf("snapshot: %q, %v", data, err)
			}
		}
	}
	if run("status", "--porcelain") != "?? second" {
		t.Fatal("source changed")
	}
}

func TestReviewPathsAreLiteralAndProjectTheSnapshot(t *testing.T) {
	t.Parallel()
	repo := testkit.GitRepo(t)
	for _, p := range []string{"src/old file", "src/removed", "elsewhere"} {
		write(t, repo, p, p+"\n")
	}
	testkit.RunGit(t, repo, "add", ".")
	testkit.RunGit(t, repo, "commit", "-m", "base")
	testkit.RunGit(t, repo, "mv", "src/old file", "moved file")
	testkit.RunGit(t, repo, "rm", "src/removed", "elsewhere")
	write(t, repo, "src/new", "inside\n")
	write(t, repo, "src/more.pb.go", "generated\n")
	write(t, repo, "src2/new", "outside\n")
	write(t, repo, "README.md", "other change\n")
	write(t, repo, "[literal]", "literal\n")
	write(t, repo, "l", "another change\n")
	target := model.CodeReviewTarget{Kind: "working", Paths: []string{"src/", "src", "missing", "[literal]"}}
	before := testkit.RunGit(t, repo, "status", "--porcelain")
	preview := selectProject(t, repo, target, 0)
	write(t, repo, "l", "changed again\n")
	got := selectProject(t, repo, target, 4096)
	scope := got.Scope
	if !scope.Live || scope.Revision != preview.Scope.Revision || preview.Dir != "" || preview.Change.Rendered != "" || scope.Available != 8 || scope.Ignored != 1 || !slices.Equal(scope.Unmatched, []string{"missing"}) || !slices.Equal(scope.Files, []string{"[literal]", "moved file", "src/new", "src/removed"}) {
		t.Fatalf("scope=%+v preview=%+v", scope, preview.Scope)
	}
	for _, file := range got.Change.Files {
		if !file.Inlined {
			t.Fatalf("missing diff for %+v in %s", file, got.Change.Rendered)
		}
	}
	for _, p := range []string{"src/removed", "src/old file", "src2/new", "l"} {
		if _, err := os.Stat(filepath.Join(got.Dir, p)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s: %v", p, err)
		}
	}
	for p, want := range map[string]string{"elsewhere": "elsewhere\n", "moved file": "src/old file\n", "src/new": "inside\n", "[literal]": "literal\n", "README.md": testkit.RunGit(t, repo, "show", "HEAD:README.md") + "\n"} {
		if data, err := os.ReadFile(filepath.Join(got.Dir, p)); err != nil || string(data) != want {
			t.Fatalf("snapshot %s=%q, %v, want %q", p, data, err, want)
		}
	}
	if after := testkit.RunGit(t, repo, "status", "--porcelain"); before != after {
		t.Fatalf("checkout changed: %q to %q", before, after)
	}
	for p, reason := range map[string]string{"src/more.pb.go": "all_ignored", "src*": "no_matching_paths"} {
		s := selectProject(t, repo, model.CodeReviewTarget{Kind: "working", Paths: []string{p}}, 0)
		if s.Scope.Reason != reason || len(s.Scope.Files) != 0 {
			t.Fatalf("%s scope=%+v", p, s.Scope)
		}
	}
}

func TestReviewLinkedWorktreeContainsBranchAndPendingEdits(t *testing.T) {
	t.Parallel()
	repo := testkit.GitRepo(t)
	write(t, repo, ".gitignore", "tmp/\n")
	testkit.RunGit(t, repo, "add", ".gitignore")
	testkit.RunGit(t, repo, "commit", "-m", "ignore")
	tree := filepath.Join(repo, "tmp", "feature")
	testkit.RunGit(t, repo, "worktree", "add", "-b", "feature", tree)
	write(t, tree, "committed", "one\n")
	testkit.RunGit(t, tree, "add", "committed")
	testkit.RunGit(t, tree, "commit", "-m", "one")
	write(t, tree, "pending", "two\n")
	preview := selectProject(t, repo, model.CodeReviewTarget{}, 0)
	if preview.Scope.Reason != "needs_target" || len(preview.Scope.Files) != 0 || !slices.Equal(preview.Scope.Worktrees, []string{"tmp/feature"}) {
		t.Fatalf("preview=%+v", preview.Scope)
	}
	target := model.CodeReviewTarget{Kind: "working", Worktree: "tmp/feature", Base: "main"}
	got := selectProject(t, repo, target, 4096)
	if got.Scope.Live || got.Scope.Branch != "feature" || !slices.Equal(got.Scope.Files, []string{"committed", "pending"}) {
		t.Fatalf("scope=%+v", got.Scope)
	}
	got.Close()
	w := model.Workspace{Path: repo, Mode: model.WorkspaceModeProject}
	reject := func(tree, home string) {
		t.Helper()
		target.Worktree = tree
		s, err := Select(t.Context(), w, filepath.Join(t.TempDir(), "review"), home, target, nil, 0)
		if err == nil {
			s.Close()
			t.Fatalf("accepted worktree %q: %+v", tree, s.Scope)
		}
	}
	reject("tmp/feature", filepath.Join(repo, "tmp"))
	testkit.RunGit(t, repo, "clone", repo, "tmp/other")
	if err := os.Symlink(tree, filepath.Join(repo, "tmp", "alias")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"tmp/other", "tmp/alias", "tmp", "../elsewhere", tree} {
		reject(p, t.TempDir())
	}
	testkit.RunGit(t, repo, "worktree", "remove", "--force", tree)
	reject("tmp/feature", t.TempDir())
}

func TestInvalidReviewTargetsNeverFallBackToTheWholeRepository(t *testing.T) {
	t.Parallel()
	repo := testkit.GitRepo(t)
	w := model.Workspace{Path: repo, Mode: model.WorkspaceModeProject}
	for _, target := range []model.CodeReviewTarget{
		{Kind: "working", Paths: []string{"../outside"}}, {Kind: "working", Paths: []string{".git/config"}},
		{Kind: "working", Paths: []string{"/abs"}}, {Kind: "working", Paths: make([]string, 65)},
		{Kind: "commit", Head: "--help"}, {Kind: "commit", Head: "HEAD~1"}, {Kind: "commit", Head: "HEAD", Worktree: "nested"},
		{Kind: "branch", Base: "missing", Head: "HEAD"}, {Kind: "branch", Head: "main"}, {Kind: "working", Head: "main"},
	} {
		s, err := Select(t.Context(), w, filepath.Join(t.TempDir(), "review"), t.TempDir(), target, nil, 0)
		s.Close()
		if err == nil {
			t.Fatalf("accepted %+v", target)
		}
	}
}
