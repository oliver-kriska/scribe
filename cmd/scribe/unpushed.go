package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// unpushedStuckAfter is how old the oldest unpushed commit may get before a
// person is told. Long enough that a laptop offline for an afternoon stays
// quiet; short enough that a machine whose pulls abort (SCRIBE-161: 7 days
// unseen) is flagged the same day.
const unpushedStuckAfter = 6 * time.Hour

// unpushed is the local work in branch..upstream at a point in time.
type unpushed struct {
	Count  int
	Oldest time.Time // author date of the oldest unpushed commit
	Now    time.Time
	// Problem is set when the work cannot be measured although there is a
	// remote to push to: no upstream, a missing upstream ref, or a failed
	// git log. Count is meaningless then; Fix says what to do.
	Problem string
	Fix     string
}

func (u unpushed) stuck() bool {
	return u.Count > 0 && u.Now.Sub(u.Oldest) > unpushedStuckAfter
}

func (u unpushed) String() string {
	return fmt.Sprintf("%d commit(s) not pushed, oldest %s old", u.Count, shortDuration(u.Now.Sub(u.Oldest)))
}

// unpushedWork reads branch..upstream for the branch HEAD is on. ok is
// false when there is nothing to push to: no remote (a solo KB), a
// detached HEAD, or not a git repo. A branch with a remote but no upstream,
// or an upstream whose ref is gone, is ok with Problem set: every bare
// `git push` fails there, so it must not read as "nothing waiting".
// Mid-rebase HEAD is detached, so the branch comes from the rebase state —
// that is exactly when a machine is stuck.
// Author date, not committer date: a rebase rewrites the committer date on
// every retry, which would keep a stuck commit looking young forever.
func unpushedWork(root string, now time.Time) (unpushed, bool) {
	branch := currentBranchRef(root)
	if branch == "" {
		return unpushed{}, false
	}
	res := unpushed{Now: now}
	short := strings.TrimPrefix(branch, "refs/heads/")
	upstream := runCmd(root, "git", "for-each-ref", "--format=%(upstream)", branch)
	var revs []string // what git log lists: the commits not pushed yet
	var upShort string
	switch {
	case upstream == "" && gitRemoteURL(root) == "":
		return unpushed{}, false
	case upstream == "" && barePushCreatesBranch(root):
		// push.default=current or push.autoSetupRemote: a bare git push
		// goes to origin/<branch> without an upstream, so measure
		// against that. Before the first push the remote branch does
		// not exist; then every commit no origin ref holds is unpushed.
		upShort = "origin/" + short
		if runCmd(root, "git", "rev-parse", "--verify", "-q", "refs/remotes/"+upShort+"^{commit}") != "" {
			revs = []string{"refs/remotes/" + upShort + ".." + branch}
		} else {
			upShort = "origin" // no origin/<branch> yet
			revs = []string{branch, "--not", "--remotes=origin"}
		}
	case upstream == "":
		res.Problem = "branch " + short + " has no upstream, so sync's push has nowhere to go"
		res.Fix = "git push -u origin " + short
		return res, true
	default:
		upShort = strings.TrimPrefix(upstream, "refs/remotes/")
		// A configured upstream whose ref is gone (pruned, renamed, or
		// never fetched) makes git log fail; read as zero, that was a
		// false [ok].
		if runCmd(root, "git", "rev-parse", "--verify", "-q", upstream+"^{commit}") == "" {
			res.Problem = "upstream " + upShort + " of " + short + " does not exist (pruned, renamed, or not fetched yet)"
			res.Fix = "git fetch; if it is still missing, `git branch --set-upstream-to=<remote>/<branch>` or `git push -u origin " + short + "`"
			return res, true
		}
		revs = []string{upstream + ".." + branch}
	}
	// --no-show-signature: log.showSignature=true would otherwise put gpg
	// output ("Signature made Fri 04 Dec 2026 ...") among the timestamps.
	// Stdout only, and an error is not zero commits.
	out, err := runCmdRaw(root, "git", append([]string{"log", "--no-show-signature", "--format=%at"}, revs...)...)
	if err != nil {
		res.Problem = "cannot read commits ahead of " + upShort + ": " + sanitizeLogLine(truncateBytes(gitErrText(err), 200))
		// The command that failed, with refs/ prefixes dropped: before the
		// first push there is no origin/<branch> to name.
		shown := make([]string, len(revs))
		for i, r := range revs {
			shown[i] = strings.NewReplacer("refs/heads/", "", "refs/remotes/", "").Replace(r)
		}
		res.Fix = "run `git log " + strings.Join(shown, " ") + "` in the KB to see the error"
		return res, true
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Trim(line, "0123456789") != "" {
			continue
		}
		secs, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			continue
		}
		at := time.Unix(secs, 0)
		if res.Count == 0 || at.Before(res.Oldest) {
			res.Oldest = at
		}
		res.Count++
	}
	return res, true
}

