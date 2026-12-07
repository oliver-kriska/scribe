package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// scribeVersionTrailerKey names the git trailer every scribe commit carries,
// so a team can tell which binary wrote each commit.
const scribeVersionTrailerKey = "Scribe-Version"

// teamVersionWindow is how far back doctor looks for each committer's version.
const teamVersionWindow = "14.days"

// devVersion is what a plain `go build` reports (no -ldflags stamp).
const devVersion = "dev"

// versionTrailer is passed as a second `git commit -m` paragraph. A message
// paragraph works on any git; `git commit --trailer` would need git >= 2.32
// and fail every commit on older machines.
func versionTrailer() string {
	return scribeVersionTrailerKey + ": " + version
}

// committerVersion is one author's newest Scribe-Version in the window.
// Version is "" when none of their recent commits carries the trailer.
type committerVersion struct {
	Email   string
	Version string
}

// Caps for teammate-controlled values that reach doctor output. A commit's
// author email and trailer come from whoever pushed it; an email is at most
// 254 bytes (RFC 5321) and a version string is short.
const (
	maxTeamEmailBytes   = 254
	maxTeamVersionBytes = 64
)

// trailersPlaceholder is what a git too old for %(trailers:key=…) prints
// instead of expanding it.
const trailersPlaceholder = "%(trailers"

// latestVersionsByAuthor parses `git log -z --format=%aE%x1f%(trailers:...)`
// output (newest first): NUL ends each record, US separates the fields. A
// commit message cannot carry NUL, so a crafted trailer value cannot split or
// forge a record. Per email it keeps the newest commit WITH a trailer: a
// manual commit or a pull merge has none and must not hide the person's real
// scribe version. ok is false when git was too old to expand the placeholder
// (it then prints it literally in every record).
//
// Email and version are pushed by teammates, so each one loses its control
// characters (ESC, CR could rewrite the terminal line) and is capped.
func latestVersionsByAuthor(gitLog string) (versions []committerVersion, ok bool) {
	byEmail := map[string]string{}
	var order []string
	records, unexpanded := 0, 0
	for record := range strings.SplitSeq(gitLog, "\x00") {
		record = strings.TrimSpace(record)
		if record == "" {
			continue
		}
		email, trailerValues, _ := strings.Cut(record, "\x1f")
		records++
		if strings.HasPrefix(strings.TrimSpace(trailerValues), trailersPlaceholder) {
			unexpanded++
		}
		email = truncateBytes(sanitizeLogLine(email), maxTeamEmailBytes)
		value, _, _ := strings.Cut(strings.TrimSpace(trailerValues), "\n")
		value = truncateBytes(sanitizeLogLine(value), maxTeamVersionBytes)
		known, seen := byEmail[email]
		if !seen {
			order = append(order, email)
		}
		if known == "" {
			byEmail[email] = value
		}
	}
	if records > 0 && unexpanded == records {
		return nil, false
	}
	for _, email := range order {
		versions = append(versions, committerVersion{Email: email, Version: byEmail[email]})
	}
	return versions, true
}

// sameVersion ignores a leading "v": GoReleaser stamps "0.6.3", while
// `make install` stamps the git tag "v0.6.3".
func sameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

