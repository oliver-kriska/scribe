package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestProjectScopeAllowed pins the session-mining scope guard: the
// ccrider lane must honor the same ignore-list + sources filter as project
// discovery, so a session from an ignored or source-excluded project can't
// leak into a scoped KB. Regression guard for the gap where preFilterSessions
// only deferred KNOWN-but-pending projects and let entry==nil sail through.
func TestProjectScopeAllowed(t *testing.T) {
	const (
		allowed = "/Users/o/Projects/enaia"
		other   = "/Users/o/Projects/donat"
	)
	scoped := &ScribeConfig{Sources: SourcesConfig{Include: []string{"/Users/o/Projects/enaia"}}}
	excluded := &ScribeConfig{Sources: SourcesConfig{Exclude: []string{"/Users/o/Projects/donat"}}}
	openCfg := &ScribeConfig{} // no filters = allow all
	ignoring := &Manifest{IgnoredPaths: []string{other}}

	cases := []struct {
		name        string
		cfg         *ScribeConfig
		manifest    *Manifest
		projectPath string
		want        bool
	}{
		{"empty path passes (no provenance)", scoped, nil, "", true},
		{"in sources.include", scoped, nil, allowed, true},
		{"not in sources.include dropped", scoped, nil, other, false},
		{"in sources.exclude dropped", excluded, nil, other, false},
		{"ignored path dropped even when sources allow all", openCfg, ignoring, other, false},
		{"allowed-but-undiscovered passes (open config, not ignored)", openCfg, &Manifest{}, allowed, true},
		{"nil cfg fails open", nil, nil, allowed, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := projectScopeAllowed(tc.cfg, tc.manifest, tc.projectPath); got != tc.want {
				t.Errorf("projectScopeAllowed(%q) = %v, want %v", tc.projectPath, got, tc.want)
			}
		})
	}
}

// commitTestRepo gives a fixture repo the one commit `git worktree add`
// needs.
func commitTestRepo(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# proj\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "init")
}

