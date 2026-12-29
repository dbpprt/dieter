package reviewer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
)

// ValidateTarget is shared by the host tool and RPC. No user-supplied revision
// expression, shell command or absolute path ever goes to Git.
func ValidateTarget(t model.CodeReviewTarget) error {
	data, _ := json.Marshal(t)
	if len(data) > 6<<10 || len(t.Paths) > 64 {
		return fault.Invalidf("review targets are limited to 64 paths and 6 KiB")
	}
	for _, p := range t.Paths {
		if !validPath(strings.TrimSuffix(p, "/")) {
			return fault.Invalidf("use literal repository-relative review paths: %q", p)
		}
	}
	if t.Worktree != "" && (t.Kind != "working" || !validPath(t.Worktree)) {
		return fault.Invalidf("worktree must be a relative linked worktree for a working review")
	}
	switch t.Kind {
	case "":
		if len(t.Paths) > 0 || t.Head != "" || t.Base != "" {
			return fault.Invalidf("choose a review target kind")
		}
	case "workspace":
		if t.Base != "" || t.Head != "" {
			return fault.Invalidf("workspace uses the card's base and head")
		}
	case "working":
		if t.Head != "" {
			return fault.Invalidf("working uses the selected checkout's HEAD")
		}
	case "commit":
		if t.Head == "" || t.Base != "" {
			return fault.Invalidf("commit requires a head and uses its first parent")
		}
	case "branch":
		if t.Head == "" || t.Base == "" {
			return fault.Invalidf("branch requires a base and head")
		}
	default:
		return fault.Invalidf("choose workspace, working, commit or branch")
	}
	for _, ref := range []string{t.Head, t.Base} {
		if ref != "" && (!validPath(ref) || strings.ContainsAny(ref, " ~^:?*[") || strings.Contains(ref, "@{") || strings.Contains(ref, "..") || strings.HasPrefix(ref, "-")) {
			return fault.Invalidf("use a commit ID, HEAD or branch name: %q", ref)
		}
	}
	return nil
}

func validPath(p string) bool {
	return len(p) <= 1024 && p != "." && filepath.IsLocal(p) && filepath.Clean(p) == p &&
		!strings.Contains(p, "\\") && strings.IndexFunc(p, unicode.IsControl) < 0 && !slices.Contains(strings.Split(p, "/"), ".git")
}

var objectName = regexp.MustCompile("^[0-9a-fA-F]{7,64}$")

// Resolve only actual commits, branch heads and remote-tracking branches.
// Never use Git's implicit preference between ambiguous short names.
func resolveCommit(ctx context.Context, dir, ref string) (string, error) {
	var found []string
	if ref == "HEAD" || objectName.MatchString(ref) {
		if id, err := gitOutput(ctx, dir, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}"); err == nil && (ref == "HEAD" || strings.HasPrefix(id, strings.ToLower(ref))) {
			found = append(found, id)
		}
	}
	if ref != "HEAD" {
		refs := []string{"refs/heads/" + ref, "refs/remotes/" + ref}
		if strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/remotes/") {
			refs = []string{ref}
		}
		for _, name := range refs {
			id, err := gitOutput(ctx, dir, nil, "show-ref", "--verify", "--hash", name)
			if err == nil {
				found = append(found, id)
			}
		}
	}
	if len(found) != 1 {
		return "", fault.Invalidf("missing or ambiguous review ref %q on this machine; use an exact commit ID", ref)
	}
	return found[0], nil
}