// releaseVersion parses a tagged release ("0.6.3" or "v0.6.3"). Anything
// else (dev, a git-describe build like v0.6.3-2-gabc, a bare hash) has no
// place in the release order and reports false.
func releaseVersion(s string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p == "" || p[0] == '+' {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// compareReleases returns >0 when a is newer, <0 when older, and ok=false
// when either side is not a tagged release.
func compareReleases(a, b string) (cmp int, ok bool) {
	av, aok := releaseVersion(a)
	bv, bok := releaseVersion(b)
	if !aok || !bok {
		return 0, false
	}
	for i := range av {
		if av[i] != bv[i] {
			return av[i] - bv[i], true
		}
	}
	return 0, true
}

// teamVersionCheck compares each committer's version with this binary's.
// selfEmail marks the user's own row: right after an upgrade it still shows
// the old version until this machine's next commit.
//
// Rows are grouped by direction so the fix points at the right machine: a
// teammate on a newer release means THIS machine is behind. A dev or
// git-describe build on either side has no order, so it gets neutral wording.
// Committers with no trailer (they never ran a trailer-writing scribe, or
// commit by hand) are listed for information only and never warn on their own.
func teamVersionCheck(versions []committerVersion, binaryVersion, selfEmail string) check {
	var newer, older, unordered, noTrailer []string
	selfListed := false
	for _, cv := range versions {
		label := cv.Email
		isSelf := selfEmail != "" && strings.EqualFold(cv.Email, selfEmail)
		if isSelf {
			label += " (you)"
		}
		if cv.Version == "" {
			noTrailer = append(noTrailer, label)
			continue
		}
		if sameVersion(cv.Version, binaryVersion) {
			continue
		}
		if isSelf {
			selfListed = true
		}
		shown := cv.Version
		if cv.Version == devVersion {
			shown = "dev build"
		}
		cmp, ordered := compareReleases(cv.Version, binaryVersion)
		switch {
		case !ordered:
			unordered = append(unordered, label+": "+shown)
		case cmp > 0:
			newer = append(newer, label+": "+shown)
		default:
			older = append(older, label+": "+shown)
		}
	}
	for _, s := range [][]string{newer, older, unordered, noTrailer} {
		sort.Strings(s)
	}
	noTrailerNote := ""
	if len(noTrailer) > 0 {
		noTrailerNote = "; no Scribe-Version trailer yet: " + strings.Join(noTrailer, ", ")
	}
	if len(newer)+len(older)+len(unordered) == 0 {
		return check{
			Section: "state", Name: "team-versions", Status: statusOK,
			Detail: fmt.Sprintf("%d recent committer(s), all with a trailer on %s%s",
				len(versions)-len(noTrailer), binaryVersion, noTrailerNote),
		}
	}

	var parts []string
	if len(newer) > 0 {
		parts = append(parts, "newer than this binary: "+strings.Join(newer, ", "))
	}
	if len(older) > 0 {
		parts = append(parts, "older than this binary: "+strings.Join(older, ", "))
	}
	if len(unordered) > 0 {
		parts = append(parts, "other builds: "+strings.Join(unordered, ", "))
	}

	var fixes []string
	_, binaryIsRelease := releaseVersion(binaryVersion)
	switch {
	case !binaryIsRelease:
		fixes = append(fixes, "this binary is a dev build, so versions cannot be ordered; align the team on one release")
	default:
		if len(newer) > 0 {
			fixes = append(fixes, "this machine is behind: upgrade scribe here")
		}
		if len(older) > 0 {
			fixes = append(fixes, "upgrade scribe on the machines listed as older")
		}
		if len(unordered) > 0 {
			fixes = append(fixes, "move the other builds to a tagged release")
		}
	}
	if selfListed {
		fixes = append(fixes, "a (you) row clears after this machine's next commit")
	}
	return check{
		Section: "state", Name: "team-versions", Status: statusWarn,
		Detail: fmt.Sprintf("this binary is %s; %s%s", binaryVersion, strings.Join(parts, "; "), noTrailerNote),
		Fix:    strings.Join(fixes, "; "),
	}
}

// checkTeamVersions reads recent commit trailers. It emits no row without
// git, without recent commits, or when git cannot report trailers.
func checkTeamVersions(root string) []check {
	if !isGitRepoRoot(root) {
		return nil
	}
	// -z ends each record with NUL; --no-show-signature keeps a user's
	// log.showSignature=true from mixing gpg output into the parse.
	gitLog, err := runCmdRaw(root, "git", "log", "-z", "--no-show-signature", "--no-merges",
		"--since="+teamVersionWindow,
		"--format=%aE%x1f%(trailers:key="+scribeVersionTrailerKey+",valueonly)")
	if err != nil {
		return nil
	}
	versions, ok := latestVersionsByAuthor(string(gitLog))
	if !ok || len(versions) == 0 {
		return nil
	}
	selfEmail := strings.TrimSpace(runCmd(root, "git", "config", "user.email"))
	return []check{teamVersionCheck(versions, version, selfEmail)}
}
