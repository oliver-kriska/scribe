package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// dreamLease coordinates the weekly dream cycle across team members
// through the repo itself — a committed claim file instead of the old
// manual "run dream on one machine only" rule. The holder writes the
// lease, commits, and pushes; everyone else's dream run sees an active
// lease after their pull and skips. Expired leases are stealable, so a
// decommissioned laptop can't hold the lease forever.
type dreamLease struct {
	Host       string `json:"host"`
	By         string `json:"by,omitempty"`
	AcquiredAt string `json:"acquired_at"`
	ExpiresAt  string `json:"expires_at"`
}

// dreamLeaseHours bounds one dream cycle. Generous — cycles run 15-45
// minutes; the slack covers reruns and clock skew between machines.
const dreamLeaseHours = 6

func dreamLeasePath(root string) string {
	return filepath.Join(root, "scripts", "dream-lease.json")
}

// readDreamLease returns nil when the file is missing or corrupt — an
// unreadable lease is treated as no lease (it's a coordination hint,
// not a lock; the worst case is one duplicated dream cycle).
func readDreamLease(root string) *dreamLease {
	data, err := os.ReadFile(dreamLeasePath(root))
	if err != nil {
		return nil
	}
	var l dreamLease
	if err := json.Unmarshal(data, &l); err != nil || l.Host == "" {
		return nil
	}
	return &l
}

func writeDreamLease(root string, l *dreamLease) error {
	if err := os.MkdirAll(filepath.Dir(dreamLeasePath(root)), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	tmp := dreamLeasePath(root) + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dreamLeasePath(root))
}

// activeAt reports whether the lease is still claimed at `now`.
func (l *dreamLease) activeAt(now time.Time) bool {
	if l == nil {
		return false
	}
	exp, err := time.Parse(time.RFC3339, l.ExpiresAt)
	return err == nil && now.Before(exp)
}

// ownedBy reports whether the lease belongs to this machine+user.
// Hostname alone collides on default names (every fresh Mac is
// "MacBook-Pro"); the contributor disambiguates when both sides carry
// one. Leases written before the By field existed compare by host only.
func (l *dreamLease) ownedBy(host, by string) bool {
	if l == nil || l.Host != host {
		return false
	}
	if l.By == "" || by == "" {
		return true
	}
	return l.By == by
}

func hostnameShort() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "unknown-host"
	}
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	return h
}

// acquireDreamLease claims the dream cycle for this machine. Flow:
// pull (freshest lease state), check, claim, commit+push the claim.
// A failed push means someone raced us — the pull's semantic lease
// merger (gitmerge.go) resolves the conflict in the REMOTE's favor, so
// re-reading the file shows the true winner; the loser backs off, and
// if the slot turned out free after all (their lease expired, or
// unrelated commits raced us) we re-claim once. Returns (acquired,
// holder) where holder names the machine that beat us. Best-effort by
// design: with the remote unreachable both machines may dream once,
// which only costs a duplicate consolidation pass.
func acquireDreamLease(root string, now time.Time) (bool, string) {
	return acquireDreamLeaseAfter(root, now, false)
}