// barePushCreatesBranch reports whether a bare `git push` from a branch
// with no upstream still pushes: push.autoSetupRemote=true, or
// push.default=current (both push to the same-named remote branch).
func barePushCreatesBranch(root string) bool {
	return runCmd(root, "git", "config", "--type=bool", "--get", "push.autoSetupRemote") == "true" ||
		runCmd(root, "git", "config", "--get", "push.default") == "current"
}

// gitErrText is the first line of git's stderr for a failed command, or
// the error itself when git printed nothing.
func gitErrText(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if msg := firstLine(string(ee.Stderr)); msg != "" {
			return msg
		}
	}
	return err.Error()
}

// currentBranchRef is HEAD's branch (refs/heads/...), or the branch being
// rebased when a rebase stopped. "" when HEAD is detached for another reason.
func currentBranchRef(root string) string {
	if ref := runCmd(root, "git", "symbolic-ref", "-q", "HEAD"); ref != "" {
		return ref
	}
	for _, state := range []string{"rebase-merge/head-name", "rebase-apply/head-name"} {
		path := runCmd(root, "git", "rev-parse", "--git-path", state)
		if path != "" && !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if b, err := os.ReadFile(path); err == nil {
			if ref := strings.TrimSpace(string(b)); strings.HasPrefix(ref, "refs/heads/") {
				return ref
			}
		}
	}
	return ""
}

// checkUnpushedWork is the doctor row. A FAIL row also lands in
// NEEDS-ATTENTION.md through the daily `doctor --write-attention` job.
// Old commits alone are not enough for FAIL: after a night asleep, doctor
// and sync start together at wake, and the sync may push them a moment
// later. FAIL needs a sync that ran after the work turned stuck and still
// left it unpushed; until then the row is a warn, which the report skips.
// keepLocal (unpushedKeptLocal: a solo KB with pull-before-sync off)
// caps the row at warn: sync does not retry old pushes there, so old
// commits are expected, not stuck.
func checkUnpushedWork(root string, now time.Time, keepLocal bool) []check {
	u, ok := unpushedWork(root, now)
	if !ok {
		return nil
	}
	if u.Problem != "" {
		return []check{{Section: "state", Name: "unpushed-work", Status: statusWarn, Detail: u.Problem, Fix: u.Fix}}
	}
	row := check{Section: "state", Name: "unpushed-work", Status: statusOK, Detail: "nothing older than " + shortDuration(unpushedStuckAfter) + " waits to be pushed"}
	if u.Count > 0 {
		row.Detail = u.String()
	}
	if !u.stuck() {
		return []check{row}
	}
	if keepLocal {
		row.Status = statusWarn
		row.Detail += " — sync does not retry old pushes (sync.always_pull_before_sync: false)"
		row.Fix = "push by hand when online (`git push`), or set sync.always_pull_before_sync: true so sync retries"
		return []check{row}
	}
	if !syncRanSince(root, u.Oldest.Add(unpushedStuckAfter)) {
		row.Status = statusWarn
		row.Detail += " — no sync has tried to push since; the next one may"
		return []check{row}
	}
	row.Status = statusFail
	row.Detail += " — teammates do not get this machine's knowledge"
	row.Fix = "see the sync log (`pull` or `push` errors); fix the cause, then `scribe sync` — a conflict may need `git pull --rebase` by hand"
	return []check{row}
}

// syncNoPushFlags select sync modes that end before the push: --dry-run
// writes nothing, and --reindex, --discover and --changed return early.
var syncNoPushFlags = []string{"--dry-run", "--reindex", "--discover", "--changed"}

// syncRanSince reports whether a sync run that tries to push (plain or
// --sessions, not one of syncNoPushFlags) finished after t. Unreadable run
// records count as "ran", so a broken runs dir cannot hide a stuck machine.
func syncRanSince(root string, t time.Time) bool {
	ran := false
	err := forEachRunRecord(root, func(r runRecord, ts time.Time) {
		if r.Command == "sync" && ts.After(t) && !hasAnyFlag(r.Args, syncNoPushFlags) {
			ran = true
		}
	})
	return ran || err != nil
}

