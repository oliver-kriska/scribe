# One wiki on several machines

If your laptop and desktop both write to the same knowledge base (KB), use
`team: true` even if you're the only person reading it. If only one machine
writes, leave it off.

Follow the [setup guide](https://getscribe.dev/setup.md) for commands, or
read on to see which jobs scribe coordinates and how it merges changes.

## The only question that matters

**How many machines write to this wiki?** Count each machine that commits to
the same Git repo. Set `team: true` in `scribe.yaml` when two or more machines
can make changes independently.

| Your situation | Writers per KB | `team: true` |
|---|---|---|
| One machine, one KB | 1 | no |
| Desktop + laptop, both yours | 2 | **yes** |
| A team, one machine each | N | **yes** |
| A team where some people have two machines | N | **yes** |
| macOS and Linux writers mixed | N | **yes** |
| A personal KB *and* a team KB on one machine | 1 / N | per-KB |

Only the last row is a different problem — see
[A second KB on one machine](https://getscribe.dev/setup.md#a-second-kb-on-one-machine).
Everything else is the same recipe.

## Single writer

Nothing to coordinate. `scribe init`, `scribe cron install`, done. A git remote
is optional and serves as backup, not as a merge layer.

Leave `team: true` unset. Turning it on costs you iMessage capture and pull
integrations from `scribe.yaml` (see below) for no benefit.

## More than one writer

Follow [One KB on several machines](https://getscribe.dev/setup.md#one-kb-on-several-machines)
for a solo multi-device setup, or
[Team owner](https://getscribe.dev/setup.md#team-owner-create-and-publish) and
[Team member](https://getscribe.dev/setup.md#team-member-clone-and-onboard) for a
shared KB. The mechanics are identical; only who runs step 1 differs.

Five guarantees switch on with `team: true`, and each fails silently when it
is missing:

| Guarantee | Mechanism | Without it |
|---|---|---|
| Per-machine project manifest | `scripts/projects.json` gitignored | It stays committed while holding machine-local absolute paths, extracted SHAs and approval decisions. Every `sync --discover` rewrites it with the other machine's view. |
| One weekly consolidation | `scripts/dream-lease.json`, host + contributor keyed, 6h expiry, stealable; a full `dream` also skips when the shared branch already has a full dream from the last 2 days | Both run `dream` at once, and each machine runs its own weekly pass. `lock_dir` is machine-local and cannot see across machines. |
| Config trust lock | per-machine snapshot of sensitive keys | A pushed change to source filters, ingestion dirs, capture, the credential gate, or LLM routing applies to every machine silently. |
| Secret-scan commit gate | credential-shaped values held back from commits | Articles carrying a real-looking token commit straight into shared history. |
| Merge driver | `.gitattributes` maps KB files to `merge=scribe` | Two machines editing one article stop every later pull until a person merges it. |

**Extraction dedup is not on this list.** `scripts/extraction-ledger.json` works
the same whether the flag is set or not — it is keyed on normalized remote URL
plus HEAD SHA, and both the lookup and the semantic merge are unconditional. You
get revision-level dedup on a solo KB too.

One exception worth budgeting for: a machine that has never extracted a given
repository takes the never-extracted branch *before* the ledger is consulted, so
**the first sync on a new machine re-extracts every approved repository once**,
at full model cost, even though a sibling machine already did that revision.
That first pass asks git for tracked and untracked files with `.gitignore`
honored, so ignored dependency trees do not inflate it. After that first pass
the ledger takes over. `scribe sync --dry-run` lists what the first real run
will extract. `--estimate` prices that run's extraction slots at the KB's
median per call, which comes from incremental runs, so a first full pass costs
more than it shows.

### What turning it on takes away

`team: true` hard-disables **iMessage capture** and **pull integrations** from
the repo config. That is deliberate: they are personal sources, and a pushed
`enabled: true` must not switch them on for every machine reading the repo. The
trusted config snapshot does not restore them either.

Move those blocks into the gitignored `scribe.local.yaml` of the one machine
that should run them. Local config is applied after trust enforcement, so it
always wins.

It also locks sensitive config. Once a machine has trusted a `scribe.yaml`,
later edits to source filters, ingestion dirs, capture, the credential gate or
LLM routing do **not** take effect there — scribe keeps running on the trusted
values and `doctor` reports drift until you run `scribe config diff` and
`scribe config trust` on that machine. If you edit your own config freely, this
is the friction you will notice most.

It also activates the secret gate, which adds a whole-KB audit to
`scribe doctor`. Pre-existing credential-shaped strings in old articles surface
as a new warning — historical, not a regression. New articles containing one are
held back from the commit; watch for `SECRET HELD:` in sync logs.

## Why concurrency is the normal case here

`scribe cron install` writes the **same fixed wall-clock schedule** on every
machine. There is no jitter and no per-machine offset, so two machines fire the
same job in the same minute:

| Job (abridged) | Runs |
|---|---|
| `commit` | hourly |
| `sync` | every 2 hours |
| `sync --sessions` | 3× daily |
| `dream --hot` | daily |
| `lint` | daily |
| the five `lint` mutators | weekly, within one hour of each other |
| `dream` | weekly |
| `pull` | hourly at :17 |

Plan for simultaneous writes as the default, not the exception.

## What is coordinated, and what is not

The team shares the wiki, but each machine has its own search index. Even
when a teammate claims the weekly consolidation, `scribe dream` still runs
`qmd cleanup` locally when due, at most once every six days. The daily
`dream --hot` skips cleanup.

| Job | Coordinated | How |
|---|---|---|
| `dream`, `dream --hot` | **yes** | committed lease; others see the claim after their pull and skip consolidation |
| `sync` project extraction | **yes** | extraction ledger; a revision a teammate already did is skipped |
| `sync` contextualize (raw articles) | **yes** | each machine adds the retrieval-context block only to raw articles its own commits added; a teammate's article still unmarked after 7 to 14 days is taken over |
| `sync --sessions` | no | — |
| `sync` file-inbox drain | no | both machines drain the committed `ingest.inbox_path` after a pull |
| `lint --fix`, `--duplicates`, `--resolve`, `--identities`, `--apply-identities` | no | — |
| `commit` | no | — |
| `capture` | no | convention: one machine only |
| `pull` (bookmark integrations) | no | machine-local cursor in `output/sources/`; convention: one machine only |

### How a pull merges concurrent writes

Two layers settle conflicts without a person. Neither calls an LLM or the
network.

**The merge driver.** A team KB's `.gitattributes` maps every `*.md` file and
the shared JSON logs to `merge=scribe`, and each clone's `.git/config` points
`merge.scribe.driver` at `scribe merge-file`. Git calls it for each conflicted
file in any merge, so scribe's own pull and a hand-run `git pull` resolve the
same way. Every merger is symmetric: two machines resolving one conflict from
opposite sides write the same bytes. `scribe init --team` writes the
`.gitattributes` lines; on an older team KB the next sync adds the missing ones
and commits them, and leaves a pattern that already sets its own merge attribute
alone. `init` and every sync with a remote set the `.git/config` entry. A clone
without it gets git's built-in merge; a binary too old to know `merge-file`
falls back to `git merge-file`.

**The pull fallback.** What the driver does not settle (derived files,
delete/modify conflicts, an autostash that will not re-apply) scribe's own pull
resolves by the same classes, then continues the rebase. A conflict it cannot
place aborts the rebase and names the files, so cron never leaves a
half-finished rebase with conflict markers on disk. Each auto-resolved file gets
one log line saying whether both sides were merged or one was kept.

| File | On conflict |
|---|---|
| Articles in the wiki content dirs | Frontmatter key by key: `related`, `sources`, `tags` and `aliases` as a three-way union (a link one side removed stays removed); the later `updated` wins; any other machine-maintained key keeps the value that sorts first, and the pick is logged. Body: a three-way text merge. Where both sides rewrote the same lines, one side stays in place and the other's text moves to a dated `## Merged from another machine` section. |
| Human-owned keys: `title`, `status`, `superseded_by`, `verdict`, `index_tier_override` | Two different values stay a conflict for a person. |
| `raw/articles/*.md` | Merged like an article; the contextualize retrieval-context block is picked, not merged. |
| `log.md`, `wiki/_unfetched-links.md`, `projects/*/learnings.md`, `projects/*/decisions-log.md` | Union of both sides; entries stay whole, archived entries stay out. |
| `wiki/_sessions_log.json`, `wiki/_codex_sessions_log.json` | Merged semantically: `processed` unions, the later `last_scan` and the higher re-mine watermark win. |
| `wiki/_contextualized_log.json`, `wiki/_contextualized_wiki_log.json`, `wiki/_absorb_log.json` | Entries union; the newer entry wins per key. |
| `wiki/_extraction_outcomes.json` | Entries union, oldest first. |
| `scripts/extraction-ledger.json` | Merged semantically. |
| `scripts/dream-lease.json` | Resolved by scribe's pull only (not the driver): the remote's claim wins. |
| `wiki/_index.md`, `wiki/_backlinks.json`, `wiki/_digest.md`, `wiki/_hot.md`, `NEEDS-ATTENTION.md` | Either side; the content regenerates after the pull. |
| `wiki/_duplicates.md`, `wiki/_identity-proposals.md` | Either side; the next lint run rebuilds the report. |
| `scripts/projects.json` | Never shared. |
| Delete/modify on any KB file above | The modified side is kept, except on a derived file the KB's own `.gitignore` lists: there the delete wins and the local copy stays on disk, untracked. |
| Anything else | Git's text merge. Non-overlapping edits merge; an overlap aborts the pull for a person. |

### When git is mid-operation, slow, or stuck

- **A rebase you started is yours.** scribe never continues, finishes or aborts
  it. While a rebase or merge is in progress, or unmerged paths exist, sync logs
  one `sync paused` line, writes no KB file and records the run as degraded;
  `scribe commit` stages and commits nothing and exits non-zero. On a detached
  HEAD, sync runs every phase but commits nothing. `scribe doctor` shows
  `rebase-in-progress` and `unmerged-paths` rows.
- **A rebase an interrupted scribe pull left is scribe's.** The next sync aborts
  it and pulls again. One pull runs per repository at a time.
- **Network calls are bounded.** `git pull` and `git push` stop after 5 minutes;
  `SCRIBE_GIT_TIMEOUT=15m` raises the limit. Scheduled runs have no terminal, so
  git prompts are off and ssh runs with `BatchMode=yes` unless you set
  `core.sshCommand` or `GIT_SSH_COMMAND`. A key with a passphrase must be in
  ssh-agent or the macOS Keychain; HTTPS credential helpers keep working.
- **Unpushed work is flagged.** Sync pushes commits that earlier runs left
  behind. `scribe doctor`'s `unpushed-work` row fails once the oldest local
  commit has waited more than 6 hours and a sync has tried to push since, and
  sync posts a macOS notification at most once a day while it stays stuck.
- **Version skew is visible.** Every scribe commit carries a `Scribe-Version`
  trailer. In a team KB, `scribe doctor`'s `team-versions` row reads the last
  14 days of commits and names any member on a newer release, an older one, or a
  dev build.

### Known limitations

Honest ones, accurate as of 2026-12-04:

- **A KB that is a linked git worktree or a submodule never pulls.** Its `.git`
  is a file, not a directory, and scribe's pull, its merge-driver setup and the
  dream-lease commit all check for a directory. Sync still pauses during your
  rebase there, and a submodule checkout on a detached HEAD commits nothing until
  it is on a branch. Keep a multi-writer KB in an ordinary clone.
- **Articles merge only through the driver.** On a clone without the
  `merge=scribe` lines or the `.git/config` entry, an article conflict aborts
  the pull. So does a merge the driver cannot settle: a human-owned key set two
  different ways, frontmatter that does not parse, or one side that dropped its
  frontmatter block. A shared JSON log with a side that will not parse aborts the
  pull too, rather than drop that side's entries.
- **Two committed state files have no conflict handler.**
  `raw/inbox/.inbox-state.json` and `scripts/imessage-state.json` grow from
  every machine that drains the shared inbox or captures, and an overlapping edit
  aborts the pull. Until it is resolved every later pull fails on the same
  conflict while local commits pile up (the `unpushed-work` row flags it), so
  resolve it promptly with the [divergence recipe](#divergence-is-normal).
- **An overlapping body edit is kept, not reconciled.** When both machines
  rewrote the same lines of an article, the driver keeps one version in place by
  sort order and appends the other under `## Merged from another machine`.
  Nothing is lost, but a person has to read the two and pick.
- **The file inbox is shared and only deduplicated after a pull.**
  `ingest.inbox_path` (default `raw/inbox`) is inside the committed tree, and
  every `scribe sync` drains it. A content-hash index
  (`raw/inbox/.inbox-state.json`) skips a file whose content was already
  ingested, but only once that drain has been pulled. Two machines that pull
  the same queued file before either has pushed its drain will both convert
  it, producing duplicate articles. Drop files in on the maintenance machine,
  or accept the occasional duplicate. Note this is
  *not* what `scribe ingest drain` handles — that job works on `output/inbox`,
  which is gitignored and strictly machine-local, so it needs no coordination.
- **`capture` is coordinated by convention only.** Nothing stops two machines
  running it against the same KB. In a team KB the committed `capture` block
  is ignored, so capture runs only where `scribe.local.yaml` (or
  `SCRIBE_SELF_CHAT_ID`) opts that machine in; two opted-in machines both
  capture. Its cursor, `scripts/imessage-state.json`, records captured URLs
  and is committed, so a machine that has pulled it skips URLs already taken.
  It has no conflict handler, though, so two machines capturing between pulls
  can ingest the same URL twice and conflict on that file.

## Operating rules for a multi-writer KB

1. **One machine owns maintenance.** Throttle the uncoordinated mutators
   everywhere else with `each.cadence` in that machine's gitignored
   `scribe.local.yaml`. The
   [runbook](https://getscribe.dev/setup.md#one-kb-on-several-machines) has the
   block to paste. Leave `dream` enabled everywhere — the lease makes it safe,
   and the weekly cycle still runs when your main machine is asleep.
2. **One machine owns capture.** On macOS, Messages is synced across devices, so
   every Mac signed into the same account sees identical messages. Capturing on
   two ingests URLs twice whenever both capture between pulls, and both rewrite
   `scripts/imessage-state.json`, which has no conflict handler. The per-machine Full Disk Access grant is a
   useful forcing function — simply never run `scribe fda` on the others.
3. **Match git's pull behaviour to cron's.** scribe always pulls with
   `--rebase --autostash`; a hand-run `git pull` does not, and fails on a
   diverged clone. On every writer:

   ```sh
   git config pull.rebase true
   git config rebase.autoStash true
   ```

   With the merge driver registered, that hand-run pull merges KB files the
   same way cron's does.

4. **Stop cron before any manual git surgery.** `scribe cron uninstall`, do the
   work, verify, `scribe cron install`. On Linux that command only removes macOS
   LaunchAgents — it prints success while cron keeps firing. Comment out the
   scribe block in `crontab -e` instead, and restore it afterwards. scribe holds
   still during a rebase or merge you started (sync pauses, `commit` stages
   nothing), but a reset or branch switch can still race a job that is already
   running.
5. **Credentials never go in a KB.** Provider keys live in
   `~/.config/scribe/config.yaml` or the environment, per machine.

## Divergence is normal

`git status` showing both ahead and behind on a second machine is the expected
steady state, not damage. Reconcile with a rebase, and finish it in one sitting:

```sh
scribe cron uninstall                     # nothing can commit while you work
git branch backup/$(git rev-parse --short HEAD)   # free; do it before deciding
git log --oneline origin/main..HEAD       # what is local-only
git diff --stat origin/main...HEAD        # what it actually changed
git status                                # uncommitted work? see the warning below
```

Rebase, and finish it in one sitting:

```sh
git pull --rebase --autostash
# if it pauses: git rebase --continue, or git rebase --abort
```

If the local commits turn out to be only bookkeeping, resetting is faster than
rebasing:

```sh
git reset --hard origin/main
```

**Read this before you reset.** "Bookkeeping" means commits that touch *only*
`wiki/_index.md`, `wiki/_backlinks.json`, `wiki/_digest.md`, `wiki/_hot.md`,
the lease, the ledger, `log.md`, or a `last_scan` bump. A commit subject
beginning `auto:` is **not** noise — that is where extracted articles land, and
resetting past it destroys model output you already paid for. `reset --hard`
also discards uncommitted tracked changes, which is where articles held back by
the secret gate sit. When in doubt, rebase; the backup branch above is your
undo either way.

Verify before letting cron near it again:

```sh
git symbolic-ref -q HEAD >/dev/null && echo "HEAD attached" || echo "DETACHED — stop"
for d in rebase-merge rebase-apply; do
  [ -d "$(git rev-parse --git-path $d)" ] && echo "REBASE STILL RUNNING — stop"
done
git grep -l '^<<<<<<<' || echo "no conflict markers"
git push && scribe doctor
scribe cron install
```

## Two readings that look like failures and are not

- **`scripts/projects.json — 0 projects` on a new machine.** Discovery only
  enrolls a path that exists on disk. A fresh machine has the session history but
  not the repositories. Clone the repositories you will work on there, re-run
  `scribe sync --discover`, then `scribe projects review`. Session mining stays
  at `0 pending` until projects exist.
- **A lower qmd file count than your other machine.** Derived artifacts are
  gitignored and do not clone. Compare a clone against
  `git ls-files '*.md' | wc -l`, never against the other machine's total.

Freshness warnings reading `never run` clear themselves once cron has fired once.