// acquireDreamLeaseAfter is acquireDreamLease for a caller that already
// pulled this run (the full dream's team check): a second pull would only
// repeat a network timeout when the remote is down.
func acquireDreamLeaseAfter(root string, now time.Time, pulled bool) (bool, string) {
	// pullRebase does not pull on a detached HEAD; it returns no error.
	if !pulled {
		if _, _, err := pullRebase(root); err != nil {
			logMsg("dream", "lease pull skipped: %s (continuing)", err)
		}
	}

	host := hostnameShort()
	by := resolveContributor(root)
	if lease := readDreamLease(root); lease.activeAt(now) && !lease.ownedBy(host, by) {
		return false, lease.Host
	}

	claim := &dreamLease{
		Host:       host,
		By:         by,
		AcquiredAt: now.UTC().Format(time.RFC3339),
		ExpiresAt:  now.Add(dreamLeaseHours * time.Hour).UTC().Format(time.RFC3339),
	}
	if err := writeDreamLease(root, claim); err != nil {
		logMsg("dream", "lease write failed: %v — proceeding without coordination", err)
		return true, ""
	}
	// A detached HEAD (a submodule after git submodule update) can neither
	// commit nor push the claim, and git push would fail twice (claim and
	// retry) on every dream. Teammates cannot see the claim either way, so
	// treat it like a KB with no remote: the claim stays local, and the
	// cycle runs.
	if leaseHeadDetached(root) {
		logMsg("dream", "lease not shared: %s; the claim stays on this machine, so a teammate may dream this window too", detachedHeadReason)
		return true, ""
	}
	commitDreamLease(root, "dream: lease claim by "+host)

	if gitRemoteURL(root) != "" {
		if err := gitPush(root); err != nil {
			if _, _, pErr := pullRebase(root); pErr != nil {
				logMsg("dream", "lease re-check pull failed: %s — proceeding (worst case: one duplicated dream cycle)", pErr)
				return true, ""
			}
			cur := readDreamLease(root)
			if cur.activeAt(now) && !cur.ownedBy(host, by) {
				return false, cur.Host
			}
			if !cur.ownedBy(host, by) {
				// Our claim lost the merge but the slot is free — the
				// winner's lease already expired or was released.
				// Re-claim once so the cycle we're about to run is
				// visible to the team.
				if err := writeDreamLease(root, claim); err != nil {
					return true, ""
				}
				commitDreamLease(root, "dream: lease claim by "+host)
			}
			if err := gitPush(root); err != nil {
				logMsg("dream", "lease push retry failed: %v — proceeding (worst case: one duplicated dream cycle)", err)
			}
		}
	}
	return true, ""
}

// releaseDreamLease expires this machine's lease once the cycle ends,
// so the slot frees ahead of the full window. The release commit
// reaches the remote with the next push from this machine (dream's own
// flow already ran, so typically the next sync) — until then teammates
// see the original expiry, which the lease window's slack absorbs.
func releaseDreamLease(root string) {
	lease := readDreamLease(root)
	if lease == nil || !lease.ownedBy(hostnameShort(), resolveContributor(root)) {
		return
	}
	lease.ExpiresAt = time.Now().UTC().Format(time.RFC3339)
	if err := writeDreamLease(root, lease); err != nil {
		logMsg("dream", "lease release failed: %v", err)
		return
	}
	if leaseHeadDetached(root) {
		return // acquireDreamLease already said the lease stays local
	}
	commitDreamLease(root, "dream: lease release by "+lease.Host)
}

// leaseHeadDetached reports a git KB on a detached HEAD, where the lease
// can be neither committed nor pushed. A git that cannot answer reads as
// attached, so the commit path reports git's own error.
func leaseHeadDetached(root string) bool {
	if !isGitRepoRoot(root) {
		return false
	}
	detached, err := headDetached(root)
	return err == nil && detached
}

// commitDreamLease commits ONLY the lease file (pathspec commit), so a
// claim never sweeps up unrelated staged work. Failures log and move
// on — the lease is coordination, not correctness.
func commitDreamLease(root string, msg string) {
	if !isGitRepoRoot(root) {
		return
	}
	if err := commitBlocked(root); err != nil {
		logMsg("dream", "lease commit skipped: %v", err)
		return
	}
	if _, err := runCmdErr(root, "git", "add", "--", "scripts/dream-lease.json"); err != nil {
		logMsg("dream", "lease stage failed: %v", err)
		return
	}
	if _, err := runCmdErr(root, "git", "commit", "--no-gpg-sign", "-m", msg, "-m", versionTrailer(), "--", "scripts/dream-lease.json"); err != nil {
		logMsg("dream", "lease commit failed: %v", err)
	}
}

// fullDreamCommitPrefix starts the weekly dream's commit subject
// ("dream: <date> (N files)", built in commitDreamCycle). The hot pass
// ("dream-hot ...") and the lease commits ("dream: lease ...") never match
// fullDreamSubjectPattern, which is valid as both git ERE and Go regexp.
const fullDreamCommitPrefix = "dream"

const fullDreamSubjectPattern = "^" + fullDreamCommitPrefix + `: [0-9]{4}-[0-9]{2}-[0-9]{2} \([0-9]+ files\)$`