// Ignoring a project covers every folder of that checkout, not only its
// root: ignored_paths is matched exactly, so a session run in a live
// worktree of the ignored repo, or in one of its subfolders, used to be
// mined. git names the checkout, so a separate repo that only sits inside
// the ignored folder is still judged on its own.
func TestSessionDropReason_IgnoredCheckout(t *testing.T) {
	root := sessionsTestKB(t, "")
	ignoredRepo := initTestGitRepo(t, "Scope Tester")
	commitTestRepo(t, ignoredRepo)
	nestedWorktree := filepath.Join(ignoredRepo, ".claude", "worktrees", "feature-x")
	gitRun(t, ignoredRepo, "worktree", "add", "-q", "-b", "feature-x", nestedWorktree)
	siblingWorktree := filepath.Join(t.TempDir(), "projects", "proj-feature-y")
	gitRun(t, ignoredRepo, "worktree", "add", "-q", "-b", "feature-y", siblingWorktree)
	enrolledWorktree := filepath.Join(t.TempDir(), "projects", "proj-enrolled")
	gitRun(t, ignoredRepo, "worktree", "add", "-q", "-b", "enrolled", enrolledWorktree)
	subfolder := filepath.Join(ignoredRepo, "pkg", "api")
	worktreeSubfolder := filepath.Join(siblingWorktree, "docs")
	nestedRepo := filepath.Join(ignoredRepo, "vendor", "other")
	for _, dir := range []string{subfolder, worktreeSubfolder, nestedRepo} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, nestedRepo, "init", "-q")

	// A plain subfolder of the ignored repo, enrolled on its own.
	enrolledSubfolder := filepath.Join(ignoredRepo, "packages", "app")
	// A symlink elsewhere that points into the ignored repo.
	symlinked := filepath.Join(t.TempDir(), "projects", "api-link")
	for _, dir := range []string{filepath.Join(enrolledSubfolder, "src"), filepath.Dir(symlinked)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(subfolder, symlinked); err != nil {
		t.Fatal(err)
	}
	// Symlinks are judged by where they point, not by what sits above
	// the link: one under an enrolled folder that points into the ignored
	// repo, and one that points into the project enrolled inside it.
	approvedDir := filepath.Join(t.TempDir(), "projects", "approved")
	linkIntoIgnored := filepath.Join(approvedDir, "links", "api")
	linkIntoEnrolled := filepath.Join(t.TempDir(), "projects", "app-src-link")
	for _, dir := range []string{filepath.Dir(linkIntoIgnored), filepath.Dir(linkIntoEnrolled)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(subfolder, linkIntoIgnored); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(enrolledSubfolder, "src"), linkIntoEnrolled); err != nil {
		t.Fatal(err)
	}

	keptRepo := initTestGitRepo(t, "Scope Tester")
	commitTestRepo(t, keptRepo)
	keptWorktree := filepath.Join(t.TempDir(), "projects", "kept-feature")
	gitRun(t, keptRepo, "worktree", "add", "-q", "-b", "kept-feature", keptWorktree)
	// A worktree of the kept repo that is ignored on its own.
	ignoredWorktree := filepath.Join(t.TempDir(), "projects", "kept-ignored")
	gitRun(t, keptRepo, "worktree", "add", "-q", "-b", "kept-ignored", ignoredWorktree)
	if err := os.MkdirAll(filepath.Join(ignoredWorktree, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeKBFile(t, root, "scripts/projects.json", `{"ignored_paths": [`+jsonQuote(ignoredRepo)+`, `+jsonQuote(ignoredWorktree)+`], "projects": {`+
		`"enrolled": {"path": `+jsonQuote(enrolledWorktree)+`, "status": "approved"},`+
		`"approved": {"path": `+jsonQuote(approvedDir)+`, "status": "approved"},`+
		// The worktree ignored on its own is still listed on its repo's
		// entry, as it is when it was folded there before the ignore.
		`"kept": {"path": `+jsonQuote(keptRepo)+`, "status": "approved", "worktrees": [`+jsonQuote(ignoredWorktree)+`]},`+
		`"app": {"path": `+jsonQuote(enrolledSubfolder)+`, "status": "approved"}}}`)
	cfg := loadConfig(root)
	m, err := loadManifest(root)
	if err != nil {
		t.Fatalf("loadManifest: %v", err)
	}

	cases := []struct{ name, path, want string }{
		{"ignored repo itself", ignoredRepo, dropReasonScope},
		{"live worktree inside the ignored repo", nestedWorktree, dropReasonScope},
		{"live worktree beside the ignored repo", siblingWorktree, dropReasonScope},
		{"subfolder of the ignored repo", subfolder, dropReasonScope},
		{"subfolder of a worktree of the ignored repo", worktreeSubfolder, dropReasonScope},
		{"symlink into a subfolder of the ignored repo", symlinked, dropReasonScope},
		{"symlink under an enrolled folder into the ignored repo", linkIntoIgnored, dropReasonScope},
		{"symlink into a project enrolled inside the ignored repo", linkIntoEnrolled, ""},
		{"worktree ignored on its own", ignoredWorktree, dropReasonScope},
		{"subfolder of a worktree ignored on its own", filepath.Join(ignoredWorktree, "docs"), dropReasonScope},
		{"separate repo nested in the ignored folder", nestedRepo, ""},
		{"worktree enrolled as its own project", enrolledWorktree, ""},
		{"project enrolled inside the ignored repo", enrolledSubfolder, ""},
		{"subfolder of a project enrolled inside the ignored repo", filepath.Join(enrolledSubfolder, "src"), ""},
		{"repo that is not ignored", keptRepo, ""},
		{"worktree of a repo that is not ignored", keptWorktree, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sessionDropReason(cfg, m, root, c.path); got != c.want {
				t.Errorf("sessionDropReason(%q) = %q, want %q", c.path, got, c.want)
			}
		})
	}

	// sessionCheckout names the work tree and the main checkout. git
	// answers relative to its physical working directory, so the
	// symlinked folder is the case that needs the path resolved first.
	roots := []struct{ name, path, top, main string }{
		{"repo root", ignoredRepo, ignoredRepo, ignoredRepo},
		{"subfolder", subfolder, ignoredRepo, ignoredRepo},
		{"symlink into a subfolder", symlinked, ignoredRepo, ignoredRepo},
		{"linked worktree", siblingWorktree, siblingWorktree, ignoredRepo},
		{"subfolder of a linked worktree", worktreeSubfolder, siblingWorktree, ignoredRepo},
		{"separate repo nested in another", nestedRepo, nestedRepo, nestedRepo},
	}
	for _, c := range roots {
		got := sessionCheckout(c.path)
		if !samePath(got.top, c.top) || !samePath(got.main, c.main) {
			t.Errorf("sessionCheckout(%s) = {top: %q, main: %q}, want {top: %q, main: %q}", c.name, got.top, got.main, c.top, c.main)
		}
	}
	if got := sessionCheckout(filepath.Join(t.TempDir(), "not-a-repo")); got != (checkoutRoots{}) {
		t.Errorf("sessionCheckout outside a git work tree = %+v, want empty", got)
	}
}

// A removed worktree can leave its folder behind (build output keeps it
// alive) with a .git file that points at pruned metadata. git fails
// there instead of searching upward, so the folder has no remote and
// sources.allowed_remotes dropped it, the same as a deleted one (#180).
func TestSessionDropReason_StaleWorktree(t *testing.T) {
	root := sessionsTestKB(t, "")
	allowedRepo := initTestGitRepo(t, "Scope Tester")
	commitTestRepo(t, allowedRepo)
	gitRun(t, allowedRepo, "remote", "add", "origin", "git@github.com:example-org/app.git")
	otherRepo := initTestGitRepo(t, "Scope Tester")
	commitTestRepo(t, otherRepo)
	gitRun(t, otherRepo, "remote", "add", "origin", "git@github.com:elsewhere/app.git")
	recordedRepo := initTestGitRepo(t, "Scope Tester")
	commitTestRepo(t, recordedRepo)
	gitRun(t, recordedRepo, "remote", "add", "origin", "git@github.com:example-org/recorded.git")

	// prune removes the worktree's git metadata and keeps its folder.
	prune := func(repo, worktree string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(repo, ".git", "worktrees", filepath.Base(worktree))); err != nil {
			t.Fatal(err)
		}
	}
	leftover := func(repo, name string) string {
		t.Helper()
		wt := filepath.Join(repo, ".claude", "worktrees", name)
		gitRun(t, repo, "worktree", "add", "-q", "-b", name, wt)
		if err := os.MkdirAll(filepath.Join(wt, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		prune(repo, wt)
		return wt
	}
	allowedLeftover := leftover(allowedRepo, "gone")
	otherLeftover := leftover(otherRepo, "gone")
	// Discovery enrolls a leftover folder as its own project once git
	// stops calling it a worktree. Its own state decides then.
	pendingLeftover := leftover(allowedRepo, "pending-one")
	ignoredLeftover := leftover(allowedRepo, "ignored-two")
	liveWorktree := filepath.Join(allowedRepo, ".claude", "worktrees", "live")
	gitRun(t, allowedRepo, "worktree", "add", "-q", "-b", "live", liveWorktree)
	recordedLeftover := filepath.Join(t.TempDir(), "projects", "recorded-feature")
	gitRun(t, recordedRepo, "worktree", "add", "-q", "-b", "recorded-feature", recordedLeftover)
	prune(recordedRepo, recordedLeftover)
	// A clone of another repo inside the leftover folder keeps its own
	// remote: it must not borrow the allowed repo's.
	nestedClone := filepath.Join(allowedLeftover, "third_party", "elsewhere")
	if err := os.MkdirAll(nestedClone, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, nestedClone, "init", "-q")
	gitRun(t, nestedClone, "remote", "add", "origin", "git@github.com:elsewhere/lib.git")
	// A pruned worktree of ANOTHER repo that sits in the allowed repo's
	// worktree folder is not the allowed repo's worktree.
	foreignLeftover := filepath.Join(allowedRepo, ".claude", "worktrees", "foreign")
	gitRun(t, otherRepo, "worktree", "add", "-q", "-b", "foreign", foreignLeftover)
	prune(otherRepo, foreignLeftover)
	// A deleted worktree that was ignored by name stays ignored.
	ignoredDeleted := filepath.Join(allowedRepo, ".claude", "worktrees", "ignored-one")

	writeKBFile(t, root, "scripts/projects.json", `{"ignored_paths": [`+jsonQuote(ignoredDeleted)+`, `+jsonQuote(ignoredLeftover)+`], "projects": {`+
		`"app": {"path": `+jsonQuote(allowedRepo)+`, "status": "approved"},`+
		`"leftover": {"path": `+jsonQuote(pendingLeftover)+`, "status": "pending"},`+
		`"recorded": {"path": `+jsonQuote(recordedRepo)+
		`, "status": "approved", "worktrees": [`+jsonQuote(recordedLeftover)+`]}}}`)
	cfg := loadConfig(root)
	cfg.Sources.AllowedRemotes = []string{"github.com/example-org"}
	m, err := loadManifest(root)
	if err != nil {
		t.Fatalf("loadManifest: %v", err)
	}

	cases := []struct{ name, path, want string }{
		{"leftover worktree folder of an allowed repo", allowedLeftover, ""},
		{"subfolder of a leftover worktree folder", filepath.Join(allowedLeftover, "pkg"), ""},
		{"leftover worktree folder of a disallowed repo", otherLeftover, dropReasonScope},
		{"clone of a disallowed repo inside a leftover worktree folder", nestedClone, dropReasonScope},
		{"leftover worktree of another repo in the allowed repo's folder", foreignLeftover, dropReasonScope},
		{"deleted worktree that was ignored by name", ignoredDeleted, dropReasonScope},
		{"leftover worktree folder that was ignored by name", ignoredLeftover, dropReasonScope},
		{"subfolder of a leftover worktree folder that was ignored", filepath.Join(ignoredLeftover, "pkg"), dropReasonScope},
		{"live worktree of an allowed repo", liveWorktree, ""},
		{"leftover worktree recorded in the manifest", recordedLeftover, ""},
	}
	// Without an allowlist the remote gate is out of the way, so the
	// approval gate is what a leftover folder enrolled on its own meets:
	// it stays pending and is not mined under its repo's approval.
	openCfg := loadConfig(root)
	if got := sessionDropReason(openCfg, m, root, pendingLeftover); got != dropReasonPending {
		t.Errorf("pending leftover worktree: sessionDropReason = %q, want %q", got, dropReasonPending)
	}
	if got := sessionDropReason(openCfg, m, root, allowedLeftover); got != "" {
		t.Errorf("leftover worktree of an approved repo: sessionDropReason = %q, want admitted", got)
	}

	// Only a removed worktree is judged as another path. samePath: the
	// manifest stores canonical paths (macOS /var is /private/var).
	for path, want := range map[string]string{
		liveWorktree:     liveWorktree,
		pendingLeftover:  pendingLeftover,
		allowedLeftover:  allowedRepo,
		recordedLeftover: recordedRepo,
		nestedClone:      nestedClone,
		foreignLeftover:  foreignLeftover,
	} {
		if got := sessionScopePath(m, path); !samePath(got, want) {
			t.Errorf("sessionScopePath(%q) = %q, want %q", path, got, want)
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sessionDropReason(cfg, m, root, c.path); got != c.want {
				t.Errorf("sessionDropReason(%q) = %q, want %q", c.path, got, c.want)
			}
		})
	}
}