func linkedTrees(ctx context.Context, dir, home string) ([]string, error) {
	list, err := git(ctx, dir, nil, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	var trees []string
	for field := range strings.SplitSeq(string(list), "\x00") {
		p, ok := strings.CutPrefix(field, "worktree ")
		if !ok || p == dir || (home != "" && (p == home || strings.HasPrefix(p, home+string(filepath.Separator)))) {
			continue
		}
		rel, err := filepath.Rel(dir, p)
		if err == nil && validPath(rel) {
			trees = append(trees, rel)
		}
	}
	return trees, nil
}

func linkedRoot(ctx context.Context, dir, rel string, trees []string) (string, error) {
	if !slices.Contains(trees, rel) {
		return "", fault.Invalidf("choose a linked Git worktree under this workspace; use paths for a subdirectory")
	}
	p := filepath.Join(dir, rel)
	real, err := filepath.EvalSymlinks(p)
	if err != nil || p != real {
		return "", fault.Invalidf("the review worktree moved or uses a symlink")
	}
	top, err := gitOutput(ctx, p, nil, "rev-parse", "--show-toplevel")
	if err != nil || top != p {
		return "", fault.Invalidf("the selected worktree is no longer available")
	}
	common, err := gitOutput(ctx, dir, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	other, err := gitOutput(ctx, p, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || common != other {
		return "", fault.Invalidf("the worktree belongs to another repository")
	}
	return p, nil
}

func comparisonBase(ctx context.Context, w model.Workspace, t model.CodeReviewTarget, dir, head string) (string, error) {
	if t.Kind == "commit" {
		// Read actual parent headers so shallow history cannot look like a root.
		raw, err := gitOutput(ctx, dir, nil, "cat-file", "commit", head)
		if err != nil {
			return "", err
		}
		for line := range strings.SplitSeq(raw, "\n") {
			if line == "" {
				break
			}
			if parent, ok := strings.CutPrefix(line, "parent "); ok {
				return parent, nil
			}
		}
		return EmptyTree, nil
	}
	if t.Base != "" {
		if head == "" {
			return "", fault.Invalidf("an unborn branch has no common base")
		}
		base, err := resolveCommit(ctx, dir, t.Base)
		if err != nil {
			return "", err
		}
		return MergeBase(ctx, dir, base, head)
	}
	if t.Kind == "workspace" && w.Mode == model.WorkspaceModeWorktree {
		// A managed orphan has no original base, even after another tree's first commit.
		if w.BaseSHA == "" && w.CurrentBaseSHA == "" {
			return EmptyTree, nil
		}
		base := w.CurrentBaseSHA
		if base == "" {
			base = w.BaseSHA
		}
		from, err := MergeBase(ctx, dir, base, head)
		if w.BaseSHA == "" && exitOne(err) {
			return EmptyTree, nil
		}
		return from, err
	}
	return MergeBase(ctx, dir, "", head)
}

func digest(values ...any) string {
	data, _ := json.Marshal(values)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Selection owns the temporary index, and after Checkout, the detached tree.
type Selection struct {
	Snapshot
	Change Change
	Scope  *model.CodeReviewScope
}

// Select resolves a target once. A zero budget is a preview and needs no checkout.
func Select(ctx context.Context, w model.Workspace, root, home string, t model.CodeReviewTarget, ignore []string, budget int) (_ Selection, err error) {
	if err = ValidateTarget(t); err != nil {
		return Selection{}, err
	}
	implicit := t.Kind == ""
	if implicit {
		t.Kind = "workspace"
	}
	t.Paths = slices.Clone(t.Paths)
	for i, p := range t.Paths {
		t.Paths[i] = strings.TrimSuffix(p, "/")
	}
	slices.Sort(t.Paths)
	t.Paths = slices.Compact(t.Paths)
	scope := &model.CodeReviewScope{Target: t}
	dir, err := filepath.EvalSymlinks(w.Path)
	if err != nil {
		return Selection{}, err
	}
	assigned := dir
	if t.Worktree != "" || (budget == 0 && t.Head == "") {
		trees, err := linkedTrees(ctx, dir, home)
		if err != nil {
			return Selection{}, err
		}
		size := 0
		for _, tree := range trees {
			size += len(tree)
			if size > 4096 || len(scope.Worktrees) == 12 {
				break
			}
			scope.Worktrees = append(scope.Worktrees, tree)
		}
		if t.Worktree != "" {
			dir, err = linkedRoot(ctx, assigned, t.Worktree, trees)
			if err != nil {
				return Selection{}, err
			}
		}
	}
	commit := ""
	if t.Head != "" {
		commit, err = resolveCommit(ctx, dir, t.Head)
		if err != nil {
			return Selection{}, err
		}
	} else {
		scope.Branch, _ = gitOutput(ctx, dir, nil, "symbolic-ref", "-q", "--short", "HEAD")
	}
	snap, err := capture(ctx, dir, root, commit)
	if err != nil {
		return Selection{}, err
	}
	defer func() {
		if err != nil {
			snap.Close()
		}
	}()
	if (t.Worktree != "" || w.Mode == model.WorkspaceModeWorktree) && snap.repo != dir {
		return Selection{}, fault.FailedPreconditionf("the review worktree has moved")
	}
	if commit == "" {
		head, headErr := workingHead(ctx, dir)
		branch, _ := gitOutput(ctx, dir, nil, "symbolic-ref", "-q", "--short", "HEAD")
		if headErr != nil || head != snap.Head || branch != scope.Branch {
			return Selection{}, fault.FailedPreconditionf("the checkout moved during capture; preview again")
		}
		if t.Worktree != "" {
			trees, treeErr := linkedTrees(ctx, assigned, home)
			if treeErr != nil {
				return Selection{}, treeErr
			}
			if _, err = linkedRoot(ctx, assigned, t.Worktree, trees); err != nil {
				return Selection{}, err
			}
		}
	}
	from, err := comparisonBase(ctx, w, t, dir, snap.Head)
	if err != nil {
		return Selection{}, err
	}
	change, err := ReadChange(ctx, dir, from, snap.Tree, ignore, budget, t.Paths...)
	if err != nil {
		return Selection{}, err
	}
	if commit == "" && len(t.Paths) > 0 {
		if err = snap.restrict(ctx, t.Paths, change.Files); err != nil {
			return Selection{}, err
		}
	}
	change.Tree = snap.Tree
	scope.HeadSHA = snap.Head
	scope.Available, scope.Ignored, scope.Unmatched = change.Available, len(change.Ignored), change.Unmatched
	scope.Live = commit == "" && t.Worktree == "" && from == snap.Head
	switch {
	case implicit && w.Mode == model.WorkspaceModeProject:
		scope.Reason = "needs_target"
	case len(change.Files) > 0:
	case change.MatchedIgnored > 0:
		scope.Reason = "all_ignored"
	case len(t.Paths) > 0:
		scope.Reason = "no_matching_paths"
	default:
		scope.Reason = "clean"
	}
	total := 0
	for _, file := range change.Files {
		total += len(file.Path)
		if total > 4096 || len(scope.Files) >= 40 {
			break
		}
		scope.Files = append(scope.Files, file.Path)
	}
	scope.Series = digest(dir, w.CheckoutID, t, scope.Branch, from, ignore)
	scope.Revision = digest(scope.Series, snap.Head, snap.Tree)
	scope.Label = selectionLabel(scope, from, len(change.Files))
	return Selection{Snapshot: snap, Change: change, Scope: scope}, nil
}

// Restore unrelated dirty paths to HEAD in the private index. The selected
// comparison still includes both sides of renames, even across directories.
func (s *Snapshot) restrict(ctx context.Context, paths []string, selected []File) error {
	head := s.Head
	if head == "" {
		head = EmptyTree
	}
	data, err := git(ctx, s.repo, nil, nil, "diff", "--numstat", "-z", "--find-renames", "--no-ext-diff", head, s.Tree)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, f := range selected {
		keep[f.Path] = true
		if f.OldPath != "" {
			keep[f.OldPath] = true
		}
	}
	var reset strings.Builder
	for _, f := range parseNumstat(data) {
		if keep[f.Path] || keep[f.OldPath] || slices.ContainsFunc(paths, func(p string) bool { return matchesPath(f, p) }) {
			continue
		}
		reset.WriteString(f.Path + "\x00")
		if f.OldPath != "" {
			reset.WriteString(f.OldPath + "\x00")
		}
	}
	if reset.Len() == 0 {
		return nil
	}
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(s.root, "index")}
	if _, err = git(ctx, s.repo, index, strings.NewReader(reset.String()), "--literal-pathspecs", "restore", "--staged", "--source="+head, "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return err
	}
	s.Tree, err = gitOutput(ctx, s.repo, index, "write-tree")
	return err
}

func shortSHA(id string) string {
	if id == EmptyTree || id == "" {
		return "empty tree"
	}
	return id[:min(len(id), 10)]
}

func selectionLabel(scope *model.CodeReviewScope, from string, count int) string {
	t := scope.Target
	name := scope.Branch
	if name == "" {
		name = "detached"
	}
	if t.Worktree != "" {
		name = t.Worktree + " · " + name
	}
	span := shortSHA(from) + " → " + shortSHA(scope.HeadSHA)
	switch t.Kind {
	case "commit":
		name = "Commit (first parent) · " + span
	case "branch":
		name = t.Base + "…" + t.Head + " · " + span
	default:
		if from == scope.HeadSHA || scope.HeadSHA == "" {
			name += " · Uncommitted at " + shortSHA(scope.HeadSHA)
		} else {
			name += " · " + span + " + local edits"
		}
	}
	return fmt.Sprintf("%s · %d of %d files · %d ignored", name, count, scope.Available, scope.Ignored)
}

// Comparable prevents a rewritten branch or different scope from closing findings.
func (s Selection) Comparable(ctx context.Context, prior *model.CodeReviewScope) bool {
	if prior == nil || prior.Series != s.Scope.Series {
		return false
	}
	if prior.HeadSHA == s.Head {
		return true
	}
	if s.Scope.Target.Kind == "commit" || prior.HeadSHA == "" || s.Head == "" {
		return false
	}
	_, err := git(ctx, s.repo, nil, nil, "merge-base", "--is-ancestor", prior.HeadSHA, s.Head)
	return err == nil
}