var fullDreamSubjectRe = regexp.MustCompile(fullDreamSubjectPattern)

// dreamScheduleInterval is the weekly dream slot (cron.go).
const dreamScheduleInterval = 7 * 24 * time.Hour

// teamDreamWindow is how recent a teammate's full dream must be for this
// machine to skip its own. A skip delays the next dream by at most one more
// weekly slot, so window + interval must stay within fullDreamMaxGap or a
// working team reads as stale. 2 days leaves a day of slack under that
// budget (cron jitter, a late wake from sleep) and still covers the 29-hour
// gap of #175 (TestTeamDreamWindowFitsFreshnessBudget).
const teamDreamWindow = 2 * 24 * time.Hour

type fullDreamCommit struct {
	When   time.Time // author date: a rebase rewrites the committer date
	Author string    // teammate-controlled: sanitized and capped for logs
}

// fullDreamAuthorMaxBytes caps the author name that reaches logMsg, the
// skip run record and doctor output.
const fullDreamAuthorMaxBytes = 64

// fullDreamCommitPaths is what commitDreamCycle can commit: gitAddWiki
// stages stagedContentDirs plus the auto-staged special files (log.md among
// them), and a dream only commits when wikiDirs or log.md changed. Limiting
// the git log to these paths keeps an empty commit, or one touching only
// unrelated files, from passing for a dream because of its subject.
func fullDreamCommitPaths() []string {
	return append(stagedContentDirs(), autoStagedSpecialFiles()...)
}

// teamDreamClockSkew is how far in the future a teammate's author date may
// be. A later date means a wrong clock; counting it would stop every dream
// until real time catches up.
const teamDreamClockSkew = time.Hour

// lastFullDreamCommit returns the newest full-dream commit on HEAD authored
// between since and now+teamDreamClockSkew that changed a path a dream
// commits (fullDreamCommitPaths). One bounded, local git log: --since filters on the
// committer date, which is never earlier than the author date, so it is a
// safe pre-filter; the author date decides. Any git error (non-git root,
// broken repo) reports none: fail-open costs at most one extra dream, the
// behavior before this check existed. A root that is not its own
// repository (a plain subdirectory of another checkout) reports none
// rather than reading the parent repository's history.
func lastFullDreamCommit(root string, since, now time.Time) (fullDreamCommit, bool) {
	if !isGitRepoRoot(root) {
		return fullDreamCommit{}, false
	}
	paths := fullDreamCommitPaths()
	args := make([]string, 0, 9+len(paths))
	args = append(args, "log", "-n", "20", "-E",
		"--grep="+fullDreamSubjectPattern,
		"--since="+since.UTC().Format(time.RFC3339),
		"--format=%at%x09%an%x09%s", "HEAD", "--")
	args = append(args, paths...)
	out, err := runCmdErr(root, "git", args...)
	if err != nil {
		return fullDreamCommit{}, false
	}
	var newest fullDreamCommit
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || !fullDreamSubjectRe.MatchString(fields[2]) {
			continue
		}
		secs, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		when := time.Unix(secs, 0)
		if when.Before(since) || when.After(now.Add(teamDreamClockSkew)) || !when.After(newest.When) {
			continue
		}
		// %an is whatever the teammate configured: an ESC or CR in it would
		// forge or hide lines in logs and doctor output.
		newest = fullDreamCommit{When: when, Author: truncateBytes(sanitizeLogLine(fields[1]), fullDreamAuthorMaxBytes)}
	}
	return newest, !newest.When.IsZero()
}

// teamDreamSkipReason reports whether a full dream already ran on the
// shared branch inside teamDreamWindow. Call it after a pull. Best-effort
// like the lease: a dream whose push failed is invisible to teammates.
// This machine's own earlier dream counts too (the rule is once per team),
// so the reason names the commit's author rather than calling it a
// teammate's.
func teamDreamSkipReason(root string, now time.Time) (string, bool) {
	c, ok := lastFullDreamCommit(root, now.Add(-teamDreamWindow), now)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("full dream already ran %s on the shared branch (commit by %s)", c.When.Format("2006-01-02"), c.Author), true
}