// hasAnyFlag reports whether args hold one of flags, bare or as --flag=value.
func hasAnyFlag(args, flags []string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return true
			}
		}
	}
	return false
}

// pushPendingWork pushes commits an earlier run left behind. Sync pushes
// right after it commits, so a commit made offline was never retried, and
// the alert fired although the next sync could have pushed it. Skipped
// when there is no remote, HEAD is not on a branch, or a rebase is in
// progress (a person may be resolving it). gitPush handles a remote that
// moved on with one pull --rebase. A failure only logs: the unpushed-work
// alert is the channel for work that stays stuck.
func pushPendingWork(root string) {
	if gitRemoteURL(root) == "" || rebaseInProgress(root) || runCmd(root, "git", "symbolic-ref", "-q", "HEAD") == "" {
		return
	}
	u, ok := unpushedWork(root, time.Now())
	if !ok || u.Problem != "" || u.Count == 0 {
		return
	}
	logMsg("sync", "pushing %d commit(s) an earlier run left unpushed", u.Count)
	if err := gitPush(root); err != nil {
		logMsg("sync", "push of earlier commits failed (offline?): %s", sanitizeLogLine(truncateBytes(err.Error(), 200)))
		return
	}
	logMsg("sync", "pushed")
}

// unpushedKeptLocal reports whether sync leaves older unpushed commits
// alone: sync.always_pull_before_sync: false on a solo KB, the setting
// for offline and air-gapped machines. Never on a team KB: the key lives
// in the shared scribe.yaml, so one member's setting would silence every
// member's unpushed alert. Sync and doctor both ask here.
func unpushedKeptLocal(root string, cfg *ScribeConfig) bool {
	return !pullBeforeSyncEnabled(cfg) && !teamKB(root, cfg)
}

// pushPendingWorkFn is a seam for tests of when sync retries the push.
var pushPendingWorkFn = pushPendingWork

// reportUnpushedWork writes one sync-log line per run and, when the work is
// stuck, a desktop notification at most once a day. keepLocal (see
// checkUnpushedWork) never notifies: the work is meant to stay local.
func reportUnpushedWork(root string, now time.Time, keepLocal bool) {
	u, ok := unpushedWork(root, now)
	if !ok {
		return
	}
	if u.Problem != "" {
		logMsg("sync", "unpushed: %s", u.Problem)
		return
	}
	if keepLocal {
		logMsg("sync", "unpushed: %d commit(s), kept local (sync.always_pull_before_sync: false)", u.Count)
		return
	}
	if !u.stuck() {
		logMsg("sync", "unpushed: %d commit(s)", u.Count)
		return
	}
	slog.Warn("unpushed work is stuck: "+u.String(), "script", "sync")
	notifyUnpushedDaily(filepath.Base(root), u, now)
}

// notifyDesktop is a seam for tests. Best effort: Focus or a denied
// notification permission drop it silently, so it is never the only channel.
var notifyDesktop = func(msg string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	// Bounded: sync holds its lock while this runs.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// argv, not string interpolation: no AppleScript quoting of msg needed.
	return exec.CommandContext(ctx, "osascript",
		"-e", "on run argv", "-e", `display notification (item 1 of argv) with title "scribe"`, "-e", "end run",
		msg).Run()
}

func unpushedNotifyStampPath() string {
	return filepath.Join(userConfigDir(), "unpushed-notified")
}

// shortcut: one stamp for all KBs on the machine, so two stuck KBs share one
// notification a day; key the stamp by KB if anyone runs more than one team KB.
func notifyUnpushedDaily(kb string, u unpushed, now time.Time) {
	stamp := unpushedNotifyStampPath()
	if b, err := os.ReadFile(stamp); err == nil {
		if last, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); err == nil && now.Sub(last) < 24*time.Hour {
			return
		}
	}
	if err := notifyDesktop(fmt.Sprintf("KB %s: %s. Run `scribe doctor`.", kb, u)); err != nil {
		slog.Warn("unpushed: desktop notification failed", "err", err, "script", "sync")
		return
	}
	err := os.MkdirAll(filepath.Dir(stamp), 0o700)
	if err == nil {
		err = os.WriteFile(stamp, []byte(now.Format(time.RFC3339)+"\n"), 0o600)
	}
	if err != nil {
		slog.Warn("unpushed: notification stamp not written; the next run notifies again", "err", err, "script", "sync")
	}
}
