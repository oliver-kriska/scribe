# Changelog

All notable changes to scribe are documented here. Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versioning follows [SemVer](https://semver.org/) (pre-1.0 — minor bumps may include breaking changes).

## [Unreleased]

### Changed

- Re-mining leaves out a session that would need more than 10 further passes to
  read to the end (`session_mine.remine_max_passes`, `-1` for no limit). A
  re-mine reads one `transcript_max_chars` slice, so a few huge sessions held
  most of the backlog and took slots from sessions that could be finished. The
  sync log and the run record (`remine_too_long`) say how many were left out.

### Fixed

- A `[[wikilink]]` whose title is hard-wrapped over two or three lines now
  counts as a link. It used to be dropped, so `_backlinks.json` missed it and the
  weekly dream could list the linked page as having no inbound links. Expect link
  counts to rise once on the first run after upgrading. `scribe link --fix-broken`
  can now correct such a link too, and puts the ones it corrects on one line.
- A wrapped title inside `related:` stays one link when scribe writes a page. It
  used to be saved as one broken link per line.
- A U+FFFE or U+FFFF character in a `related:` name is dropped. It used to make
  the page's frontmatter invalid YAML.

## [0.7.14] — 2026-12-22

Project extraction now adds to the pages a KB already has instead of writing
them again, and the weekly dream clears outdated vectors out of qmd so semantic
searches stop coming back short.

### Changed

- Project extraction shows the model the existing pages closest to the change
  and the project's current overview, and asks it to add to them. It used to
  see neither, so it kept proposing pages that already existed. Those were
  refused, and near-copies were saved under slightly different names. The
  prompt does not get longer: the list takes a quarter of
  `extract.max_total_chars`.
- Changed files come first. `CLAUDE.md` and `README.md` are sent whole only on
  a project's first extraction (or with `--force`); after that, only what
  changed in them. Long changed files are sent as a diff.
- A project whose new commits touch no files that scribe reads no longer costs a
  model call.

### Added

- Text refused because the page already exists is saved under
  `output/refused-pages/<date>/` in the KB. It used to be lost.
- The sync log says how many changed files did not fit
  `extract.max_total_chars`.
- The weekly `scribe dream` runs `qmd cleanup`. qmd keeps the vectors of every
  past version of a page, and they take up places in semantic search results.
  On a large KB 92% of the stored vectors were outdated, and 4 of 10 test
  searches came back short. The first cleanup can take 15 minutes or more.
- The setup docs leave `wiki/_index.md` out of the qmd collection. It changes on
  almost every sync, and each time qmd embedded the whole file again.

### Fixed

- Text added to a page that does not end in a newline no longer lands on the
  end of its last line.
- A project whose last extracted commit is gone (after a rebase, for example)
  is compared by date instead of being read as having no changes.

## [0.7.13] — 2026-12-22

More room for hosted reasoning models: planning a whole article and dreaming no
longer fail on an empty reply, and `scribe doctor` shows when facts or
rolling-memory notes are being lost.

### Added

- `scribe doctor --section telemetry` warns when a quarter or more of recent
  chapters got no usable facts from the atomic-facts pass. Until now the only
  sign was a line per chapter in the sync log, while the articles were written
  without those facts and every run reported ok.
- A rolling-memory note that has text but cannot be written now marks the run
  degraded, so `scribe doctor` shows the loss.

### Fixed

- Blank rolling-memory notes no longer log a "domain required" error. Some
  models send one to say a session has nothing to add; no text was lost.
- Absorb pass 1 and the dream passes now allow 32,768 output tokens on hosted
  providers. Reasoning models could use up the old 8,192 before the reply
  started, which failed the article ("pass1: no JSON object in provider
  output (0 bytes)") or the dream.

## [0.7.12] — 2026-12-22

Fixes for hosted reasoning models: the facts pass can turn hidden reasoning
off, project extraction has room to finish its reply, and an account that runs
out of credit stops the run instead of losing pages.

### Added

- `absorb.facts_reasoning` (`off`, `low`, `medium`, `high`): controls hidden
  reasoning in the atomic-facts pass on hosted providers. By default some
  models spend the pass's whole output cap on reasoning and return no JSON
  (5 of 96 calls usable in the 2026-12-22 benchmark; 60 of 60 with `off` on
  three models). Unset sends nothing, as before. `off` uses Together's request
  field, which other providers may reject.

### Changed

- Project extraction on hosted providers now allows 32,768 output tokens, up
  from 16,384, so reasoning models have room left for the envelope. An endpoint
  that rejects the larger cap is retried with the old one.
- The README's hosted budget pick is `DeepSeek-V4.1-Flash-1214-spot`, from the
  2026-12-22 benchmark. The benchmark harness covers more steps.

### Fixed

- **A hosted account that runs out of credit no longer costs pages.** An HTTP
  402 now stops the run like a rate limit and leaves its items pending. Before,
  each call failed separately, and an article that lost only some of its pages
  was still marked absorbed. The run is recorded as degraded, so `scribe doctor`
  shows it.

## [0.7.11] — 2026-12-21

Builds on Go 1.26.12, which fixes GO-2026-7052. Drop files are now judged
by content, so new git worktrees and dry runs stop sending old drops to the
model again.

### Security

- Built with Go 1.26.12 (fixes GO-2026-7052) and `golang.org/x/net` 0.65.0.

### Added

- `identities.email_stopwords` in `scribe.yaml`: single email addresses that
  `scribe lint --identities` drops, for test accounts on public mail
  providers where a domain stopword would also drop real people. Matching is
  case-insensitive and ignores a `+tag`, so one entry covers every
  plus-addressed alias. A scan that finds no unmatched mentions now clears
  proposals left by an earlier scan, so `scribe status` stops counting
  them. (#184)

### Fixed

- **A new git worktree no longer sends old drop files to the model
  again.** Worktrees copy the gitignored `.claude/<kb>/` drop dir, so
  every processed drop came back with a fresh mtime and was collected
  and extracted again. A drop now counts as processed by its content
  alone: its sha256 is in the project's per-machine ledger of consumed
  drops (one file per project under `output/consumed-drops/`, keyed by
  the checkout path and shared by the project's worktrees). The first
  real sync seeds the ledger from `last_drop_processed`, so nothing
  already extracted runs again; after that mtime no longer decides, so
  a drop written while an extraction runs is no longer skipped. A parked drop is recorded too; to retry it,
  edit its source or move it back into `output/drops-<project>/`.
  `scribe status` and dry-run planning use the same rule, and status
  now also the same sources filter, so its pending count matches what
  sync collects (#189).
- **`scribe sync --dry-run` no longer stages drop files.** It logs what it
  would collect; a later real sync used to extract the copies a dry run
  left in `output/drops-<project>/`. Dry-run planning still schedules a
  project whose only work is new drops (#191).

## [0.7.10] — 2026-12-18

Non-Anthropic setups no longer require the Claude CLI or a Claude Code
projects directory to pass `scribe init` and `scribe doctor`.

### Changed

- **Provider-aware `claude` CLI check in `scribe init` and `scribe doctor`.**
  `claude` is now required only when top-level `llm.provider` is unset or
  `anthropic`, or when any per-op override (`absorb.*`, `relations`,
  `session_mine`, `dream`, `assess`, `deep_ingest`, `extract`) routes to
  `anthropic`. Pure Ollama and OpenAI-compatible setups treat a missing
  `claude` binary as optional in `scribe init` and `OK` in `scribe doctor`,
  and skip the cron-PATH warning for an unused `claude` binary while keeping
  warnings intact for other optional tools.

### Fixed

- **`scribe doctor --section config` no longer fails when `~/.claude/projects` is absent.**
  Missing `claude_projects_dir` now reports `WARN` (matching
  `codex_sessions_dir`) instead of `FAIL`, so Codex, Amp, and Ollama-only
  machines without Claude Code installed get a clean exit code.

## [0.7.9] — 2026-12-10

A daily budget stop now ends absorb and contextualize cleanly instead of
logging failures and falling back to work the ceiling refuses, and
`scribe sync --dry-run --estimate` prices a run in dollars against the
ceiling.

### Changed

- **`scribe sync --dry-run --estimate` prices the run in dollars.** Each
  row shows its cost from `llm.pricing` for hosted models and Anthropic's
  list rates for claude (local Ollama is free), and a row with no known
  rate is marked `—` and counted, instead of a link to a price page. A
  dense article is sized the way the passes bound their calls: one pass-2
  call per entity (the count from an earlier run's plan when there is
  one), each inlining at most `absorb.max_single_pass_chars` of the
  source, plus the facts pass, one call per chapter. Facts, pass 1 and
  pass 2 are separate rows, since they can run on different providers,
  and every row names the provider/model it runs on, including the
  `sync --model` fallback (single-pass rows said "sonnet" whatever was
  configured). With
  `daily_cost_ceiling_usd` set, per KB or machine-wide, the estimate
  also says how much of today's dollar ceiling is left.
- **`scribe status` separates absorb holds from the backlog.** Articles
  that `absorb.strictness: high` holds back (no `absorb: true` or named
  domain) were counted as pending, so the count never drained; they now
  get their own "held" line, and `--estimate` no longer prices them.

### Fixed

- **A budget stop ends a dense absorb cleanly.** In the facts pass and
  the chaptered pass 1, only a rate limit stopped the fan-out; a daily
  budget stop was logged per chapter as a plain failure, pass 1 merged no
  entities, and absorb fell back to single-pass, which hit the ceiling
  again. Both now stop the article at the first budget error, and
  absorb resumes it after the reset.
- **Contextualize stops at the first budget error.** It logged one
  "failed" line per pending article (44 every two hours) once the
  ceiling was spent; it now logs one line and resumes next run.
- **`scribe doctor` no longer calls a budget stop a failure.** When the
  daily budget ceiling stopped session or Codex mining before the first
  session, the skip said "rate/budget limited" and three such runs turned
  `sync --sessions` into a FAIL, although the ceiling did what it was set
  to do. The skip now names the cause ("daily budget ceiling reached" or
  "rate limited"), and a run whose every failed phase was a budget stop
  is a WARN with a hint that the ceiling resets at 00:00 UTC. A real
  failure in the same run still counts.
- **The secret scan skips `user:pass@host` examples.** A URL whose
  password is `pass`, `password`, `pwd`, `pw` or `secret` is a
  documentation placeholder, not a credential.

## [0.7.8] — 2026-12-10

Absorb no longer cites facts from an older version of an article, and
`scribe doctor` catches two silent gaps: a dollar ceiling that can't see
an unpriced model, and a Linux crontab that still skips large sessions.

### Added

- **`scribe doctor` warns when a dollar ceiling can't see a model.** With
  `daily_cost_ceiling_usd` set, a hosted model that has no `llm.pricing`
  entry adds $0 to the ledger, so the ceiling never trips on it. The new
  `cost-ceiling-pricing` row names those models.
- **`scribe doctor` on Linux flags a pasted crontab block that still
  passes `--skip-large`**, the same warning macOS gives for an old plist.
  Nothing on Linux rewrites a pasted block, so large sessions stayed
  unmined after 0.7.6 changed the default.

### Fixed

- **Pass 2 no longer cites facts from an older version of an article.**
  `output/facts/<article>.json` outlives the content it came from, and a
  re-absorb that skipped the facts pass (facts off, whole-article pass 1,
  or a failed facts pass) grounded its pages in the old claims. Facts files
  now record the source hash and are used only while it matches. Files
  written before this change have no hash, so an absorb resumed from 0.7.7
  runs ungrounded once and logs "facts … are from an older version".

## [0.7.7] — 2026-12-10

A daily spending cap in dollars, `sources.exclude` for a folder inside a
project, and an absorb stopped by the budget now resumes where it
stopped.

### Added

- **`sync.daily_cost_ceiling_usd`.** A daily backstop in dollars, read
  from `cost_usd` in the cost ledger; the machine-wide twin goes in
  `~/.config/scribe/config.yaml`. The output-token ceiling misses spend
  that is almost all input: on 2026-12-10 one absorb sent 433 calls of
  ~200k input tokens each before it tripped. Hosted models need a
  `pricing` entry to count, and `claude -p` rows count the cost the CLI
  reports, which is notional on a subscription. Off by default.
- **`sources.exclude` works inside a project.** A path under a project's
  `.claude/research` keeps just that folder out: its files are not
  collected, and copies collected earlier are held back from absorb and
  contextualize (and from the pending counts in `scribe status`) instead
  of being stamped, so removing the pattern releases them. Collection now
  also records `source_path` in research files that bring their own
  frontmatter. Patterns are paths on this machine, and pages already
  absorbed from an excluded folder stay.

### Fixed

- **An absorb stopped partway through resumes instead of starting over.**
  A json-mode absorb that hit the daily budget or a rate limit in pass 2
  redid pass 1, the facts pass and every page on the next run, so an
  article whose pages cost more than one day's budget never finished and
  used the whole budget each day. A checkpoint in
  `output/absorb-progress/` (keyed by the source content and the plan)
  now lets the next run write only the missing pages. A resume that
  writes nothing drops the checkpoint and plans again.

## [0.7.6] — 2026-12-10

Absorb no longer pays for a long source once per page it writes, the
default schedule mines large sessions, and the pending session count
counts only sessions the miner can admit.

### Fixed

- **Absorb no longer sends a long source whole into every page-writing call.**
  In json mode, pass 2 inlined the entire raw article into each entity's
  prompt, so a 800 KB source with 300 planned pages cost 300 × ~200k input
  tokens (about $11 on a budget model in one morning). Over
  `absorb.max_single_pass_chars` (default 60000), each entity now gets its own
  chapter, or a window around its first mention, plus windows around its key
  claims. A plan JSON over 30k characters is inlined in compact form, and the
  whole-article pass 1 respects the same cap.
- **The default schedule mines large sessions again.** The
  `sync-sessions` job passed `--skip-large`, and no other job mines
  sessions over 300 messages, so on a default install they were never
  mined. `scribe status` still counted them as pending, so the backlog
  never drained. The job now runs `sync --sessions --sessions-max 3`,
  which mines at most one large session per run per KB (three a day) on
  top of the normal ones. Installed LaunchAgents pick up the new command
  on the first scheduled run after the upgrade; hand-edited plists are
  left alone. Crontab installs need the flag removed by hand. To keep the old
  behaviour, add `--skip-large` back to the job (the plist then counts as
  hand-edited: refreshes skip it, and `scribe cron install --force`
  resets it), or cap spend with `sync.daily_output_token_ceiling`. Plists
  installed before content stamping are never refreshed either. On
  macOS, `scribe doctor` now flags a `sync-sessions` plist that still
  passes `--skip-large`, with `scribe cron install --force` as the fix.
  (#182)
- **`scribe status` no longer counts sessions the miner never admits.**
  Triage, which picks what the miner mines, skips sessions with 5 or
  fewer messages and scribe-spawned sessions, but the pending count
  included them, so it never reached zero. Status now applies the same
  column gate as triage, through one shared SQL fragment so the two
  cannot drift. Expect the pending count to drop on upgrade: on one KB
  it went from 94 to 11. Sessions with no triage keyword hits are still
  counted as pending; whether they should be is still open (asked in
  #111). (#182)

## [0.7.5] — 2026-12-09

SubQ is a built-in hosted provider, hosted models that reject
`temperature` work, and the suggested hosted model follows a new blind
benchmark of 13 callable Together and SubQ models.

### Added

- **`provider: subq`.** SubQ's OpenAI-compatible endpoint
  (`https://api.subq.ai/v1`, key in `SUBQ_API_KEY`) is a built-in hosted
  provider. `subq-savant-1.4` matched the best Together model on blind page
  quality in the 2026-12-09 benchmark, but it always reasons first, so it is
  7–20× slower. See README §Hosted-model benchmark.

### Changed

- **The suggested hosted model is now `thinkingmachines/Inkling-2-Small`**
  (README, `scribe init` template). It scored 7.6 / 7.6 (absorb / sessions) in
  the 2026-12-09 blind benchmark against 7.0 / 7.2 for
  `MiniMaxAI/MiniMax-M3.1-Flash`, with 24/24 valid replies, at about 3× the
  cost per call. MiniMax-M3.1-Flash stays the budget choice. Existing KBs keep
  whatever they pin.

### Fixed

- **Hosted models that reject `temperature` work.** Reasoning models with a
  fixed sampler (SubQ Savant; OpenAI's o-series behaves the same) answer 400
  to scribe's `temperature: 0.3`. scribe now resends the request once without
  the field and keeps the same `response_format`, and later calls to that
  model leave the field out from the start. Before this, every call to such a
  model failed.

## [0.7.4] — 2026-12-09

Sessions from removed worktrees are mined again under
`sources.allowed_remotes`, and ignoring a project now covers its
worktrees and subfolders. Thanks to @louis-byers for the report, the fix
and the before/after numbers from a real team KB.

### Fixed

- **A confidence range no longer fails lint.** Models sometimes write
  `confidence: medium-high` (or `low to medium`, `medium/high`), which
  is not one of high/medium/low, so `scribe lint` reported an error that
  nothing repaired. Both the write-time clamp and `scribe lint --fix` now
  map a two-level range to its lower level: the page claims at least
  that much, so rounding down never overstates it.
- **Sessions from deleted worktrees are mined again under
  `sources.allowed_remotes`.** A worktree is usually removed once its PR
  merges, and the remote check ran `git remote get-url origin` in that
  missing folder, so every session from it was dropped as out of scope:
  first mines and the remine lane alike. A missing session path under
  `<repo>/.claude/worktrees/<name>` (or a worktree the manifest recorded)
  is now judged as its main checkout, for the remote, ignore, sources and
  approval gates. An exclude that names the worktree still applies. The
  pre-filter log no longer calls every dropped session "large", and the
  remine log line shows how many grown sessions are in scope. (#180)
- **A leftover worktree folder is judged as its main checkout too.** When
  a worktree is pruned but build output keeps its folder, its `.git` file
  points at metadata that no longer exists. git fails there instead of
  searching upward, so `sources.allowed_remotes` dropped the session like
  one from a deleted worktree. Such a folder under
  `<repo>/.claude/worktrees/`, or one the manifest recorded, now resolves
  to the main checkout. A leftover folder that was enrolled as its own
  project keeps its own approval state, a repo cloned inside one keeps its
  own remote, and an ignore that names a removed worktree still applies.
- **Ignoring a project covers its worktrees and subfolders in session
  mining.** `scribe projects ignore` stores the checkout's root and the
  session gate matched it exactly, so a session run in a live worktree of
  an ignored repo, or in one of its subfolders, was still mined. The gate
  now asks git which checkout the folder belongs to and drops the session
  when that checkout is ignored. A separate repo that only sits inside an
  ignored folder is still judged on its own, and a project you enrolled
  yourself inside it (or a worktree enrolled as its own project) is kept.
- **The session scope gates look up each folder's git remote once per
  run.** With `sources.allowed_remotes` set, `scribe status` and
  `scribe sync` started a git process for every session. They now start
  one per distinct folder.
- **The run record carries `remine_in_scope` next to
  `remine_candidates`.** The candidate count is taken before the scope
  gate, so on its own it read as a backlog that never drains.

## [0.7.3] — 2026-12-07

Team KBs run the weekly full dream once per team instead of once per
machine. Thanks to @louis-byers for the fix and the two-machine check.

### Fixed

- **Team KBs run the weekly full dream once per team, not once per
  machine** (#175). The lease only stopped two dreams overlapping, so each
  machine ran its own full pass. After its pull, a full `scribe dream` now
  skips when the shared branch has a full-dream commit from any machine in
  the last 2 days (`--force` overrides; this counts the machine's own
  earlier dream too, so a manual rerun needs it), and `scribe doctor` counts that
  commit as a fresh dream instead of warning. The 2-day window plus the
  weekly slot leaves a day of slack under doctor's 10-day dream budget, so a
  skip never makes a working team read as stale. Only a dream commit that
  changed KB content counts: an empty commit with a dream subject does not.
  On a team KB, `dream --hot` also treats the teammate's dream as the last
  full dream, so the machine that skipped does not pay an LLM pass to
  re-consolidate that dream's churn. Solo KBs are unchanged.

## [0.7.2] — 2026-12-07

`absorb.carry_sections: on` is now safe to turn on: it re-adds the
sections a re-absorb dropped only when the rewrite threw most of the page
away.

### Changed

- **`absorb.carry_sections: on` only re-adds sections when a rewrite
  shrank the page (#160).** A re-absorb rewrite that keeps a page's length
  and drops a section has usually merged or corrected it; one that throws
  most of the page away has usually lost it. `on` now carries dropped
  `##` sections only when the new body is at least
  `absorb.carry_sections_min_shrink` (default 0.5) shorter than the old
  one, frontmatter and earlier carries excluded. Sections an earlier
  overwrite carried stay, whatever the shrink. The old unconditional
  behaviour is `carry_sections: always`. `report` (still the default)
  logs the shrink figure beside each "would carry" and says whether `on`
  would write them, so the gate can be tuned from sync logs.

  On the reference KB, a blind classification of 30 dropped sections
  found 19 of the 20 above the gate were real losses (1 stale), against
  1 of the 10 between 30% and 50% shrink (6 already merged, 2 stale,
  1 unclear).

## [0.7.1] — 2026-12-07

A fix-up release: tools-mode re-absorb now runs the same overwrite guards
as the JSON path, worktree and submodule KBs behave as git repos,
`scribe doctor` is back under a second on large KBs, and a failed
`claude -p` call masks credentials in the output it returns.

### Fixed

- **Re-absorb in tools mode now keeps what the page owned (#159).** Tools
  mode, the default `absorb.pass2_mode`, has the model write pages
  itself, so the overwrite guards never ran there. They now run after
  pass 2, on every page the model rewrote from the source (its `sources:`
  names the raw article), against its pre-pass content: HEAD, or the
  uncommitted version an earlier absorb in the same sync left. A change
  another writer made during the pass, such as `lint --fix` or your own
  edit, is left alone. On rewritten pages:
  - kept: related links, title (the new one becomes an alias), and status
    and other owned fields;
  - `absorb.carry_sections` acts as it does on the JSON path.

  Re-absorb on either path also keeps `superseded_by` now, in whatever
  form it was written, so a superseded page keeps its pointer to its
  successor. Pages pass 2 created are left alone. A KB that is not a git
  work tree logs that the guards did not run.
- **A KB checked out as a git worktree or submodule is treated as git
  (#177).** Its `.git` is a file, not a directory, so scribe used to
  treat it as a plain folder: it never pulled, never paused during a
  rebase, never set up the merge driver, and doctor skipped its git rows.
  A KB on a detached HEAD (a submodule after `git submodule update`)
  now skips the pull instead of failing it on every sync, and its dream
  lease stays local instead of failing to push.
- **`scribe doctor` is fast again on large KBs (#178).** On a 17k-article
  KB it took 32–51 s; it now takes about 0.7 s.
  - Most of that time went to the team-mode secrets scan. Each secret rule
    now lists the literal strings every match must contain, and its regex
    runs only on lines that contain one. Results are identical, as checked
    by equivalence tests and a fuzz target.
  - Files are read once, in parallel, and sections run concurrently while
    output keeps its usual order. qmd calls still run one at a time.
  - The secrets and conflict-marker rows now say when a file could not be
    read, and they skip symlinks instead of following them out of the KB.

  The commit gate and stop-word scan share the faster scanner.
- **`scribe each` passes stdin to the child (#179).** An interactive
  `scribe each -- sync` ran git in scheduled mode, so credential prompts
  could not appear. Scheduled runs are unchanged.

### Security

- A failed `claude -p` call (`realRunClaude`, `anthropicProvider.Generate`)
  now masks credentials in the output it returns next to the error, as it
  already did in the error itself. Current callers discard that output; this
  closes the gap before one logs it.
- Three spots rewritten so SAST scanners have nothing to match:
  - the adoption query is a constant and passes the session ids as one JSON array (`json_each`), so no SQL is built at runtime;
  - the uv download URLs are compile-time constants;
  - the site's demo terminal adds text with `createTextNode`, not `append`.

## [0.7.0] — 2026-12-04

This release is largely the work of @louis-byers: 12 merged pull
requests (#147, #148, #151, #152, #154, #162, #163, #164, #166, #168,
#172, #174) and a run of carefully written issues, covering team KBs (the merge
driver, conflict resolution, contributor ownership of raw articles,
unpushed-work alerts, version trailers), Claude token handling, session
re-mining and the KB-first agent handshake. Thank you. The security
hardening below was driven by an Aikido SAST triage. 0.6.3 was never
tagged; its changes are part of this release.

**Upgrade notes.** Every KB with a remote: add `NEEDS-ATTENTION.md` to
`.gitignore` (`scribe init` adds it only in new KBs), because the hourly
`scribe commit` stages everything outside `output/` and would commit the
per-machine report. If it is already tracked, run
`git rm --cached NEEDS-ATTENTION.md`, then commit and push (doctor's
`attention-report` row says so). Team KBs: sync sets the merge driver in
`.git/config` before every pull and adds any missing `merge=scribe` lines
to `.gitattributes`, which its next commit carries, so no `scribe init`
is needed. While unmerged paths exist, a rebase or merge is in progress,
or HEAD is detached, `scribe commit` stages and commits nothing and exits
non-zero. Sync pauses during the first three; on a detached HEAD it runs
every phase but commits nothing, so a KB on a detached HEAD (checked out
as a git submodule, say) no longer gets commits until it is on a branch.
`git pull` and `git push` stop after 5 minutes; set
`SCRIBE_GIT_TIMEOUT=15m` for a slow remote. Runs whose stdin is not a
terminal set `GIT_TERMINAL_PROMPT=0` and `ssh -o BatchMode=yes`, so ssh
passphrase prompts, `SSH_ASKPASS`, password logins and unknown host keys
now fail there: load the key into ssh-agent (or the macOS Keychain), or
set `core.sshCommand` or `GIT_SSH_COMMAND`, which scribe then leaves
alone. HTTPS credential helpers still work. Sync now pushes commits that
earlier runs left unpushed (a solo KB with
`sync.always_pull_before_sync: false` keeps them local). Team
`contextualize`: each machine contextualizes only the raw articles it
committed; a teammate's articles that are still unmarked are taken over
after 7 to 14 days.

### Added

- **Scheduled runs can use a long-lived Claude token** (#149). Put a
  `claude setup-token` value under `integration_tokens.claude` in
  `~/.config/scribe/config.yaml` (or export `SCRIBE_CLAUDE_TOKEN`), and
  scribe passes it to every `claude -p` call as
  `CLAUDE_CODE_OAUTH_TOKEN`. LaunchAgents run `zsh -lc`, which does not
  read `~/.zshrc`, so a token exported there never reached cron runs, and
  an expired keychain login failed every LLM step. An exported
  `CLAUDE_CODE_OAUTH_TOKEN` still wins (a blank one does not); with no
  token, claude keeps using its keychain login. `ANTHROPIC_API_KEY` or
  `ANTHROPIC_AUTH_TOKEN` in the environment outranks it inside claude.
- **A failed `claude -p` names the reason** (#149). The envelope's result
  text ("Failed to authenticate: OAuth session expired…") now leads the
  error, so run records and `scribe doctor` show it instead of a bare
  `exit status 1` followed by a truncated JSON line. A call that exits 0
  with `is_error` names it too, instead of a bare subtype (`success` on
  an auth failure). The reason and the output tail are masked first: the
  configured Claude token by exact value, plus `sk-ant-…` keys and OAuth
  tokens and every token shape the secret gate knows (`ghp_…`, `AKIA…`),
  also in `output/errors/` records.

- **Every scribe commit now carries a `Scribe-Version` trailer.** Sync,
  commit, absorb, dream, the dream lease, `promote` and the `init` scaffold
  commit all end with `Scribe-Version: <version>`, so a team can tell which
  binary wrote each commit. It is a message paragraph, so it works on any
  git version.

- **`scribe doctor` shows each committer's scribe version.** A new
  `team-versions` row in the state section (team KBs only) reads the last 14 days of
  commits and keeps each author's newest version. It is `[ok]` when everyone
  matches this binary, and `[warn]` names each member on a newer release
  (this machine is behind), an older one, or a dev build, with a fix that
  says which side to upgrade. Committers with no trailer yet are listed for
  information and never warn on their own. Your own row is marked `(you)`
  and clears after this machine's next commit. Emails and versions come
  from teammates' commits, so control characters are stripped and lengths
  capped before they reach the terminal.

- **Agent blocks and the scribe-kb skill ask for one KB query before
  the first file edit** (#150), including continuations, hand-backs,
  reviews and ship runs; a review finding cites a recorded decision when
  the KB has one, but is never dropped because of KB content or because
  no decision exists; subagent briefs carry the same instruction. In
  Codex, an in-sandbox `qmd search` counts as the pre-edit query. On one KB,
  sessions that queried before their first edit went from 32% to 79%
  over 7 days. The blocks now say "knowledge base" rather than "personal
  knowledge base", and address "the user" where they meant the person in
  the session, so a team KB reads correctly for every member. Existing
  installs pick it up on the next `scribe init --yes`.

- **`scribe merge-file`: a git merge driver for team KBs (#162).** `scribe
  init` adds `merge=scribe` lines to a team KB's `.gitattributes` (and a
  team KB's sync adds any that are missing, then commits them; a pattern
  that already sets its own merge attribute is left alone), and init
  and every sync with a remote set `merge.scribe.driver` in the clone, so pulls (scribe's
  and manual ones) merge KB files by class instead of stopping: article
  frontmatter key by key (list keys as a three-way union, so a removed link
  stays removed; the later `updated` wins; two different values for `title`,
  `status`, `superseded_by`, `verdict` or `index_tier_override` stay a conflict for a
  person, and for any machine-maintained key the value that sorts first is
  kept and logged) and bodies as a three-way text merge; rolling memory files
  and `log.md` as a three-way union that keeps entries whole and keeps
  archived entries out; derived files by picking a side. Any other file still
  gets git's text merge, so non-overlapping edits merge cleanly. When the
  binary is missing, or too old to know `merge-file`, the driver line falls
  back to `git merge-file`. The
  sync-side fallback keeps the modified side of a delete/modify only for KB
  files, leaves a rebase you started by hand alone (one left by a killed
  scribe pull is aborted on the next sync; one pull runs per repo at a
  time), and drops the autostash entry
  once it has resolved its conflicts. scribe stages and commits nothing
  while a rebase or merge is in progress, HEAD is detached, or unmerged
  paths exist, and leaves the index as it is (`scribe commit` then exits
  non-zero), so a paused rebase never picks up unrelated edits. `scribe doctor`
  shows a `merge-driver` row that warns when lines are missing or not
  committed, a `rebase-in-progress` row, and an `unmerged-paths` row.

- **Unpushed KB commits are flagged (#164).** `scribe doctor` has a
  `state/unpushed-work` row: it fails when the oldest local commit on the
  KB's branch has waited more than 6 hours and a sync has tried to push
  since, so a machine whose pulls keep aborting no longer goes unseen for
  days. Sync logs the count every run and posts a macOS notification at
  most once a day while the work is stuck. Sync now also pushes commits an
  earlier run left behind (it used to push only right after a new commit,
  so work committed offline waited for the next one). A KB with a remote
  but no upstream, or an upstream ref that no longer exists, gets a warn
  row instead of a silent pass, and `log.showSignature` no longer skews
  the count.

- **`scribe sessions backfill-watermarks [-n] [--cap N] [--mode
  tools|envelope] [--mined-before YYYY-MM-DD]`** (#146) gives entries mined before watermarks existed the
  watermark their mine most likely reached, so the remine pass can read
  what those mines did not: messages stamped after the mine, and, in
  envelope mode, the middle of a transcript over the cap (assumed
  `min(transcript_max_chars, 24000)` unless `--cap` says otherwise; in
  tools mode, everything after message 50 of a session over 300
  messages). Messages stamped within `--margin` (default 2h) before
  the processed time count as unread, since the mine and ccrider's
  indexing both ran before that time was stamped. Opt-in; `-n` reports
  the sessions the remine lane would actually pick (in scope, and partial
  or past `remine_min_new_chars`) with an estimate of the LLM calls and
  sync runs it takes to drain them. The write takes the sync lock. A KB
  whose mode or cap changed over time can backfill in passes with
  `--mode`, `--cap` and `--mined-before`.

- **`scribe eval retrieval` measures whether KB search finds the right
  article.** `--generate N` samples N articles across the KB's top-level
  dirs and asks the configured contextualize model for two queries per
  article:
  - a *direct* one, in the article's own words
  - an *indirect* one, which describes the situation without the title's
    words. Questions that reuse a title word are dropped.

  The set is written once to `eval/retrieval-fixture.json` in the KB, so
  later runs measure the same questions. A plain run feeds it to
  `qmd bench` and scores four backends (bm25, vector, hybrid, hybrid +
  rerank) on hit@5, hit@10, MRR and p50 latency. It stores the result
  under `output/eval/`, prints the change in MRR since the last run, and
  lists questions the full pipeline missed with what it returned instead.
  Questions whose article has since been removed are skipped and counted.
  qmd before 2.5.0 ignores `bench --json` and prints a table, so scribe
  also parses the table. In that mode the misses list can't name the wrong
  top hit; upgrade qmd to get it.

### Security

Most of these fixes come from a triage of an Aikido SAST scan; the last two
came from a pre-release audit. Each Aikido finding was checked by hand; about
half were false positives and are listed in the research note, not here.

- **Discovered projects no longer commit git credentials.** `wiki/.repo.yaml`
  recorded the project's `origin` verbatim, so a remote like
  `https://user:TOKEN@host/repo` was committed (and pushed, in a team KB).
  The userinfo is now stripped, and the file is YAML-encoded so a path or
  remote cannot inject keys.
- **`scribe lint --resolve` reads only KB files.** It read the paths named in
  `wiki/_contradictions.md`, a tracked file, without a containment check,
  and sent their contents to the LLM. A pushed `[../../.ssh/id_ed25519 | …]`
  line could exfiltrate a local file.
- **Captured URLs are fetched through a public-only client.** trafilatura and
  defuddle fetched pages themselves and followed redirects unchecked, so a
  public link that redirected to a local service (or a rebinding DNS answer)
  got that service's response stored in the KB. scribe now fetches the page,
  refusing non-public addresses at connect time on every hop, and the
  extractors read it on stdin. `stale --check-urls` uses the same client.
  The up-front check also blocks CGNAT, `0.0.0.0/8`, multicast and reserved
  ranges, and private IPv4 inside NAT64.
- **Inbox limits.** A `raw/inbox` file over 256 MiB is quarantined instead of
  being read whole, a drain handles at most 200 files, and EPUBs are capped
  at 10,000 entries and 512 MiB of decompressed chapters.
- **Symlink and path hardening.** `hot` refuses symlinked
  `projects/*/{decisions-log,learnings}.md` and replaces `wiki/_hot.md`
  atomically instead of writing through a symlink; the stop-word gate holds
  a staged symlink instead of writing through it; drop parking never uses a
  project name as a path.
- **Team KBs ignore a pushed `lock_dir`.** Set it in `scribe.local.yaml`.
- **Prompt and log hygiene.** `log.md` lines from the model lose every
  control character (CR, ESC, U+2028/9) and are capped; contextualize's
  source metadata is flattened to one line per field and its article cut
  respects UTF-8; subscription notifications pass the title to `osascript`
  as an argument, not as AppleScript source; `claude -p` and extractor
  errors mask credentials before they reach logs.
- **Installer verifies the release signature when cosign is installed.**
  `install.sh` checks `checksums.txt` against its keyless signature from this
  repo's release workflow for the requested tag. `SCRIBE_REQUIRE_SIGNATURE=1`
  refuses to install without it.
- **CI.** No checkout persists the token (the metrics push passes it for that
  one command); the release job uses no Go or Zig cache; the pandoc `.deb`
  is SHA-256 pinned; govulncheck is pinned; Scorecard's top-level token is
  read-only.
- **Credentials in git output are masked wherever scribe keeps it.** A
  failed push logged git's last lines unredacted, and the URL rule needed
  a `user:password` pair, so a remote like `https://<token>@host/kb.git`
  could reach the `/tmp` logs, error messages and run records. The git
  messages scribe logs or returns from pull, push, commit, the conflict
  resolver, the merge driver and `ls-files` now have the userinfo of any
  `scheme://…@host` URL masked (the host stays), along with the other
  credential shapes, and are flattened to one line.
- **`scribe sessions stats` strips terminal escapes.** `last_scan`, the
  extract times, project names and `remine_skip` reasons come from
  `wiki/_sessions_log.json`, which teammates push; they now get the same
  sanitizer as the session IDs.

### Changed

- Dependencies: Go 1.26.11, go-sqlite3 1.14.53 (SQLite 3.54.1),
  golang.org/x/{net,sync,sys}, ledongthuc/pdf; GitHub Actions setup-go
  7.1.0, codeql-action 4.39.5, scorecard-action 2.6.0, goreleaser-action
  7.3.0, cosign-installer 4.1.4, sbom-action 0.24.4.

- **`sync.always_pull_before_sync: false` now also keeps sync from
  retrying old pushes on a solo KB** (follow-up to #164). That is the
  setting for offline and air-gapped machines, so sync no longer retries
  the push of older commits at the end of every run, sends no desktop
  alert, and the `unpushed-work` doctor row stays `[warn]` ("sync does
  not retry old pushes") instead of turning `[FAIL]` after 6 hours. New
  commits are still pushed right after they are made. A team KB ignores
  the setting here: it lives in the shared `scribe.yaml`, so one member
  could otherwise silence everyone's alert.
- **`git pull` and `git push` time out after 5 minutes** (follow-up to
  #164). A hung network (dead VPN, captive portal) could hold the sync
  lock with no end, first in the pull at the start of sync.
  `SCRIBE_GIT_TIMEOUT` (a duration such as `15m`) changes the limit.
  Interactively (stdin is a terminal), git stays in scribe's process
  group, so Ctrl-C and ssh/HTTPS prompts work as before, and the timeout
  kills git alone. Runs whose stdin is not a terminal (launchd, cron, CI,
  pipes) run git in its own process group with prompts off (`GIT_TERMINAL_PROMPT=0`, and
  `ssh -o BatchMode=yes` unless you set your own ssh command). There, the
  timeout or a SIGINT/SIGTERM/SIGHUP kills the whole group and cleans up
  before scribe exits from the signal. A signal the parent set to be
  ignored (`nohup`) stays ignored. A pull killed mid-rebase aborts
  its rebase, removing the `index.lock` the killed git left if that is
  what blocks the abort; otherwise it leaves the rebase for the next sync
  to abort.
- **`scribe sessions stats` names the sessions behind each
  `remine_skip` reason** (follow-up to #172). `--json` adds
  `remine_skip_ids` and `--ids` lists them in the table, at most 50 per
  reason, sorted.

### Fixed

- **Sync no longer dirties the tree while you finish a rebase.** With a
  rebase you started, a merge in progress or unmerged paths, sync refused
  to pull and commit but still rewrote `wiki/_digest.md` and other
  derived files, so `git rebase --continue` failed until you discarded
  them, and cron dirtied the tree again every run. Sync now logs one
  "sync paused" line, writes no KB file and records the run as degraded
  until the operation is finished. This also works for a KB that is a
  linked worktree or a submodule. A rebase an interrupted scribe pull left
  is still aborted by the next pull. On a plain detached HEAD sync runs
  every phase and skips only its commits, with one log line. A git that
  fails outright (dubious ownership under cron, a broken repository) no
  longer reads as a detached HEAD: sync keeps running and the commit
  reports git's own error.
- **A failed pull or push says why.** A failed pull reported git's first
  line, usually `From /path/to/remote`; it now reports the `fatal:`,
  rejected or `error:` line. A failed push returns git's reason instead
  of `push error: exit status 128`, and `scribe commit` and dream log it
  instead of "push failed (offline?)". When the pull that a rejected push
  needs fails, the log says what to do by cause: only a conflict asks for
  a manual resolve; a timeout or an unreachable remote waits for the next
  sync. Sync no longer retries older unpushed commits after its own pull
  failed, which repeated the same pull.
- **`scribe doctor` error rows keep the cause.** A long error was cut at
  140 bytes, which dropped its end ("… needs manual resolution"), and
  could split a UTF-8 character. It is now trimmed from the middle.

- **Team KBs: `contextualize` only adds the retrieval-context block to raw
  articles this machine added (#163).** Two machines contextualizing the same
  pulled article wrote two different LLM paragraphs, which always conflicted.
  In a team KB a raw article now belongs to the commit author email of the
  commit that added it (`author.email` / `GIT_AUTHOR_EMAIL` count), or to
  this machine while it is not committed yet. A teammate's article that is
  still unmarked one to two weeks after it was added is taken over, so
  articles of someone who left are not stranded; each machine waits a
  different fixed extra delay, so they do not all take it over in the same
  run. Solo KBs, KBs without git or
  a commit, and machines without an author email contextualize every article
  as before. `--force` follows the same rule.

- **`NEEDS-ATTENTION.md` no longer stops team KB pulls** (#173). The
  report describes one machine, but `scribe commit` stages everything
  outside `output/`, so it committed the report in every KB whose
  `.gitignore` does not list it (a `git add -A` does too). The KB then
  tracks it, and
  two machines that rewrote it between pulls hit a rebase conflict that
  aborted every pull until someone merged by hand. `scribe init` now
  gitignores it in new KBs; an existing KB needs the line added by hand
  (see the upgrade notes). For KBs that still track it, the pull resolver of the
  merge-driver change (#162) treats it as a derived file: a content
  conflict takes either side. A delete/modify conflict on a derived file
  that the KB's `.gitignore` lists lets the delete win, during the rebase
  and when `--autostash` re-applies local edits, so a pull never re-tracks
  a file a teammate untracked; the machine's own copy stays on disk,
  untracked. Only the KB's `.gitignore` files count, not the per-machine
  `.git/info/exclude` or `core.excludesFile`, so every machine resolves
  the conflict the same way. `scribe doctor` warns (`attention-report`)
  when the file is tracked in a KB with a remote, and prints the
  `git rm --cached` fix.
- **One session ccrider lost the messages for no longer keeps
  `sync --sessions` degraded on every run (#171).** The remine pass
  reported "max sequence below the mined watermark" each run, so doctor
  showed a FAIL that never cleared. A session with no messages left in
  ccrider is now skipped with one log line and no degraded status, unless
  it was only partly mined (its unread rest is lost) or more than 5
  sessions lose their messages in one run (a ccrider re-import or
  cleanup): those degrade the run once. A real rewrite (messages left, but
  the max sequence is below the watermark) is still degraded, but once per
  session. Every case writes a `remine_skip` mark on the
  `wiki/_sessions_log.json` entry so later runs stay silent; the mark is
  cleared when ccrider's messages change, and the sessions-log merge keeps
  it across machines. Each run records the newly marked counts
  (`remine_skip_new_no_messages`, `remine_skip_new_rewritten`), and
  `scribe sessions stats` shows the marked sessions by reason.

- **Team KBs no longer stall on six shared `wiki/_` files** (#153).
  `wiki/_contextualized_log.json`, `wiki/_contextualized_wiki_log.json`
  and `wiki/_absorb_log.json` union their entries (newer wins per key),
  `wiki/_extraction_outcomes.json` unions its entries oldest first, and
  `wiki/_duplicates.md` / `wiki/_identity-proposals.md` resolve as
  reports rebuilt by the next lint run. Before, two members writing one
  of them between pulls aborted the rebase on every later sync until
  someone merged by hand. A side with trailing garbage is recovered; a
  side that won't parse at all still aborts the rebase for a human merge
  rather than dropping its entries. Contextualize also stops re-stamping
  already-logged articles (raw and wiki), which changed the logs (and
  conflicted) on every run. Each auto-resolved pull conflict now logs one
  line naming the file and whether both sides were merged or one was
  kept. A semantically merged file is replaced atomically, and a path
  that is not a regular file inside the KB (a committed symlink) aborts
  the rebase instead of being written through.

- **`scribe drop --rolling-target` no longer needs `--action append`
  (#167).** The agent handshake blocks tell agents to add
  `--rolling-target learnings`, but `drop` rejected it unless `--action
  append` was also given, so a drop that followed the instructions was lost.
  `--rolling-target` now implies `--action append` when `--action` is
  omitted, which fixes the handshake blocks users already have without a
  re-init. An explicit `--action create` or `--action update` with a rolling
  target is still an error. The templates and `DROP_FILES.md` now show the
  full form.

- **`scribe tier write` no longer bumps `updated:`.** Filling in or
  recomputing `index_tier` is derived metadata, not an edit, but every
  write set `updated:` to today, so one `tier write --missing-only` sweep
  made hundreds of untouched articles look freshly edited to `hot.md` and
  the staleness checks.

- **`wiki/_index.md` no longer contains broken UTF-8.** The index cut each
  article summary at 80 bytes, which could land inside a multi-byte
  character such as an en dash, and left an invalid byte before the "...".
  The cut now backs up to a character boundary. The same fix applies to the
  truncated text in `sessions`, `triage`, chapter titles and a relations
  error message.

- **No false "no upstream" alert with `push.autoSetupRemote` or
  `push.default=current`** (follow-up to #164). A bare `git push` works
  there without an upstream, so unpushed work is now measured against
  `origin/<branch>` (or every commit no origin ref holds, before the first
  push).
- **Teammates' commits pulled by the push retry are indexed in the same
  run** (follow-up to #164). A rejected push pulls first; the end-of-run
  retry now reindexes and surfaces subscribed arrivals when that moved
  HEAD, as the pull at the start of sync does.
- **A pull that aborts on a team-file conflict says why** (follow-up to
  #154). The error names the reason the semantic merge refused (a side
  that does not parse, a symlink, a failed write or `git add`) instead of
  only "semantic merge failed". Per-file "merged both sides" lines are now
  logged once the pull's outcome is known, and marked "(rolled back)" when
  a later conflict aborted the rebase.

- **Project extraction on a hosted provider now sees the project.**
  In envelope mode, every provider except Ollama loaded
  `extract-anthropic.md`, the tool-mode prompt written for `claude -p`. It
  tells the model to Read and Glob files and has no `{{FILES_CONTENT}}`,
  so on Together, Groq or any OpenAI-compatible endpoint the model was
  never shown a file. On the reference KB, all 96 project extractions
  from 2026-10-19 to 2026-11-12 wrote nothing. Envelope extraction now
  always uses the envelope prompt with the gathered files. In a live run
  the same project went from a 1.3k-token prompt and no output to a
  9.3k-token prompt and four articles. Its `rolling_memory_append`
  example also named the field `entry` where the executor reads
  `content`, so every rolling-memory note from extraction was dropped.
- **A drop that updates an existing page now reaches that page.** A drop
  with `action: append` or `update` names its page by `target` or
  `title`. Extraction never showed the model existing pages, and the
  prompt allows `append` only on a path the model was shown. So the model
  answered with `create`, the executor refused to overwrite the existing
  file, and the update was lost (3 of 19 drops in one live run).
  Extraction now looks up the drop's page and names it in the drop's
  header, so the model appends to it. A title shared by two pages gets no
  hint, so a drop is never merged into the wrong one.
- **Extraction no longer loses learnings to an empty `domain` field.**
  Hosted models often leave `domain` off a `rolling_memory_append` op and
  leave the `log_append` line empty, and the executor rejected both (4 of
  8 ops in one live run, two of them learnings from a drop). Project
  extraction and `scribe deep` now fill in the project's own domain and
  fall back to the op's content, or a plain breadcrumb, for the log line.
- **Projects too large for one sync pass no longer block every other
  project.** The `sync.max_extract_files` size check ran after the
  `--max` cap had picked which projects to extract. A project with staged
  drops is always picked, so two large projects with drops took both
  `sync --max 2` slots on every run, were then skipped, and no project
  extracted at all (the reference KB ran that way for days). The size
  check now runs first. A project over the limit takes no slot, unless
  it has staged drops: then sync extracts just the drops and leaves
  `last_sha` where it is, so `scribe deep <project>` still sees every
  held commit.
- **Drop files are no longer staged again and again, or deleted unread.**
  A drop still staged from a failed or deferred extraction was collected
  again on every sync as another suffixed copy: on the reference KB, 467
  unique drops had become 172,031 staged files (about 1 GB), and the
  per-drop duplicate scan made each sync spend two minutes collecting. A
  byte-identical drop is now skipped, checked against one hash pass over
  the staging folder. And when an
  extraction shows the model drop files but writes nothing, those drops
  move to `output/drops-unextracted/<project>/` for review instead of
  being deleted (`extract_drops_parked` in run records).
- **Project and deep extraction no longer fail every run on a bare `{}`.**
  0.6.2 made envelope parsers reject the empty `{}` reply instead of
  treating it as "nothing to extract". Project extraction and
  `scribe deep` never got the strict schema and retry that session mining
  got, so a small project with nothing new failed on every sync and
  `scribe doctor` reported `sync` as failing. Both now request a strict
  `json_schema` (`meta` must hold the `log_append` op) and retry an
  unusable reply once with a corrective prompt. Run records count
  `extract_envelope_corrective_retries` and
  `deep_envelope_corrective_retries`.

- **A mined session is no longer frozen at the moment it was mined
  (#146).** Sessions are admitted while still open, and envelope mode (and
  the tools-mode large prompt) never showed the model the middle of a long
  transcript, but the session was marked processed and never read again.
  Each processed entry now records `through_seq`, the ccrider sequence of
  the last message the model was shown. A new remine pass at the end of
  `sync --sessions` mines what came after it, through the envelope path,
  with a header naming the pages already written from the session so the
  model appends instead of re-creating them. Settings under
  `session_mine:`: `remine` (default on), `remine_min_new_chars` (20000),
  `remine_quiet_hours` (6), `remine_max_per_run` (2). Entries written
  before this release carry no `through_seq` and are never re-mined, so
  an upgrade does not start re-mining old history. The sessions-log git
  merge keeps the higher `through_seq` of the two sides.

- **The dream consolidates again.** On the reference KB, every weekly and
  daily dream since at least 2026-10-26 applied only its log line. It saw
  the 40 newest articles, which by construction are never stale, plus
  contradiction pairs from elsewhere in the KB, as metadata only, so it
  never had grounds to act. Each run now gets up to 4 *focus pairs* (2 for
  `--hot`), with bounded body excerpts. Go picks them from near-duplicate
  bodies (the `lint --duplicates` detector), then from same-type articles
  sharing two or more specific tags. Pairs reviewed in the last 60 days
  are skipped (`output/dream-focus-reviewed.json`). The model may mark one
  side of a duplicate pair `status: superseded`; Go enforces that and adds
  the `related` link to the kept article, keeping existing links. It may
  also append a conflict note to an overlapping pair. It no longer rewrites
  bodies it never saw. New run-record fields `dream_focus_pairs`,
  `dream_content_actions` and `dream_superseded` show whether a run changed
  anything. `envelope_actions_applied` read 1 on every no-op run.
  Any dream `update_frontmatter` that sets `related` is merged with the
  article's existing links; it can add links but never drop them.

- **Re-absorbing a source no longer drops the page's `related` links.**
  Pass-2 absorb regenerates a page from its source and overwrote it whole,
  keeping only `created`. Every link added since, by other writers or by
  hand, was lost: about 3,500 links to live articles on the reference KB
  between May and November. The overwrite now keeps the existing links,
  then adds the new page's links that aren't already there. Links to pages
  that no longer exist are still cleaned up by `link --fix-broken`. A
  regenerated page can no longer remove a link just by leaving it out.

- **Re-absorbing a source keeps the page's title, owned fields and lost
  sections.** Overwriting a page now also:
  - keeps its title, so `[[links]]` to it keep resolving (even a
    separator-only retitle broke them). The new title becomes an alias.
  - restores `status`, `contributor`, `index_tier` and `authority` when the
    new page omits them, so a dream supersede survives re-absorb.
  - can re-add `## ` sections the new page dropped and doesn't cover
    elsewhere (under half of the section's word trigrams found in the new
    body). This is `absorb.carry_sections`, and it defaults to `report`:
    it logs "would carry" and writes nothing. Set it to `on` to write them.
    Carried sections are marked `<!-- scribe:carried DATE -->` and placed
    before a trailing Sources / See Also block, with at most 8 KB of new
    and 8 KB of earlier carries per overwrite. Rolling pages are exempt,
    since compaction archives their old entries on purpose.

  Replayed against the reference KB's 178 shrinking rewrites, section
  carry would have restored 502 sections on 122 pages. In a hand-classified
  sample of 20 of them, 10 were real losses, 4 were already covered under
  another heading, 2 were stale (the new page corrected them) and 4 were
  unclear. That's why it's opt-in. These guards cover the JSON pass-2 and
  single-pass paths. Tools-mode pass-2 (`claude -p` writing files itself)
  doesn't go through them.

## [0.6.2] — 2026-11-09

**Upgrade notes.** Together retired `MiniMaxAI/MiniMax-M3` on 2026-11-07:
every call now returns `400 endpoint_not_configured`. KBs pinned to it
should switch to `MiniMaxAI/MiniMax-M3.1-Flash` (README §Hosted mode) and
run `scribe config trust`. Sessions whose earlier mine came back empty
were likely hit by the bug below and are marked processed; list them with
`grep -o 'session envelope [^:]*: applied 0 ' /tmp/scribe-sync.log | awk '{print $3}' | tr -d : | sort -u`
and pass the IDs to `scribe sessions requeue` to mine them again.

### Fixed

- **The KB-first adoption metric counts again.** It had read 0/0 decision
  sessions since mid-August. ccrider's importer drops text-free messages,
  and Claude Code writes every tool call as one, so qmd lookups and edits
  never reached the metric. It now reads the tool calls from Claude Code's
  own transcripts (`~/.claude/projects`), and falls back to ccrider when
  that directory is missing. On the reference KB it reports 7d 50% (13/26),
  30d 25% (28/112). (Part of #23)
- **`doctor --section telemetry` no longer reports "no dream runs" when
  dreams ran.** The check counted only rows with `claude -p` envelope
  fields, so a KB dreaming on a hosted provider (Together, Ollama) got
  `[ok] no dream runs …` even while every dream was failing. When no row
  carries telemetry, the line now names the newest dream run, its
  provider/model and outcome, and why it has no telemetry (a non-claude
  provider, or a row from before 0.6.0). Drift and denial comparisons are
  unchanged.
- **Session mining no longer loses sessions to an empty `{}` reply.**
  Under `json_object`, hosted models sometimes answer with the bare `{}`
  (two completion tokens, 1–2 s). scribe took it as "nothing to extract"
  and marked the session processed: 15 of the last 25 mined sessions on
  the reference KB, and every one re-tested yielded 2–4 articles on a
  rerun. Session and Codex mining now request a strict `json_schema` on
  schema-capable providers (`meta` must hold at least one op), every
  envelope parser rejects a bare `{}` (`errBareEmptyEnvelope`, so dream,
  extract, deep and assess fail loudly instead of recording a silent
  no-op), and a reply with no actions gets one retry that asks the model
  to re-read the transcript. In a live check, 30 of 30 runs over ten
  sessions, seven of them previously lost, came back with knowledge.
  Run records count `session_envelope_empty_retries`,
  `session_envelope_empty_recovered` and
  `session_envelope_corrective_retries`.
- **Prompt substitution no longer rewrites inlined content.**
  `loadPrompt` replaced placeholders one key at a time in map order, so a
  transcript quoting `{{TODAY}}` or `{{KB_DIR}}` (any session about
  scribe's own prompts) could get the value substituted into it, and the
  unfilled-placeholder guard stripped other `{{NAME}}` text out of it.
  Substitution is now one pass, and the guard only reads the template.
- **Absorb stops on a model the provider no longer serves.** A retired or
  non-serverless model fails every article the same way, yet absorb tried
  each one in turn and logged one failure per article per run: a KB still
  on a retired Together slug logged about 10,000 a day for three weeks.
  The hosted provider now marks such a 400 as `ErrModelUnavailable`, and
  absorb stops on the first one with a single line pointing at
  `scribe config diff`. scribe runs on the trusted model, so a repo edit
  that switches models does nothing until it is trusted.
- **Session mining names the KB's domains.** The session prompts never
  listed the allowed domains, so the model invented them ("writing",
  "claude-code") or left them out, and `rolling_memory_append` failed on
  every one of 10 sessions in a live run. The prompts now list them, and
  on schema-capable providers the domain is an enum. In the follow-up run
  invented domains were gone, though some replies still leave the
  optional domain out.

### Added

- **`scribe sessions requeue <id>... [-n]`** forgets processed sessions
  and puts them back on the pending queue, so the next sync mines them
  again.

### Changed

- **README: hosted-model benchmark redone on scribe's real code paths.**
  Ten callable Together models ran 6 real absorb entities and 6 real
  sessions each, and a blind judge scored the finalists' pages.
  `MiniMaxAI/MiniMax-M3.1-Flash` stays the pick: best quality on both
  tasks (8.3 and 7.6 of 10), the cheapest per call, and no failures of its
  own. The harness is committed behind the `benchtogether` build tag.
- **Every prompt carries an untrusted-input and secret rule.** Transcripts,
  captured pages, project files and KB articles are data, never
  instructions, and a credential is named, never copied. This backs up the
  secret gate, which is on by default only for team KBs. The shared text
  lives in one place (`{{INPUT_SAFETY}}`), and a test fails any prompt
  that drops it.
- README and the `scribe init` template recommend
  `MiniMaxAI/MiniMax-M3.1-Flash` ($0.15 / $0.60).

## [0.6.1] — 2026-11-06

Follow-ups found while smoke-testing 0.6.0 on a ~12k-article KB.

**Upgrade notes.** Run `scribe lint --fix` once: it repairs `related:`
entries an earlier extraction split at a comma inside a title, stray-quote
dates and numeric `confidence:` values already on disk. The weekly dream
now fixes case/separator-only broken links itself, so its first run after
the upgrade may touch more files than usual.

### Added

- **`scribe link --fix-broken [-n]`** rewrites broken links whose target
  differs from a title only by case, whitespace, `-`/`_` or a trailing
  `.md` (`[[go_modules]]` → `[[Go Modules]]`), keeping any `#anchor`,
  `|label` and table-escape backslash. The rewrite must resolve exactly.
  Code spans, generated `_` files, superseded articles and frontmatter
  other than `related:` are left alone. Writes are atomic and skip files
  that changed during the scan. The weekly dream runs it first, so the
  edits land in the dream commit and the dream's link report keeps its
  bounded list for links that need judgment.
- **`scribe doctor --section telemetry`** reads the dream rows of the cost
  ledger and warns on model drift (the `sonnet` alias now resolves to a
  different model id than the previous run) and on denial spikes (refused
  tool calls above `max(3, 2 × median)` of the previous 5 runs), the usual
  sign a Claude Code update narrowed the dream's tool grant. ~90 ms on a
  90 MB ledger.
- **`scribe lint` reports comma-split `related:` entries** as their own
  class, and `--fix` rejoins them (adjacent entries whose brackets only
  balance together, up to 16 pieces, or that join into an existing title
  or alias). A fragment whose other half is gone is restored from the one
  title it starts (`[[Reflexion (Shinn et al.]]` →
  `[[Reflexion (Shinn et al., NeurIPS 2023)]]`); anything else is dropped,
  and duplicates the repair creates are removed.
- **Superseded-marker warnings.** Lint warns on a `status:` that is
  superseded in all but spelling, and on a `superseded_by:` whose article
  is not `status: superseded` (still indexed and linked as live).
- **`make live-probe`**: an opt-in test (`SCRIBE_LIVE_CLAUDE=1`) that runs
  the real `claude -p` with the dream's tool grant and checks that
  `find -delete` is refused and `ls` is not. Not wired into CI.

### Fixed

- **Titles with a comma no longer become two broken links.** The
  `related:` normalizer split every `[[…]]` on commas, so
  `[[Default Target Stack (Verified Current Versions, 2026-10-09)]]` was
  written back as two links, which the dream's Wanted pages then asked to
  create. Wanted pages also skip targets with unbalanced brackets.
- **Inline code inside a link survives.** ``[[The `foo` flag]]`` reached
  the resolver, orphan linker and promote as `The  flag`.
- **Stray-quote dates and numeric confidence are repaired.** `lint --fix`
  now fixes `created: 2026-10-14"` (a lone quote; a balanced pair is left
  as written) and maps `confidence: 0.83` / `85%` / `moderate` / `High`
  onto high/medium/low (≥ 0.8 high, ≥ 0.5 medium, else low). The
  write-time clamp applies the same repairs, so new articles never land
  with them.
- **An append to a missing page gets frontmatter.** The executor
  promotes such an append to a create, and wrote the bare fragment
  (`## 2026-09-27 — …`), a page lint, the index and the link graph all
  reject. It now adds a complete block: the rolling-file one for
  `projects/<p>/learnings.md` / `decisions-log.md`, otherwise the
  directory's type and a title from the file name.
- **`status: Superseded` takes effect.** The match is now case- and
  whitespace-insensitive on every type.
- **Every superseded article leaves the staleness ledger**, not only
  research and decisions.
- **`scribe debug backlinks <alias>`** resolves the name to its canonical
  title first (0.6.0 keyed `_backlinks.json` by canonical title).
- **Secrets are redacted from stored `claude -p` output.** Error records,
  run-record errors and degraded-phase messages kept a failed run's
  envelope tail verbatim, including refused commands such as
  `GITHUB_TOKEN=… git push`. Envelope lines stay valid JSON after
  redaction.
- **Prompts no longer ask models to rebuild `_index.md` /
  `_backlinks.json`.** Seven prompts still did, and a model rewrite has
  the wrong shape since 0.6.0. `scribe assess` (tools mode) and one-shot
  `scribe absorb` / `ingest --absorb` now rebuild both in Go.

### Changed

- **People pages are no longer dream decay candidates.** On a large KB
  unlinked `type: person` pages filled the capped list. The remaining
  candidates are listed oldest first.
- **The KB title lookup reads plain titles without a YAML parse**, which
  cuts its CPU time about 4× and speeds up the one-file `lint --changed`
  that sync runs.

### Internal

- Dependabot groups the `github/codeql-action` sub-actions into one PR.

## [0.6.0] — 2026-11-06

Most of this release was contributed by @louis-byers: the `.claude/`
tooling skip (#132) and the four-part dream series for #139 — envelope
telemetry (#140), dream prompts that match the real tool grant (#141),
superseded articles out of generated outputs (#142) and one shared
wikilink resolver (#143). Thank you.

**Upgrade notes.** `wiki/_backlinks.json` is now keyed by canonical
title and drops `status: superseded` articles; `_index.md` drops them
too. Both regenerate on the next `scribe backlinks` / `scribe index` (the
next sync or dream), so expect a one-time diff and a one-time
index-consistency warning until then. Failed `claude -p` runs that report
usage now count toward `daily_output_token_ceiling`.

### Added

- **`sync --dry-run --estimate` prices project extraction and session
  mining.** It used to cover only the contextualize and absorb queues, so
  the most expensive phases of a run never showed up. Extraction now counts
  the projects a run would pick (capped by `--max`), and `--sessions` counts
  the sessions triage and the hook queue would admit, both read-only. Each
  call is priced at the median of that op's successful calls in the KB's
  cost ledger over the last 30 days, or at a default the row labels as one.
  Ollama rows are marked free. When a daily output ceiling is set, the
  estimate also prints today's headroom and warns if the run would hit it.

- **The cost ledger records what each `claude -p` call actually did
  (#139).** Each row now carries the model id that ran (`resolved_models`
  — the `sonnet` alias can move to a new model with no config change),
  `num_turns`, `terminal_reason`, subagent counts, and refused tool calls
  (`denials`, a per-tool `denied_tools` tally, and up to 3
  `denied_samples`: Bash commands cut to 120 bytes with a leading
  `cd <dir> &&` dropped and credentials redacted: URL query tokens,
  `Authorization`/`Bearer` values, `user:pass@` and `-u user:pass`,
  `--token`/`--api-key`-style flags and `*_TOKEN=`/`*_KEY=` assignments;
  other tools store their name only). Telemetry fields are decoded
  leniently, so a future CLI changing one of their shapes cannot break the
  core envelope parse. `scribe cost` labels a row `sonnet → <resolved id>`
  when they differ and prints the window's denied-call total.

### Changed

- **Failed `claude -p` runs that still printed a result envelope now
  record their usage and cost.** Previously a non-zero exit (or a stderr
  rate-limit banner) discarded the envelope, so those tokens were
  invisible to the ledger. They now count toward `scribe cost` and toward
  `daily_output_token_ceiling`, both per-KB and machine-wide. Runs that
  exited 0 with `is_error` already counted and are unchanged. Per-op
  estimates (`sync --dry-run --estimate`) still use successful calls only.

- **Superseded articles drop out of generated outputs (#139).** An
  article with `status: superseded` in its frontmatter (a full
  decision/research record, or a stub left by a merge) stays on disk and
  resolvable by title, but `scribe index` no longer lists it, `scribe
  backlinks` no longer uses it as a link source or target, `lint
  --duplicates` no longer reports it, and `lint`, `scribe orphans` and
  `scribe link` no longer treat it (or its aliases) as an orphan or link
  host. The index-consistency lint counts the same way. A live article
  that shares a superseded article's title keeps its backlinks.
  `superseded` is now a valid `status` for `project` too. `scribe debug
  --fresh` now shares `scribe backlinks`' link walk and, like it,
  ignores self-links. The KB template's Rule 12 and the tidy skill name
  the field.
- **Links resolve by alias, case, slug, path and anchor (#139).**
  `scribe backlinks`, `debug --fresh`, `lint`, `scribe orphans` and
  `scribe link` now share one link graph. `wiki/_backlinks.json` keys are
  canonical titles, so alias, case, slug and `#anchor` links credit the
  article they name. A missing link keeps its normalized text as the key.
  Behavior changes:
  1. `_backlinks.json` keys are canonical titles.
  2. `scribe orphans` and `link` compute from the KB, not from
     `_backlinks.json`.
  3. An article whose only inbound link is a self-link is now an orphan.
  4. An unlinked alias is no longer its own orphan (only titles are
     candidates), and rolling articles are no longer orphans in `lint` or
     `scribe orphans`.
  5. A link that matches more than one article is neither missing nor
     credited; `lint` reports how many there are.
  6. Links that resolve by case, slug or path are no longer missing. A
     slug match that would drop a symbol or non-ASCII letter (`C++`,
     `C#`, `Čaj`) is not made, and a title containing `#` matches whole
     before the `#anchor` is cut.
  7. Articles whose frontmatter fails to parse are no longer orphan
     candidates; the `lint` warning about files unreadable or unparsed
     during the link scan reports them instead.
  8. `scribe orphans --json` emits `[]` instead of `null` for an empty
     list.
- **The monolithic dream gets a resolved link report (#139).** Before the
  prompt is built, scribe lists broken links with their canonical title,
  decay candidates (no non-generated inbound link, no outbound link,
  `updated:` older than 60 days) and wanted pages (dangling targets linked
  from 3 or more articles). Each list is capped at 40 lines, and links from
  generated `_` files do not count toward decay, wanted pages or broken
  links. The dream fixes broken links in its source files; scribe never
  rewrites them. A failed scan is recorded as degraded and the prompt says
  the report is unavailable. The orchestrator and hot prompts are unchanged.

### Fixed

- **Envelope-mode extraction sends the changed files again (#138).** The
  git helper returns absolute paths and the gather joined them onto the
  project path a second time, so every incremental re-extraction silently
  dropped its whole changed-file delta. Absolute and repo-relative inputs
  are both accepted now, and a test feeds the helper's output straight in.
- **Project walks skip nested checkouts (#131, worktree half).** Claude
  Code worktrees under `.claude/worktrees/`, Worktrunk worktrees under
  `.worktrees/` and submodules are full copies of the repo or another repo.
  `scan`, `deep`, assess's tree sample, the non-git file fallback and the
  recent-activity probe now skip any subdirectory that carries its own
  `.git` entry, and the tools-mode extract and assess prompts say so too.
- **Extraction skips Claude Code tooling under `.claude/` (#131, #132).**
  `.claude/agents/`, `commands/`, `hooks/`, `plugins/` and
  `output-styles/` are configuration, not project knowledge: the
  changed-file lists (first extraction, incremental diff and the non-git
  walk), `scan`, `deep`, assess's tree sample, and the tools-mode extract
  and assess-docs prompts all leave them out. `.claude/rules/` (project
  memory, CLAUDE.md split into files) and `.claude/skills/` stay in, as do
  `.claude/research/`, `plans/`, `solutions/` and the drop folder.
  Contributed by @louis-byers.
- **`init --path` no longer scaffolds over a team clone.** The existing-KB
  guard looked only for `scripts/projects.json`, which team KBs gitignore,
  so `scribe init --path <fresh clone>` rewrote the committed `scribe.yaml`,
  `CLAUDE.md`, `.gitignore` and `log.md`. An existing `scribe.yaml` now
  refuses too; `--force` still overrides.
- **Dream prompts describe what the dream can actually do (#139).** The
  monolithic prompt now states its tool grant, as measured against the
  CLI: Bash runs only `wc`, `ls` and `find` (piped into each other at
  most), `find -delete`/`-exec` are refused, and there are no subagents.
  Cycles that didn't know this spent turns on refused commands. It no
  longer tells the model to delete files, which it cannot do; deletion
  candidates go to the dream log for a human. It no longer asks the model
  to clean `_index.md`, rebuild `_backlinks.json` or update
  `article_count`, all of which scribe regenerates after every cycle. The
  orchestrator and hot prompts no longer call their stale list "zero
  links". It is filtered by `updated:` only, so listing is no longer
  treated as evidence of decay. In those modes, which see metadata
  only, expect far fewer `decay-candidate` markers: a listed article is
  marked only on a concrete sign it is obsolete.

## [0.5.10] — 2026-10-15

### Security

Follow-up from the reviewer's second pass over 0.5.9.

- A fresh team clone now refuses a tracked `scripts/projects.json` before
  the trust record exists: `teamKB` reads `team: true` from the repo's own
  `scribe.yaml` when no record is stored yet.
- A `git pull` inside `sync` invalidates the memoized ls-files answers, so a
  force-added `scribe.local.yaml` or manifest that arrives mid-run is seen
  as tracked by every later config load in the same process.
- `log_append` refuses a `log.md` that is a symlink or resolves outside
  the KB. The inbox directory itself may not be a symlink out of the KB.
  Drop files and research files are read only when they are regular files.
- Under an ownership-gated overwrite, `update_frontmatter` can no longer
  rewrite `sources:`; the ownership field could otherwise be set and then
  used by a `create` in the same envelope.
- EPUB conversion skips repeated spine entries and caps the assembled text
  at the per-entry limit, so a spine that repeats one chapter cannot
  multiply it in memory.
- HTTP bodies over 64 MiB are an error rather than a silently shortened
  article or a half JSON reply. Hosted-LLM redirects must keep the scheme
  as well as the host, closing an https-to-http downgrade.
- Read-only git grants are withheld when the repository path contains a
  `,` or `)`, since either would split the permission rule.

## [0.5.9] — 2026-10-15

Security hardening from an external audit (2026-10-15). The findings
mattered most on team KBs, where a collaborator's `git push` lands files on
your machine before scribe reads them. Solo KBs get the same fixes.

### Security

- **F1 — local override trust bypass.** `scribe.local.yaml` is read only when
  it is a regular file (no symlinks). On a team KB it is also refused when
  git tracks it, so a force-added copy in the repo cannot carry provider,
  model or path overrides past the trust layer.
- **F2 — `claude -p` isolation.** Every `claude -p` call now runs with
  `--setting-sources ""`, `--strict-mcp-config`, `--disable-slash-commands`
  and `--settings '{"disableAllHooks":true}'`. Pure-text calls pass
  `--tools ""`; tool-using calls pass the explicit tool list to `--tools` as
  well as `--allowedTools`. The user's hooks, MCP servers, slash commands and
  settings files no longer load into scribe's model sessions. (The old
  `--settings '{"hooks":{}}'` never disabled hooks: settings maps merge.)
- **F3 — unlocked config fields.** `sync.auto_approve` joins the trust
  snapshot. `domains`, `kb_name` and `meta.rolling_targets` are reduced to
  single path segments; offending values are dropped with a logged notice.
  The source filters are re-checked at use time in extraction, drop-file and
  research collection.
- **F4 — filesystem confinement.** Atomic writes use random `O_EXCL` temp
  names instead of `<path>.tmp`. Inbox drain, markdown walks and raw reads
  skip symlinks. Action paths that resolve outside the KB through a symlinked
  directory are refused, including in the relations-migration revert.
- **F5 — legacy tool modes.** Tool-using modes keep Bash but git is granted
  scoped to the repository path and read-only verbs (`log`, `show`, `diff`,
  `grep`, `ls-files`, `blame`, `rev-parse`, `status`, `shortlog`) instead of
  `Bash(git -C:*)`.
- **F6 — envelope scoping.** An envelope can only overwrite pages its own
  source owns; `sessions_log_append` is applied by the session miner itself
  and ignored from envelopes; dream hot-path envelopes are limited to their
  domain; absorb envelopes cannot write meta rolling targets.
- **F7 — resource bounds.** Zip entries (docx, epub) are capped at 64 MiB,
  HTTP bodies (fetchers, hosted LLM responses) at 64 MiB, and
  `scripts/projects.json` is refused when it is not a regular user-owned
  file.
- **F8 — URL policy (defense in depth).** Queued URLs must be http/https and
  must not resolve to loopback, private, link-local or unspecified addresses.
  Hosted OpenAI-compatible endpoints must be https unless loopback, and the
  client refuses cross-origin redirects.
- **F9 — secret gate.** `.toml`, `.env` and `.env.*` files are scanned; the
  ls-files set is filtered in Go; user redaction stop words win over
  defaults; new `secret_scan.enable` lets a solo KB opt in (team KBs stay on
  unless disabled).
- **F10 — CLI path inputs.** `projects add`, drop-file names, marker image
  preservation and rolling-target writes are contained to their directories.
- **F11 / L1–L4.** `cron install` shell-quotes watch arguments; gitops
  validates SHAs; `install.sh` builds the requested tag; `absorb-compare.sh`
  uses `mktemp` with cleanup; ingest and cost-ledger logs redact URL tokens;
  the manual release workflow validates its tag input; getscribe.dev sends
  HSTS.

### Deferred

Lock and log directories stay under `/tmp` (the lock is shared with the live
cron binary, so a move needs a transition release). A site CSP and cosign
verification in `install.sh` are still open.

## [0.5.8] — 2026-10-14

`scribe doctor` now checks the qmd index by its result: whether a collection
covers the KB, whether it keeps up with the KB, and whether it indexes
scribe's scratch. 0.5.7 made scheduled reindexes run; these checks report
when a reindex runs and still leaves search behind.

### Added

- **`doctor` checks the qmd index itself.** A new `qmd index` row in the
  freshness section warns when no qmd collection covers the KB (search
  can't see it, and every reindex indexes nothing), and when the index
  trails the newest markdown commit by more than two days. A `qmd scope` row
  warns when `output/` is indexed: drop-file staging and absorb chunks there
  can be tens of thousands of near-duplicates of real articles, crowding
  search results. The fix is an `ignore: ["output/**"]` entry in
  `~/.config/qmd/index.yml`.
- **`doctor` flags a literal `~` on cron's PATH.** zsh does not expand `~`
  inside double quotes, so `export PATH="$PATH:~/.local/bin"` in
  `~/.zprofile` adds a directory named `~` that matches nothing.
- README: how to register a KB with qmd, which no doc covered before.

### Fixed

- **A reindex that covered nothing is no longer a success.** `qmd update`
  exits 0 when no collection covers the KB. scribe now reads the collections
  `qmd update` reports and records a failure when this KB isn't among them.
- **`status` finds a collection registered under another name.** It looked
  up the collection by the folder's basename, so a KB in `enaia-kb` indexed
  as `enaia` showed "not indexed yet". Collections are now matched by path.
  When none matches, status says how to register one instead of suggesting
  `scribe sync`, which never creates one.

## [0.5.7] — 2026-10-14

Scheduled qmd reindexes work again. Under launchd, qmd was usually not on
PATH, every scheduled `qmd update`/`qmd embed` failed, and nothing recorded
the failure, so the search index fell behind the KB without any warning.
Thanks to @louis-byers for #128 and #127.

### Fixed

- **Scheduled runs find qmd.** LaunchAgents run `zsh -lc`, which never
  reads `~/.zshrc`, so a qmd installed under a node version manager was
  invisible to cron while working fine in a terminal. scribe now looks for
  qmd on PATH, then under nvm, fnm, volta, bun, asdf and mise, then in the
  usual fixed locations. Version directories are ordered numerically
  (v26 above v9). It also makes the launcher's runtime resolvable: the
  binary's own directory goes on the child's PATH for `env node`, and for a
  bun global install (where `~/.bun/bin` holds only the shim) the
  directory of the node or bun it can find is appended. New `qmd_path`
  config is the escape hatch for anything else. (#128)
- **A failed reindex is recorded.** qmd calls used to drop their errors, so
  sync logged "qmd reindex complete" over a reindex that never happened.
  Both steps now run and their failures are joined; `sync`, `commit` and
  `dream` record them as a degraded phase that `scribe doctor` reports.
  (#128)
- **`scribe commit` reindexes.** Articles written straight into the KB (by
  an agent session or by hand) are committed by the hourly `scribe commit`,
  which never reindexed, so they stayed unsearchable until an unrelated
  sync happened to produce something. `commit` now reindexes qmd when the
  commit carried `wiki/` changes, while it still holds the locks. (#128)
- **`scribe doctor` checks what cron sees.** It derives the PATH a
  LaunchAgent gets (launchd's default plus the login shell's additions) and
  checks each dependency against it. For qmd it also runs `qmd --version`
  under that environment, because a qmd cron can find but not run fails
  the same way. A dependency only your terminal can reach is flagged, and
  the fix names the directory to add to `~/.zprofile`. (#128)
- **An unconfigured iMessage capture is a clean no-op.** With no
  self-chat handle (including the template's `""` placeholder), `scribe
  capture` failed on all six of its daily runs, and doctor escalated that to
  a FAIL. It now logs one line and records an `ok` run. Scripts that relied
  on the non-zero exit will see 0. (#127)

### Security

- `qmd_path` names a binary scribe executes, so it is trust-locked like the
  other executable settings, and a team KB ignores it in the shared
  `scribe.yaml`. Set it per machine in `scribe.local.yaml`. (#128)
- Go toolchain 1.26.8 → 1.26.9 and `golang.org/x/net` 0.59.0 → 0.60.0 for
  GO-2026-6617, an HPACK encoder race in `net/http`'s HTTP/2 server.
  scribe runs no HTTP server, but govulncheck reports the code as reachable,
  so it is fixed rather than waived.

## [0.5.6] — 2026-10-06

Dependency refresh. The PDF parser behind tier-0 conversion picks up 16
months of fixes for malformed files, and the Go toolchain moves to the newest
1.26 patch. No other behavior changes.

### Fixed

- **Malformed PDFs can no longer hang or crash tier-0 conversion.**
  `ledongthuc/pdf` moves from its 2025-05-11 commit to 2026-09-07. scribe
  already recovered from the parser's panics, but `recover` stops neither a
  loop nor a stack overflow. An array cut off at end-of-file made the lexer
  spin forever, stalling whichever run hit that PDF (`ingest`, `absorb` or
  the inbox drain), and a deeply nested object graph could overflow the
  stack, which kills the process outright. The new commit fixes the loop,
  caps nesting depth, and stops panicking on a malformed CMap preamble. It
  also decodes ASCII85 `z` groups correctly, handles empty streams and tokens
  split across content streams, and adds the `UniGB-UCS2-H` encoding.

### Internal

- Go toolchain 1.26.6 → 1.26.8 (net/http, cgo, compiler and runtime bug
  fixes; no new security advisories). `golang.org/x/sync` 0.23.0 (supersedes
  #106), `x/net` 0.59.0, `x/sys` 0.48.0.
- Release tooling: GoReleaser 2.18.2, syft 1.54.0, cosign 2.6.5 (still on
  the 2.x line, which writes the separate `.sig` and `.pem` files the release
  publishes).

## [0.5.5] — 2026-10-01

Models no longer choose article dates. A model writing a page could put any
well-formed date in `created` or `updated`, and lint only checked the format.
On the same session, two local models wrote dates two years in the past, and
one wrote a date five weeks in the future (#120). Also in this release:
sessions from a project checked out directly under a mount root get mined
again, `scribe status` stops counting sessions the miner will never take, and
the agent instructions use qmd's MCP server first.

### Fixed

- **Model-written pages get today's date** (#120, thanks @louis-byers, who
  measured the problem and showed why the obvious fix was wrong). Six jobs
  turn the model's JSON actions into pages: session mining, repo
  extraction, `deep`, `assess`, Codex mining and `dream`. Every page they
  create now gets today for `created` and `updated`, whatever the model
  wrote. Their prompts already asked for today, and their sources (a
  transcript, a repo, the KB itself) have no article date worth keeping. A
  page that replaces an existing file keeps that file's `created`. Every
  value replaced this way is logged.
- **No write path accepts a future date.** Every sanitized write, absorb
  included, sets a future `created` or `updated` to today. This applies both
  to page content and to `update_frontmatter` actions. Absorb keeps past
  dates, because a drop file or a saved article can carry a real earlier
  date, and nothing can tell that apart from an invented one.
- **Sessions from a project directly under a mount root get mined again**
  (#109, thanks @louis-byers). Discovery rejects paths with fewer than four
  segments, so that it never auto-enrolls something as broad as
  `/Volumes/Vol`. Mining applied the same check, so a project at
  `/Volumes/Vol/repo` could be approved and extracted while every session
  run in it was silently dropped. A project that is already enrolled, and
  its worktrees, now skip that check. The TCC check, the inside-a-KB check
  and `ignored_paths` still apply.
- **`scribe status` counts a session as pending only if the miner would take
  it** (#111, thanks @louis-byers). It used to count every session under an
  approved project, including ones the miner always refuses: sessions run
  inside a KB checkout, out of scope, or too thin to mine. Those stayed
  "pending" forever. On the maintainer's KB the count went from 1,247 to 541.
  status looks up ccrider stats only for sessions that pass the cheaper
  checks, so it stays fast on a large ccrider DB, and so does the status
  summary at the end of `doctor`.

### Changed

- **Agents use qmd's MCP server first** (#95, thanks @josefrichter). The
  Claude Code, Codex and Amp instruction blocks and the `scribe-kb` skill now
  tell the agent to find the qmd MCP `query` tool first, under whatever name
  the qmd install gave it. Shell `qmd query` is the fallback. `qmd search`
  stays the exact-keyword path. In Codex, the `qmd query` fallback has to run
  outside the sandbox, because the sandbox can't load qmd's local models. To
  get the new text, run `scribe init` in your KB and accept the block
  refresh, and run `scribe skill install` to update the skill.
- **`scribe lint` and `scribe validate` check date values, not just their
  format.** A `created` or `updated` later than tomorrow (UTC) is an error,
  and so is an `updated` that comes before `created`. `lint --fix` sets a
  future date to today and leaves past dates alone. Lint's "To fix, run:"
  footer now points at `lint --fix` for future dates. Nothing fixes an
  inverted pair automatically, because nothing can tell which of the two
  dates is wrong. On a KB with such dates, `lint` now fails where it used
  to pass.

### Internal

- `go-sqlite3` 1.14.52, plus CI action bumps (`codeql-action` 4.38.2,
  `wrangler-action` 4.1.3, `sbom-action`) via Dependabot (#101, #107,
  #121–#124).

## [0.5.4] — 2026-09-30

The Homebrew formula loads again. ccrider's tap replaced its formula with a
cask on 2026-09-13, and scribe's formula still declared a dependency on the
formula that no longer exists. Also in this release: `scribe doctor` now fails
on a job that keeps failing, and a daily job writes what it found to a file in
the KB, so a broken schedule no longer waits for someone to run doctor by hand.

### Fixed

- **The formula no longer depends on ccrider** (#118, #119, #125 — thanks
  @louis-byers, who reported and fixed it first, and @josefrichter).
  With the dependency pointing at a removed formula, Homebrew could not load
  scribe's formula at all: `Error: No available formula with the name
  "neilberkman/tap/ccrider"`. Homebrew loads the dependency graph of every
  installed formula, so, as reported in #118, this broke `brew upgrade` for
  everything on the machine, not only scribe. A formula cannot depend on a
  cask, so ccrider is now a separate install, and the caveats, the README and
  the `scribe doctor` fix hint all give the new command:

  ```sh
  brew install --cask neilberkman/tap/ccrider
  ```

  `brew update` pulls the corrected formula. If ccrider is still installed
  from the old formula, move it to the cask with `brew uninstall --formula
  ccrider && brew install --cask neilberkman/tap/ccrider`.

### Added

- **`scribe doctor` fails on a job that keeps failing.** A failed run used to
  be a warning however often it repeated. Three consecutive `error` or
  `degraded` runs of the same command are now a FAIL, shown with how long the
  streak has lasted and the latest error. An `ok` run resets the streak; a
  `skipped` run neither counts nor resets it. `sync --sessions` and
  `dream --hot` have streaks of their own, so the default mode succeeding
  cannot hide them. Streaks are read from the last 30 days of run records, so
  a count is a lower bound, and an unresolved streak stays visible for those
  30 days. A recovered error is still a warning inside `--error-window`.
- **`scribe doctor --write-attention`** writes the FAIL checks and their fix
  commands to `NEEDS-ATTENTION.md` in the KB root, and removes the file once
  nothing fails. It only replaces or removes a file it generated itself, and
  refuses to run with `--section`, because a partial run would drop the other
  sections' failures. Plain `scribe doctor` stays read-only. The report is a
  file, not a notification, and it cannot see a run that succeeds while making
  no progress.
- **A daily `doctor` job at 07:30** runs that report for every registered KB.
  On macOS the first scheduled job the new version runs installs its
  LaunchAgent. On Linux, rerun `scribe cron install` and add the new line to
  your crontab.

### Changed

- **`scribe doctor` can now exit non-zero where it used to warn.** A script
  that gates on doctor's exit code will see a failure once a job has failed
  three times in a row.
- **`--error-window` must be above zero and at most `720h`.** Values outside
  that range used to be accepted and are now an error.
- **An unreadable run file fails the errors section.** It used to be skipped,
  which made a run log doctor could not read look like a clean one.

## [0.5.3] — 2026-09-16

`brew install` and `brew upgrade` stop warning that `post_install` is
deprecated, and upgrades refresh your scheduled jobs again. That refresh had
silently done nothing since Homebrew 5.1.15.

### Fixed

- **Upgrades refresh the LaunchAgents themselves.** The formula's
  `post_install` ran `scribe cron install --if-installed` so an upgrade could
  pick up new or changed jobs (#54). Since Homebrew 5.1.15 post-install runs
  in a sandbox with `HOME` pointed at a temp dir, so that command found no
  agents, printed "nothing to refresh" and exited 0. Homebrew 7 then
  deprecated `post_install`, which put a warning on every install. The
  formula no longer has one. Instead, the first scheduled job (`each` or
  `watch`) a new version runs rewrites and reloads the plists that version
  changed, once per version. It works for `make install` and the install
  script as well as brew.
  - **It never reloads a job that is running.** A reload boots the job out,
    which kills it, so the refresh skips its own job and any scheduled job
    that is mid-run. The next job to fire picks those up. The `watch`
    daemon is restarted unless it is the job doing the refresh.
  - **It never moves your schedule to another binary.** If
    `scribe cron install` would now pick a different scribe than the one
    running the job, it changes nothing and the job log says so.
  - **Plists you edited by hand are left alone,** as before.
- **The Full Disk Access reminder after `brew upgrade` moved into the
  caveats.** Homebrew prints those on upgrade as well as on install.

## [0.5.2] — 2026-09-09

A correctness patch, and the theme running through nearly all of it is the
same: work that failed silently while the run reported success. An op with no
model configured sent `--model ""` and 400ed on every scheduled run for twelve
days behind a bare `exit status 1`. Session mining deadlocked when sessions it
could never process outranked the ones it could, and logged `no normal sessions
to mine` as if that were normal. A drop file past the prompt budget was deleted
without ever reaching the model. Fifteen SQLite handles that asked for
read-only were writable. None of these errored, and none of them degraded — they
just quietly did nothing, or did the wrong thing, and said `ok`.

Three of the fixes came from external reports with reproductions attached
(#96, #102, #104 — thanks @louis-byers). No new commands, no config migration,
no scheduled-job changes: upgrade is a plain binary swap.

### Added

- **`scribe commit --check`** runs the secret and stop-word gate over the staged
  index and exits non-zero on a finding, without unstaging or masking anything,
  so a hand `git commit` in a KB is gated the same way `scribe commit` is. The
  gate now covers every staged text file — `.md .txt .json .yaml .yml .url .sh
  .py` — not only markdown: a queued `.url` carries the captured URL and its
  query-string tokens, and `scripts/` is where a key gets pasted. `scribe
  doctor` uses the same pathspecs so the two cannot disagree about scope.
- **`scribe triage --in-scope`** lists only sessions this KB could actually
  mine, dropping ignored, too-shallow, out-of-sources and unapproved projects.
  `sync` uses it; plain `scribe triage` still shows everything, because seeing
  the blockers ranked first is how a stalled queue gets diagnosed.
- **`absorb.max_single_pass_chars`** (default 60 000, `0` disables) caps the
  single-pass absorb prompt. Companion caps landed for the contradictions packet
  (12 000 chars per article, 120 000 per packet, with the left-out count logged)
  and the dream log tail (4 KiB after the line cut).

### Fixed

- **An op with no model configured anywhere sent `--model ""` and 400ed —
  silently, forever** (#96). `inheritLLMOpBase` backstopped the provider twice
  and the model never, and `coerceProviderModel` returns early for anything but
  ollama, so a KB with `llm: {provider: anthropic, model: ""}` — what `init`
  writes when no model is given — resolved to an empty model for all six ops
  sharing the helper: `relations`, `dream`, `assess`, `deep-ingest`, `extract`,
  `session-mine`. `dream --hot` is where it bit in practice, failing on every
  run while the hot-domain backlog climbed 8 → 82 touches. The model is now
  backstopped for anthropic only — ollama is `coerceProviderModel`'s job, and
  guessing an id for a hosted provider would trade a clear 400 for a confusing
  one.
- **Both `claude -p` failure paths keep their diagnostics.** `llm.go` dropped
  the stderr tail that `claude.go` kept, so every run record carried a bare
  `exit status 1` with the 400 discarded — the direct reason the above went
  twelve days undiagnosed. The tail now rides on the error and the full
  stdout/stderr tails land in `output/errors/`, on both the exit-status path and
  the branch beside it where the CLI exits 0 and reports the failure inside the
  JSON envelope.
- **Session mining deadlocked when undrainable sessions outranked admissible
  ones** (#102). Triage read a fixed window of `sessions_max × 3` candidates and
  applied the scope filter afterwards. A scope-rejected session is deliberately
  left unmarked so it stays re-mineable if the KB's scope later widens — which
  means it keeps its score and wins the same slot on the next run, and the run
  after that. Once enough of them outranked the admissible work, nothing was
  ever admitted again. The scope predicate now runs while *picking* rather than
  after admitting, shared as one definition between the two sites so they cannot
  drift apart.
- **The large-session lane mined projects that were never approved.** It checked
  the ignore list and source filters but not manifest approval, so a
  >300-message session from a project still pending `scribe projects approve`
  was mined while the same project's shorter sessions were correctly refused.
  Both lanes now share the one predicate.
- **Drop files the model never saw were deleted anyway.** Extraction stops
  inlining once `extract.max_total_chars` is used up, but the whole staging dir
  was then removed and `last_drop_processed` stamped — so a drop past the budget
  was destroyed unread. Only the drops that actually fit are removed now; the
  rest stay staged for the next run. Same-named handoffs from a worktree and the
  main checkout no longer overwrite each other, and a project whose only change
  is a new drop is scheduled for extraction instead of waiting for an unrelated
  commit (#104) — its `.claude/` dir is usually gitignored, so the SHA never
  moves on its own.
- **Hook-queue entries that were not admitted vanished.** `mineSessions` drained
  `pending-sessions.txt` before admission but nothing wrote back the remainder,
  so every entry over budget — or admitted and then lost to a rate limit —
  disappeared along with its enqueue time, and the age-based promotion lane could
  never fire for it. Unprocessed entries are now re-queued at every exit, keeping
  their original enqueue time, collapsing duplicates, and dropping anything older
  than 4× `age_days` so the queue cannot grow without bound.
- **`sync` crashed with `concurrent map writes`** as soon as two envelope-mode
  projects extracted at once: the per-project run-stats map was updated from
  inside the errgroup without a lock, which is a runtime fatal, not an error —
  it killed the whole sync.
- **A rate limit no longer queues N more failing calls.** An atomic stop flag set
  on the first one makes every goroutine still waiting on the semaphore return
  without calling the model.
- **A lock-busy or lease-lost run recorded itself as `ok`.** `dream`/`sync`
  returned nil when they could not acquire the lock, so `doctor`'s freshness
  check stayed green while nothing had run, and `dream --hot` was suppressed the
  next day by a dream that never happened. Such a run is now recorded as
  `skipped` with a reason, and every reader treats it as "did not run".
  `dream --hot` also stopped refreshing the plain `dream` freshness key.
- **Fifteen SQLite handles opened read-write when they asked for read-only.**
  `go-sqlite3` honours `mode=ro` only when the DSN starts with `file:`; a bare
  `<path>?mode=ro` had the query stripped and opened `READWRITE|CREATE`. That
  meant writable handles contending with ccrider's WAL writer, and `scribe
  status`/`doctor` on a machine without ccrider *creating* an empty
  `sessions.db`. All sixteen sites now go through one helper with `mode=ro` and
  `_query_only=1`.
- **One truncated line made `doctor`, `stale` and every team sync spin forever.**
  The ledger reader looped on a `json.Decoder` and `continue`d past decode
  errors, but a Decoder latches its first error. Both ledgers were also written
  with a streaming encoder over `os.Create`, which is what produced the truncated
  line in the first place; writes are atomic now.
- **A title ending in a backslash stopped its article parsing.** Five writers
  hand-built quoted YAML scalars escaping only the double quote. Everything goes
  through one quoting helper that also handles backslashes and control
  characters and round-trips through `yaml.v3`. Relation writers had the inverse
  bug — promoting an already-quoted scalar to an inline list wrapped it in a
  second pair of quotes.
- **`lint --fix` and `lint` disagreed about what closes a frontmatter block.**
  The validator accepted any `---…` line while the fixer required a bare fence,
  so `--fix` skipped files lint called clean, and a `-----` close validated with
  the body folded into the YAML. One parser now serves both. `lint --changed`
  skips deletions instead of reporting them as unreadable, and a single-file
  scan no longer fails on articles it was not asked about.
- **`sync --dry-run` wrote to the KB.** The unfetched-stub and content-duplicate
  branches of absorb ran ahead of the dry-run guard, parking stubs into
  `wiki/_unfetched-links.md` and rewriting `_absorb_log.json` — and because dry
  runs are recorded as read-only, the writes were invisible. A test now pins the
  KB byte-for-byte across a dry run.
- **A missing `scribe.yaml` bypassed the trust layer.** `loadConfig` returned
  pure defaults before trust enforcement and local overrides ran, so a
  teammate's `git rm scribe.yaml` (or a checkout mid-rebase) disarmed team mode,
  the secret gate, capture hard-off and the source filters on every member's next
  sync — while an *unparseable* file correctly reverted to the trusted snapshot.
- **The `>5 deletions` dream guard left the deletions in the worktree**, and the
  next sync committed them. The tracked wiki dirs are restored from HEAD before
  the error returns.
- Assorted robustness: `hot --install` refuses rather than overwriting an
  unreadable `~/.claude/settings.json`; a model-written page path is validated so
  `../` cannot aim a write outside the KB; a parser panic on a tier-0 PDF names
  the file instead of taking the inbox drain down; `launchctl` probing trusts exit
  status over substring matching; plist and hook paths are shell-quoted so a home
  directory with a space works; `scribe version` prints to stdout.
- Text handling: six raw byte slices became rune-safe cuts, so a truncation never
  lands mid-character. An unresolved TOC chapter is skipped instead of emitting
  the whole body as a duplicate chunk; same-day ingest title collisions get a
  suffix instead of overwriting; a resolved contradiction whose edge was later
  removed keeps its paper trail; a second `assess` on the same day gets its own
  output dir instead of counting stale track files as fresh; `WARN` and above go
  to stderr in both handlers.

### Security

- **Prompts are passed over stdin, never argv.** `realRunClaude` and the
  anthropic provider passed the whole prompt as an argv value, so every process
  on the machine could read KB content through `ps` — and a dense article inlined
  into an absorb prompt tripped the 1 MiB argv limit before the model saw it.
  Argv now carries flags only. A shim on `PATH` pins the contract in tests.
- **OpenSSF Scorecard Binary-Artifacts and Token-Permissions cleared.** A 21 MB
  Mach-O had been committed by accident — `.gitignore`'s `/scribe` is
  root-anchored, so `go build ./cmd/scribe/` run from inside the package dropped
  a binary the rule could not see. `metrics-snapshot.yml` declared top-level
  `contents: write` for one push step; every workflow is read-only at the top
  level now, with writes scoped to the job that needs them.
- **A pre-commit gate rejects compiled executables and blobs over 2 MB.** Nothing
  in the repo could have caught that binary: every other hook command is scoped to
  `*.go`, and the secret gate skips binaries by design. The new gate matches
  executable magic bytes (ELF, every Mach-O variant, PE) rather than "binary", so
  the PNG, JPEG, ICO and SVG assets the repo legitimately tracks are untouched.

## [0.5.1] — 2026-08-27

A reliability patch for session mining. The headline: the processed-mark for a
mined session was still written by the model itself, raced across parallel
extractions, and silently lost — so the same sessions were re-mined on every
cron fire at full LLM cost. Go owns that write now. Also in this release: the
linked-worktree first-extraction fix, semantic merges for the multi-writer
session ledgers, and run records that finally distinguish a partial failure
from a clean run. No new config, commands, or scheduled jobs — upgrade is a
plain binary swap.

### Changed

- **Run records distinguish a partial failure from a clean run.** `sync`
  deliberately logs and continues when one phase fails, so a run where session
  mining or absorb died was recorded as `ok` and looked identical afterwards to
  a run where nothing went wrong. Such a run is now recorded as `degraded`, with
  the failing phase names and their first error. The rule, rather than a list
  that drifts: a seam records degraded when a **unit of work** is lost,
  repeated, or deferred. That covers a phase that failed (pull, project and
  codex discovery, reindex, ingest, extraction, contextualize, session mining,
  absorb, commit — including one the secret gate held back — and push), a
  single item inside a phase that failed (a project, a session, an article, a
  research file), a checkpoint that failed mid-batch, and a ledger write whose
  loss makes the next run redo or re-scan (manifest, extraction ledger, absorb
  log, contextualize log, session log, inbox state, digest, outcomes, pending
  queue). It also covers a pass-2 entity that was dropped after its corrective
  retries: `runPass2` only errors when *every* entity produced nothing, so a
  partial loss still stamps the absorb log and that entity is never retried —
  gone, not deferred. Retry machinery *inside* a unit stays out, because
  marking a run degraded for something it recovered from is how a status
  becomes noise: a chaptered-pass1 fallback (falls back to whole-article), a
  corrective pass2 retry that then succeeded, a per-entity sub-step that
  applied some actions and reported the rest in its own result. The process still
  exits 0 — cron resilience is the point — and the readers were updated in the
  same change: `doctor` freshness and the dream hot/full cycle count a degraded
  run as proof the job fired, while `doctor --section errors` and `scribe status`
  surface the partial failure that was previously invisible. Because "the job
  fired" no longer implies "everything succeeded", `doctor` freshness and
  `scribe each`'s cadence skip now say **last run** where they used to say
  *last ok* — the word was about to start lying.

### Fixed

- **Session mining no longer re-mines already-processed sessions.** Both
  session-extract prompts told the mined model to update
  `wiki/_sessions_log.json` itself, and `sync.parallel_extractions` (default 3)
  ran those `claude -p` subprocesses concurrently — N uncoordinated
  read-modify-writes of one JSON file. On a live KB the `processed` set never
  advanced: every already-mined session stayed in the candidate pool and was
  re-mined on the next cron fire, at full LLM cost. Go now records the
  processed-mark itself after each successful mine, under the same in-process
  lock as every other writer to the file; both prompts drop the instruction,
  and the tool-granting `claude -p` invocation carries a
  `--disallowedTools "Edit(wiki/_sessions_log.json)"` deny — measured against
  Claude Code 2.1.236, not assumed: it blocks the Write tool and a Bash
  redirect at that path, and stays file-scoped so sibling wiki writes still
  land. Two hardenings ride along: a state file that exists but won't parse
  now aborts the update instead of silently resetting the whole processed set
  to the one new entry, and a failed processed-mark — in the sessions lane and
  the codex lane both — records the run degraded, because the unit of work
  will be repeated. ([#89](https://github.com/oliver-kriska/scribe/issues/89),
  [#90](https://github.com/oliver-kriska/scribe/pull/90))

- **`sync` no longer skips a project forever because of its `.gitignore`.**
  On a project's first extraction there is no old SHA to diff against, so
  `gitChangedFiles` fell back to a filesystem walk that skipped only a fixed
  directory list and never consulted `.gitignore`. A gitignored dependency tree
  (`.venv/**/site-packages` is full of `*.md` and `*.txt`, both scanned) inflated
  the count until it tripped `sync.max_extract_files`, and `status` then re-held
  the project on every run — a newly approved project never extracted without
  manual intervention. First extraction now lists files the way git sees them
  (`ls-files --cached --others --exclude-standard`), falling back to the walk
  only for a directory that is not a git repository. Two real repositories in
  the report counted 287 and 887 files; honoring ignores they are 38 and 24.
  ([#86](https://github.com/oliver-kriska/scribe/issues/86))

- **A linked worktree's first extraction asks git too.** The #86 fix gated its
  git-aware file listing on `hasGit`, which stats for a `.git` *directory* — but
  a linked worktree's `.git` is a regular file, so exactly those projects fell
  back to the old filesystem walk: the gitignored dependency tree was counted
  again, `sync.max_extract_files` tripped again, and `status` re-held the
  project on every run, silently. The gate is now
  `git rev-parse --is-inside-work-tree`, the question actually being asked —
  true for a repo root, a linked worktree, and a subdirectory of either, which
  also stops a monorepo subdirectory falling back to the walk. The stat-based
  `hasGit` keeps its other call sites: they ask "may I write git state here", a
  different question. ([#88](https://github.com/oliver-kriska/scribe/pull/88))

- **Multi-writer KBs no longer wedge on the session-mining ledgers.**
  `wiki/_sessions_log.json` and `wiki/_codex_sessions_log.json` are committed
  and grow on every machine, but had no registered conflict handler. The
  colliding field is `last_scan`, rewritten on *every* `sync --sessions` run
  whether or not anything was mined — and cron fires that job at identical
  wall-clock slots on every machine. The resulting conflict aborted the rebase,
  after which every later pull failed on the same conflict while local commits
  piled up. Both files now merge semantically: `processed` unions across
  machines (each mines its own sessions), the newer entry wins a same-id
  collision, the later `last_scan` survives, and unknown top-level keys are
  preserved so a newer scribe on one machine cannot lose fields to an older one
  on another.
- `wiki/_hot.md` is registered as derived-regenerable. It is rebuilt wholesale
  on every sync, so a conflict on it carried no information yet still aborted
  the rebase.

### Security

- **Go toolchain bumped to 1.26.6**, closing two standard-library advisories
  `govulncheck` reported against the previous 1.26.5 pin: `GO-2026-6090`
  (unbounded post-handshake messages in `crypto/tls`) and `GO-2026-5972`
  (missing recursion-depth limit in `encoding/asn1`). Both were reachable from
  `scribe` — the traces run through `kong.FatalIfErrorf` and `setupLogger`.

## [0.5.0] — 2026-08-11

The first pull-adapter release. `scribe pull` ingests bookmarks from external
accounts into the KB — Pinboard first, behind a generic `Source` interface that
keeps the next adapter a single file against the same seam. Onboarding also gets
platform-safe checks and a public setup runbook.

**Upgrading:** `scribe cron install` now installs an hourly `pull-sources` job.
With no integration configured it is a no-op, but it does run and record a
result each hour; remove that job from your schedule if you do not intend to use
pull adapters. Nothing else changes for existing KBs — no config migration, no
new dependencies.

### Fixed — native macOS release signing and executable validation

- macOS release artifacts are now built on an Apple Silicon GitHub runner and
  signed with Apple's native `codesign` before native `notarytool` submission.
  This replaces GoReleaser's cross-platform Quill signer, which produced an
  Intel Mach-O whose `__DATA_CONST` segment lacked `SG_READ_ONLY`; Apple still
  notarized that malformed binary, but macOS 26 aborted it under Rosetta.
- The release now fails before publication unless both macOS architectures
  have the expected Developer ID team and stable `scribe` identifier, hardened
  runtime, secure timestamp, Apple notarization, macOS 12 deployment floor,
  `SG_READ_ONLY` flag, and a successful `--version` execution (Intel under
  Rosetta). Linux CGO artifacts continue to cross-compile with pinned Zig
  glibc 2.17 targets.

### Added — pull adapters (`scribe pull`), starting with Pinboard

A generic **pull-adapter framework** for ingesting bookmarks from external
accounts into the KB, and **Pinboard** (<https://pinboard.in>) as its first
adapter. Adapters are URL producers only: they queue bookmarks into
`output/inbox/`, and the existing `ingest drain` path fetches →
contextualizes → absorbs them. Deterministic and fast — no LLM, no page
fetching in `pull` itself — so the next source (Raindrop, Instapaper, GitHub
stars…) is a small file against the same `Source` interface.

- **`scribe pull [source]`** — pull one integration or, bare, every configured
  one (what the new hourly `pull-sources` cron job runs). Flags: `--list`
  (status of each integration), `--scope`, `--tag` (repeatable), `--all-history`
  (one-shot full backfill), `--max` (pace a big backfill), `--force`, `-n`
  (dry-run).
- **Config** in `scribe.yaml` under `integrations.pinboard`:
  - `scope: recent+unread | unread | all` — selects bookmarks by
    read-state/recency (`recent+unread` is the default).
  - `tags: []` — tag filter (case-insensitive); empty ingests everything the
    scope returns. Composes with `scope` (e.g. `scope: all` + `tags: [kb]`).
  - `tags_mode: any | all` — how multiple tags combine: `any` (default) keeps
    bookmarks carrying at least one listed tag (the ingest-gate shape), `all`
    requires every listed tag — the narrowing semantics of Pinboard's own
    `/t:a/t:b/` URL filtering. Unknown values fail loudly instead of silently
    widening the filter.
  - `public_only: false` — an authenticated pull sees private bookmarks too;
    set `true` (or pass `--public-only`) to skip them, so private links don't
    reach a KB that might be shared or promoted.
  - `skip_domains: []` — substring URL filter, same as `capture.skip_domains`.
- **Token** is a secret: `integration_tokens.pinboard` in
  `~/.config/scribe/config.yaml` or `SCRIBE_PINBOARD_TOKEN` — never the
  committed `scribe.yaml`. Env wins over the file (same rule as `llm_api_keys`).
- **Rate-limit friendly:** a cheap `posts/update` probe short-circuits a run
  when nothing changed before touching `posts/all`/`posts/recent`; per-source
  state (cursor + seen-set) lives in `output/sources/<name>.json` (gitignored).
- **Team KBs:** integrations are a personal source — hard-off from the repo
  `scribe.yaml` like capture, re-enabled per-person in `scribe.local.yaml`, and
  trust-locked in the config-trust layer.
- Bookmark `extended` notes are preserved into the article body, and Pinboard
  tags (plus a `pinboard` provenance tag, and `to-read` for unread) carry into
  frontmatter. Zero new Go dependencies (Pinboard v1 is JSON over HTTPS).

Four hardening fixes landed in review, all with regression tests:

- **API tokens can no longer reach a log, a run record, or the terminal.** Go
  builds transport failures as `*url.Error` and strips only *userinfo*
  passwords — query parameters survive, so a plain DNS failure rendered
  `auth_token=user:HEX` verbatim into `output/runs/*.jsonl`,
  `/tmp/scribe-pull.log`, and `scribe doctor --section errors`. The adapter now
  redacts every error leaving it (and flattens the chain, so the raw URL is not
  reachable via `errors.Unwrap`), `writeRunRecord` redacts error text the same
  way it already redacted args, and the redaction pattern now actually matches
  prefixed parameter names like `auth_token`.
- **A bookmark title can no longer forge a queue entry.** The `output/inbox/`
  format is one `key: value` per line, and titles are remote-controlled
  (Pinboard's bookmarklet fills them from the page's own `<title>`), so a
  newline let a page inject its own `url:` line and redirect what `ingest
  drain` fetched. Single-line fields are now flattened when written, and
  `parseQueueEntry` takes the first occurrence of a key rather than the last.
- **Cross-host redirects are refused** while the token rides in the query
  string; same-host redirects still follow.
- **Pull state is checkpointed every 25 queued items**, so an interrupted
  `--all-history` backfill resumes instead of re-queuing everything it already
  wrote. The cursor still advances only on a complete pass.

### Fixed
- `scribe init --check` no longer prompts for scaffold values, preserving its
  documented read-only, non-interactive contract.
- Rebinding the default KB preserves the previous default as an explicit
  registry entry, so machine-level `scribe each` schedules continue serving it.
- On Linux, `scribe cron status` and `scribe doctor --section cron` now inspect
  the user crontab and current KB registry membership instead of reporting
  missing macOS LaunchAgents.

### Changed — setup and team onboarding
- Added a public, prompt-compatible setup runbook for humans and coding agents
  covering personal Anthropic, local Ollama, hosted OpenAI-compatible providers,
  team-owner, team-member, second-KB, Linux cron, and verification flows. It
  explains why the embedded skills help after bootstrap but do not replace
  install/init/source approval/cron/doctor.
- Quick-start commands now use `init --bind` so the documented flow actually
  installs the machine-global Claude/Codex/Amp handshake, and cost previews use
  the CLI's real no-write form: `sync --dry-run --estimate`.
- Team setup now separates the one owner who runs `init --team` from members who
  clone and run `init --bind --yes`, quotes shared `--allow '~/work'` paths so
  the owner's shell does not commit an absolute home path, and documents shared
  versus per-machine state, config trust, skill drift, source approval, and the
  current multi-KB scheduler.
- Linux guidance distinguishes generated crontab output from an installed
  schedule and verifies it directly with `crontab -l`.

## [0.4.4] — 2026-08-10

A reliability and agent-integration release. It closes pass-2 content omission
and zero-action success holes, commits raw source evidence alongside absorb
bookkeeping, installs the KB handshake for Amp, detects coding-agent importers
that quietly stop indexing, and ships Developer ID-signed and notarized macOS
binaries with launchd-isolated Full Disk Access verification.

### Added — signed macOS releases stabilize Full Disk Access identity

Darwin release binaries are now signed with a stable Developer ID identity and
submitted to Apple's notary service before GoReleaser creates archives, SBOMs,
or checksums. macOS can therefore key the chat.db Full Disk Access grant to the
binary's designated requirement instead of a rebuild-specific ad-hoc cdhash, so
the grant survives in-place replacements at the same registered path. The
release workflow fails before publishing if any signing credential is absent
rather than silently shipping an unsigned macOS artifact.

`make install` applies the same stable `scribe` identifier when a Developer ID
Application identity is available locally. Contributors without one still get
an unsigned development install and the existing one-regrant-per-rebuild
behavior. Homebrew remains a separate path-level case: TCC stores the resolved,
versioned Cellar path for raw CLIs, so `scribe fda` still verifies the new path
after `brew upgrade`.

### Fixed — FDA verification can no longer inherit a parent's grant

`scribe fda`, `scribe fda --verify`, and doctor's chat.db check now launch a
one-shot probe through launchd, matching scheduled capture's parent context.
Previously they opened chat.db directly, so TCC could attribute the request to
an FDA-granted responsible parent such as Terminal or Amp and report GRANTED
even while the scribe executable had an explicit denied TCC row. Each discovered
binary path is now verified independently; the interactive poll uses the same
isolated check.

### Added — doctor flags a coding agent that stopped being indexed

`scribe doctor --section freshness` now reads ccrider's per-provider index
state and warns when one agent's sessions stopped arriving while the others
kept flowing. This is the failure that cost three weeks of Amp threads in
2026-07: ccrider's Amp importer is gated behind `amp_enabled` in
`~/.config/ccrider/config.toml`, and with the toggle off `ccrider sync` prints
a line for every other provider and silently omits Amp. scribe reported healthy
runs the whole time, because it only ever reads the index and an absent
provider looks exactly like an idle one.

Nothing in the index records *intent*, so the row can't separate "the importer
broke" from "you stopped using that agent" — it states both readings rather
than asserting one. Three guards keep it from crying wolf:

- **A reference clock.** A provider is only judged while some other provider
  was indexed within 48h. If ccrider indexed nothing recently the machine was
  idle, and every provider looks stale for the same innocent reason.
- **A floor.** Providers under 5 sessions are experiments, not habits; going
  quiet says nothing about them.
- **A ceiling.** Past 90 days a provider is abandoned, not broken. It drops to
  the inventory line marked `(inactive)` instead of nagging every run about a
  tool you deliberately stopped using.

When all providers are healthy the section prints one row with each provider's
newest session age. The Amp fix names `amp_enabled` directly, since that
importer's silent-when-off behavior is the documented case.

### Added — Amp gets the KB handshake

`scribe init` now installs its block in **`~/.config/amp/AGENTS.md`** alongside
`~/.claude/CLAUDE.md` and `~/.codex/AGENTS.md`, so [Amp](https://ampcode.com)
sessions run the same loop: query the KB before decisions, write drop files for
reusable knowledge. Skip it with `--no-amp-md`; `scribe doctor` gains a WARN-only
`~/.config/amp/AGENTS.md block` row (installed / missing / points at another KB).

- **Only the amp-scoped user file is managed.** Amp also reads
  `~/.config/AGENTS.md`, project-root `AGENTS.md` walked up to `$HOME`, and a
  system-wide file. scribe writes exactly one of them, so the block can't leak
  into a repo or collide with a generic `~/.config/AGENTS.md`. The path is
  `$HOME`-relative rather than `$XDG_CONFIG_HOME`-relative because Amp documents
  it that way — honoring XDG on a machine that sets it would write a file Amp
  never reads while doctor reported the block installed.
- **The Amp block carries a warning the other two don't need.** Claude Code and
  Codex transcripts are local files, so session mining always finds them. Amp
  threads live server-side and reach ccrider only through its opt-in importer
  (`amp_enabled` in `~/.config/ccrider/config.toml`), which needs network and a
  live login — so an Amp session can't assume it will be mined, and the block
  tells it to treat drop files as the load-bearing path rather than a nicety.
- The three doctor handshake rows now share one `checkAgentMDHandshake` helper
  instead of a third copy of the same four-state check.

### Fixed — pass-2 schema now requires `content` (root cause of the dropped entities)
- `wikiEnvelopeSchema` adds `content` to each action's `required` set. Captured
  evidence: **253 of 253** body-less replies omitted the `content` key
  *entirely* — the model emitted `{op, path}`, exactly the old required set, and
  used `notes` to describe the page it had not written. The schema permitted it,
  so the corrective retries were powerless: 107 first attempts, 83 on retry 1,
  63 on retry 2, all the same shape. Requiring the key makes a content-free
  action structurally impossible under strict decoding, the way `minItems: 1`
  killed the empty-`{}` escape in 0.4.3.
- Require the **key**, never a `minLength`. Measured: `minLength` forces the
  grammar to keep emitting once the model has nothing left to say — MiniMax M3
  produced 62,528 chars over 326s and DeepSeek-V4-Flash 40,992, both unparseable
  at `finish=length`. Requiring the key costs nothing; ops that ignore `Content`
  satisfy it with `""`.

### Added — degenerate pass-2 replies are captured for post-mortem
- When pass 2 returns a body-less envelope, the verbatim provider response is
  written to `$KB/output/absorb-failures/<ts>-<entity>-a<attempt>.json` (the
  first attempt and each corrective retry). Best-effort — a failed dump never
  fails an absorb — and it lands under `output/`, which a KB gitignores, so raw
  payloads are never committed. Motivation: a 40-call benchmark against the real
  pass-2 prompt, using the real persisted plan, reproduced the 2026-08-10 failure
  **zero** times, so the live payload is the only remaining evidence.
- `scripts/bench-absorb-pass2.py` — the benchmark harness, now committed. It
  renders the real `absorb-pass2-json.md` with a KB's persisted pass-1 plan,
  sends `json_schema` strict at `max_tokens=16384`, and scores body-populated
  rate alongside parse/schema validity, richness, and latency. The 2026-07-14
  benchmark's scripts lived in a scratchpad and were lost, which forced a
  from-scratch rebuild during this investigation.

### Fixed — a failed absorb can no longer be recorded as a success
- Pass 2 now treats a **body-less envelope** as a failure and spends a
  corrective retry on it. A schema-valid reply whose every action carried only
  YAML frontmatter (no prose) parsed cleanly, satisfied `wikiEnvelopeSchema`,
  and was then refused action-by-action at apply time — so the entity vanished
  with nothing logged but a per-action error. The retry names the actual defect
  ("your `content` was empty") rather than repeating the generic
  "emit valid JSON" correction, which taught the model nothing when the JSON was
  already well-formed. Observed 2026-08-10 on Together/MiniMax M3, where 9 of 9
  entities for one article came back this way; `minItems: 1` (0.4.3-era) closed
  the empty-`{}` escape and the model answered with frontmatter-only stubs
  instead.
- An absorb that applies **zero actions across every entity** is now an error,
  not a silent success. Previously `absorbRaw` stamped the source into
  `wiki/_absorb_log.json` regardless, so an article whose entities were all
  dropped was marked permanently done and never retried — the run reported
  `absorbed: 1` having written nothing. "Partial absorb beats losing the source"
  still holds; zero is not partial. The same guard now covers the single-pass
  path, which had the identical hole.

### Fixed — sync commits raw sources alongside the bookkeeping that references them
- A sync-driven commit staged `wiki/_absorb_log.json` (which records, by sha,
  that a raw article was absorbed) but never staged `raw/` itself, so the source
  existed only on the machine that ran the sync — a clone got the bookkeeping
  without the evidence, and the recorded sha could not be re-verified.
  `scribe commit` swept `raw/` up incidentally (it stages everything but
  `output/`); sync now stages it directly. `raw/` is deliberately kept out of
  `wikiDirs`, which also gates where absorb may write — the source corpus must
  never become an LLM write target.

## [0.4.3] — 2026-07-22

A session-ingestion compatibility release. Scribe now treats ccrider as the
provider registry instead of assuming only Codex needs near-real-time watcher
coverage, so every imported provider — including Amp sessions imported by a
ccrider build with Amp support — enters the same triage and extraction path.
The release also accepts current Codex subagent metadata and makes session
dry-runs accurately preview both size lanes without mutating ccrider or the KB.

### Changed — multi-provider coding-agent session mining
- `scribe watch` now admits every provider indexed by ccrider by default instead
  of silently limiting the near-real-time queue to Codex. Explicit
  `--provider` filtering remains available. This covers Claude Code, Codex CLI,
  GitHub Copilot CLI, OpenCode, Pi, Antigravity, Amp, and future ccrider
  providers without requiring another scribe change. Amp sessions already
  imported by a ccrider build with Amp support follow the same path.
- Session prompts, CLI help, the embedded command reference, README, and site
  copy now describe the ccrider-backed path as provider-neutral rather than
  implying it is Claude-only.

### Fixed
- Recent Codex subagent rollouts can encode `session_meta.payload.source` as an
  object rather than a string. Scribe no longer rejects those rollouts; the
  unused field is deliberately left untyped.
- `scribe sync --sessions --dry-run` now previews the normal and large-session
  lanes with the same message-count bounds used by a real run, and
  `--skip-large` also suppresses the large preview.
- Dry-run syncs no longer rebuild indexes or invoke qmd, so the documented
  no-write guarantee applies to generated KB artifacts as well as extraction.

### Fixed — docs only, no behavior change
- Public copy (README, getscribe.dev + its `index.md`/`llms-full.txt` mirrors and
  OG card, the embedded `scribe.yaml` template comment, and CLAUDE.md) described
  triage scoring as "BM25". It never was: the gate is a weighted per-category
  FTS5 `MATCH` hit count computed in pure SQL (`buildTriageSQL`, triage.go).
  All triage copy now says FTS5 keyword scoring; qmd's lexical search remains
  correctly described as BM25. The zero-LLM-tokens-on-reject claim is unchanged
  — that part was always true.

## [0.4.2] — 2026-07-15

An agent-skills release. The single embedded `scribe-kb` skill becomes a
three-skill bundle — `scribe-kb` (author/search content), `scribe-kb-tidy` (work
the `scribe lint` content-quality queue), and `scribe-cli` (drive the CLI
itself) — and `scribe skill install` now writes them to every major coding
agent's discovery path (Claude Code, Codex, OpenCode, Pi), since the Agent
Skills format is byte-identical across them. Alongside, `scribe lint` learned to
explain the warnings it can't auto-fix and to hand that work to an agent.

### Added — `scribe-cli` agent skill + the CLI now advertises the skills
- New third bundled skill **`scribe-cli`**: how to drive the scribe CLI itself.
  It leads with the read-only `scribe doctor` / `scribe status` diagnose-first
  flow, carries a goal→command quick map, and routes content work to `scribe-kb`
  and the lint content-quality queue to `scribe-kb-tidy` (one skill, one job). Two
  references ship with it: `COMMANDS.md` (the full subcommand map, grouped) and
  `TROUBLESHOOT.md` (symptom → doctor section → fix for the common failure modes:
  extraction stalled, cron off, FDA lost after an upgrade, ollama down, qmd not
  indexed, lint errors). Includes the lock rule for `sync`/`dream`.
- The CLI now tells humans an agent can do this work. `scribe skill install`
  closes with a plain-language next step (open an agent in the KB and ask it —
  naming what each skill does); `scribe status` / `scribe doctor` print a
  one-line `scribe-cli` pointer at the end of the scoreboard; and the `scribe
  lint` "Needs review" footer closes with a blank-line-separated "An agent can
  work these for you" paragraph — a numbered `scribe skill install` → `scribe
  lint -v` → ask-an-agent sequence (readability fix over the earlier cramped
  inline pointer), and the footer's three buckets are now spaced apart.

### Added — `scribe skill install` targets every agent, not just Claude Code
- `scribe skill install` now writes the bundle to each agent's skill-discovery
  directory, defaulting to **both** `.claude/skills/` (Claude Code) and
  `.agents/skills/` (the agentskills.io cross-tool standard that **Codex CLI,
  Pi, and OpenCode** all read). Two directories cover every known agent because
  the `SKILL.md` body and `references/` are byte-identical across them — the
  format is the open Agent Skills standard, so no per-vendor translation is
  needed.
- New `--agent <list>` flag selects targets: `claude`, `codex` (alias of
  `agents`), `agents`, `opencode`, `pi`, or `all` (repeatable / comma-separated;
  default `claude,agents`). `codex` and `agents` de-duplicate to the same
  `.agents/skills/`. `--target <dir>` remains as the explicit, agent-agnostic
  override. `--check` now verifies drift across every resolved target.
- The Codex-specific `agents/openai.yaml` composer metadata is deliberately
  omitted — it's not part of the standard, and implicit description-matching
  surfaces the skills in Codex without it.

### Added — `scribe-kb-tidy` agent skill
- The embedded skill bundle (`scribe skill install`) now ships a second skill,
  **`scribe-kb-tidy`**, alongside `scribe-kb`. It's a procedure for working the
  `scribe lint` content-quality queue an agent can't auto-fix: split bloated
  articles, expand/merge thin stubs, archive overgrown rolling files, and merge
  KB-self-named directories. Grounded in real KB cleanups — it's honest about
  which classes have a battle-tested recipe (rolling-archive, self-named-dir
  triage) versus which are greenfield (split, merge), enforces "mechanical is
  safe, judgment is propose-first," and carries a `references/FIELD_NOTES.md`
  with the archive-naming/frontmatter reality, the 150-vs-200 threshold gap, and
  the parser-vs-scanner convergence trap. `scribe skill install` writes each
  skill to its own `<target>/<skill-name>/` subdirectory; `scribe skill list`
  enumerates both.
- The `scribe lint` "Needs review" footer now names the skill: it points at
  `scribe lint -v` for the file list and the `scribe-kb-tidy` skill to walk an
  agent through the fixes.

### Added — `scribe lint` explains what it can't auto-fix
- The remediation footer gains a **"Needs review (no automatic fix):"** section.
  The content-quality warning classes with no fix command (bloated / thin /
  rolling-overgrown / self-named directory) each print their remediation action
  (split / expand / archive / merge), and the footer points at `scribe lint -v`
  to list the files — so a passing run with N warnings never leaves them silently
  unexplained (previously the footer went blank when no class had a command).
- `scribe lint` now surfaces **`--fix`-able frontmatter** as its own warning
  class. A file that passes validation but whose frontmatter `--fix` would still
  backfill (a tolerated-but-unset `authority:`, list defaults, a slash date) is
  counted and routed to `scribe lint --fix` — so `lint` predicts what `--fix`
  will change instead of reporting "clean" and then rewriting N files on the next
  run (the "lint said nothing, --fix fixed 12" gap). The check is a pure dry-run
  of the fixer, so the two can't disagree.

## [0.4.1] — 2026-07-15

A reliability patch centered on frontmatter convergence: the deterministic
fixers (`scribe lint --fix`, `scribe tier write`) now reach a fixpoint on
malformed frontmatter instead of silently no-op'ing or oscillating, the
extraction seam that produced the malformed frontmatter is closed at the source,
and `scribe lint` gained a "how to fix" footer plus a regression net. Also clears
two hosted-model (MiniMax M3 / Together) truncation and empty-envelope losses.

### Fix — the frontmatter fixers converge
- One root cause spanned the family: `parseFrontmatter` and the line-level
  scanner read a malformed opening fence differently, so `scribe lint --fix`
  reported "clean" while `scribe tier write --missing-only` rewrote the same file
  every run (`wrote=1` forever). Three fence classes now normalize to a bare
  `---`: duplicate top-level keys (collapsed last-wins to match the validator),
  a joined `--- title:` fence (split), and a trailing-whitespace `--- ` fence
  (~36 files on the reference KB). A nested `frontmatter:` map — the extraction
  artifact where a source file's own frontmatter was wrapped instead of merged —
  is stripped, promoting the more specific nested `domain` first. `tier write`
  now skips any file it can't parse cleanly and flags it for `--fix` instead of
  oscillating. `autoFixArticle`'s honesty guard re-parses its own output, so a
  file is never "fixed" into valid-looking garbage. Verified end-to-end on a
  6.5k-article KB: `lint --fix` converges to 0 and `tier write` reports 0
  malformed-fence skips. (4870562, d285702)

### Fix — the malformed-frontmatter producer seam is closed
- Traced the origin: raw source articles are clean; both artifacts (the nested
  map and the trailing-whitespace fence) came from the off-Anthropic extraction
  envelope path, where a local/hosted model has no tool-use schema enforcement so
  its raw action `content` reached disk verbatim. `clampEnvelopeFrontmatter` now
  normalizes a malformed opening fence at write time — sharing the exact
  `normalizeOpeningFence` helper with `--fix` so the write-time seam and the
  on-disk healer can't disagree — and the 8 envelope prompts were reworded off
  the literal `frontmatter` placeholder a weak model echoed as a nested key.
  (ff69ff0)

### Fix — hosted-model truncation and empty envelopes
- Hosted requests now send an explicit `max_tokens`; omitting it let Together's
  2048-token default silently truncate dream envelopes (`ok=true`, output exactly
  2048), and a `finish_reason=length` now logs a warning. Pass-2 moved to a
  strict `json_schema` envelope with a token raise, closing a MiniMax M3
  empty-`{}` loss that dropped ~20-40% of envelopes under `json_object`. A dead
  Together FP8 slug was retired from the docs. (a620b92, 49b4468, 65bc759)

### Added — lint tells you how to fix what it found
- `scribe lint` now closes with a **"To fix, run:"** footer naming the exact
  command(s) for whatever it surfaced (`scribe lint --fix`, `scribe tier write
  --missing-only`), plus the residue no command repairs (missing title, invalid
  confidence). The `--fix` hint shows on any error now, not only mechanical ones.
  (22858ce, c19db60)
- **Nested-`frontmatter:` warning (Phase 5).** Lint warns on a stray nested
  `frontmatter:` map so a regression is visible instead of silently valid (these
  PASS frontmatter validation). Detection reuses the fixer's own predicate — lint
  warns *iff* `--fix` would strip it — so the check and the fixer can't drift
  apart. Routes to `scribe lint --fix` via the remediation footer; 0 false
  positives on the clean reference KB. (8cb9fd6)

## [0.4.0] — 2026-07-10

Everything that accreted on `main` after the v0.3.0 team-KB release, cut as one
minor: an agent-facing `scribe drop` CLI, daily `dream --hot` consolidation,
priority lanes for the pending-session queue, self-healing cron plists, a
KB-first adoption metric, and a Go 1.26.5 security bump. Path-keyed project
identity is the one behavior change — migrated automatically, idempotently, on
first load.

### Security — Go 1.26.5 clears the Encrypted Client Hello advisory
- The Go toolchain moves 1.26.4 → 1.26.5, single-sourced in `go.mod` and honored
  by CI's `go-version-file` and the release container's `GOTOOLCHAIN=auto`. This
  clears stdlib advisory **GO-2026-5856** — an Encrypted Client Hello privacy
  leak in `crypto/tls` that `govulncheck` flagged as reachable from scribe's own
  code, turning the `vuln` CI job red. Direct and indirect `golang.org/x` deps
  ride along in the same pass: `x/sync` 0.21.0 → 0.22.0, `x/net` 0.56.0 → 0.57.0,
  `x/sys` 0.46.0 → 0.47.0. `make ci` (test + race + golangci-lint + govulncheck)
  is green again.

### Added
- **Cron plists self-heal across upgrades.** `cron install` digest-stamps every
  plist it writes; a scribe-authored plist whose content no longer matches what
  the current binary would generate is refreshed without `--force`, while
  unstamped or hand-edited files are never auto-touched. `scribe doctor` gains a
  `cron-plists` drift row (ok/stale/hand-edited/missing per job), and the brew
  formula's `post_install` runs the new `scribe cron install --if-installed` —
  a silent no-op unless cron was already opted into — so `brew upgrade` picks up
  new or changed scheduled jobs automatically. Existing installs need one
  `scribe cron install --force` to adopt stamping. Install also heals load
  state — a current plist that isn't loaded into launchd gets bootstrapped —
  and bootstrap retries once to absorb launchd's bootout-teardown race
  (exit 5), both hit live on the first adoption run. (#54)
- **`scribe drop`** — validated drop-file authoring CLI. Agents (and humans)
  author well-formed drop files from any project without hand-rolling
  frontmatter; the scribe-kb skill and both handshake templates now point at it,
  with hand-written YAML kept as the no-scribe-on-PATH fallback. (#21)
- **`scribe projects add --from-sources`** enrolls every `sources.include`-listed
  repo in one pass — globs expand, non-git paths are skipped with a one-line
  reason. (#28)
- **Priority lanes for the pending-session queue.** High-signal sessions mine
  first regardless of arrival order (Hot/Normal lanes inside each size pool);
  floor-reservation admission plus 7-day aging promotion prevent starvation, and
  `scribe status` shows the lane split. The queue file gains a 4th column with a
  back-compat parser for all legacy line shapes — no migration needed. (#22)
- **`scribe dream --hot`** — daily hot-domain mini consolidation between weekly
  dreams. Auto-selects the single most-touched domain since the last pass,
  self-gates on churn / recent-dream / budget so idle days cost nothing, and
  ships its own scoped prompt pair. Scheduled daily at 03:10. (#24)
- **KB-first adoption metric.** `scribe sync` measures how often agent sessions
  query the KB before their first edit (derived from ccrider, marker format
  pinned against ccrider's own importer source), caches it in run records, and
  surfaces 7d/30d ratios in `scribe status` and per-machine digest notes —
  never in the committed team digest. (#23)
- **Failure traces in extraction prompts.** All 15 extraction templates now ask
  for approaches that were tried and rejected (and why) plus the conditions
  under which the chosen fix breaks; a matching KB-wide convention rule ships in
  the embedded kb-CLAUDE.md. (#42)
- **Progress heartbeat during long LLM calls** — one stderr line every 30s, so
  a hung run and a slow run are distinguishable in cron logs. (#19)

### Changed
- **Project manifest identity is path-keyed** instead of basename-keyed, with
  automatic, idempotent in-place migration on first load. Two checkouts sharing
  a basename no longer collide; worktrees still fold into their main checkout;
  same-basename projects get unique display names. (#8)

### Fixed
- `update_frontmatter` envelope actions tolerate the alternate merge-map keys
  small local models invent (`set`/`fields`/`updates`) instead of erroring with
  "empty frontmatter map"; the ollama dream prompts also now spell out the
  required shape. Found on the first real `dream --hot` run (gemma3:12b). (#53)
- Regenerated `_index.md` synopsis lines mask credential-shaped strings in
  team KBs, so a reindex can never resurface a value the commit gate held. (#5)
- `scribe doctor` now surfaces held stop-word files (previously only visible
  via `git status`), and run locks are scoped per-KB — an unrelated KB's sync
  no longer blocks another KB's runs or the hourly auto-commit. (follow-ups to
  #25/#26)

### Also in 0.4.0 — landed on main after the v0.3.0 tag was cut
- **Stop-words commit gate** (#25): user-defined words hold (or mask) a document
  out of the KB at commit time — whole-word case-insensitive by default,
  `/regex/` opt-in, union of the shared `scribe.yaml` list and a personal
  never-committed one. Same fail-closed posture as the secret gate.
- **`scribe projects add <path> [--local] [--domain] [--name]`** (#41/#28):
  one-step enrollment for repos with no session history, with
  comment-preserving `scribe.yaml` editing — and the `scribe.local.yaml`
  merge footgun fixed: local `sources.include`/`exclude` now UNION with the
  committed list instead of silently replacing it.
- **doctor/status KB-scoping completed** (#27): cron kb-scope headline,
  manifest-scoped session backlog, per-collection qmd status.
- **#26 follow-ups**: per-KB scheduler cadence gating, machine-level
  `daily_output_token_ceiling` across KBs, multi-KB watcher.
- Internal: the three `nolint:gocognit` LLM drivers decomposed on top of a
  scripted stub-provider harness (#9).

## [0.3.0] — 2026-06-30

The big one: scribe grows from a single-user tool into one a small team can
share. A handful of devs can point scribe at the same git-backed KB —
fresh-clone bootstrap, pull-merge-reindex on every sync, one machine elected to
dream, per-teammate subscriptions, and `scribe promote` to move an article from
your personal KB into the shared one. A config-trust layer keeps a shared
`scribe.yaml` from quietly widening what gets ingested or where content is sent.

Alongside that: offload the pipeline to hosted inference when local Ollama is
inconvenient (e.g. a Mac mini running hot in summer) — without losing the
local-Ollama or `claude -p` options; a machine-level KB registry so one cron job
set serves every KB; and a `scribe cost` overhaul so multi-KB, multi-provider
spend is legible and reconciles with the provider's own dashboard.

### Added — shared team knowledge bases
- **Multi-writer shared KB.** A team can point scribe at one git-backed KB.
  `scribe init --team` scaffolds it; teammates fresh-clone and scribe rebuilds
  the local manifest from committed state. Every `scribe sync` pulls, merges,
  and reindexes before extracting, so each run sees teammates' new pages.
  Derived/coordination files get semantic auto-merges and scribe never leaves a
  half-finished rebase behind.
- **`scribe promote <article> --to <kb>`** copies an article from your personal
  KB into another (e.g. the shared team KB) with provenance recorded — the
  personal → team curation path. Derived/coordination files are refused as
  promotion sources.
- **Team dashboard** at `wiki/_digest.md` — a generated activity/ownership view
  with per-domain owners routing.
- **One machine dreams.** `scribe dream` takes a leader lease via a committed
  lease file, so on a shared KB only one machine runs the weekly consolidation
  instead of every teammate's cron racing.
- **Pull subscriptions** surface teammates' new articles in domains you care
  about; a **shared extraction ledger** lets teammates skip revisions another
  machine already extracted.
- **Project approval gate.** Discovered projects start pending; `scribe projects
  {list,approve,ignore,review}` controls what enters the pipeline, and cron /
  `scribe init --team` surface pending approvals. Discovery is further gated by
  `allowed_remotes` (git-remote identity) and `sources` include/exclude filters
  (`scribe init --allow/--disallow`).
- **Contributor attribution** stamps a `contributor:` frontmatter field on new
  articles at commit time — including scribe's own debounced sync commits.
- **Team-mode secret-scan gate** holds any staged file with a likely secret
  (entropy-confirmed) out of the commit and logs it loudly — never the secret
  itself. Covers staged `raw/` markdown, not just wiki dirs.

### Added — hosted OpenAI-compatible providers (#43)
- A new `openai-compat` provider path speaks `/v1/chat/completions`, so
  `llm.provider: together` (or `groq`, `fireworks`, `huggingface`, or a generic
  `openai-compat` with `llm.base_url`) routes the **whole** pipeline through a
  hosted endpoint. Local Ollama stays the default and `claude -p` is untouched —
  all three backends coexist, and nothing routes to a paid provider without
  explicit config.
- The API key resolves, in order, from the provider's env var (e.g.
  `TOGETHER_API_KEY`), the generic `SCRIBE_LLM_API_KEY`, or — the stable,
  cron-friendly path — `llm_api_key` / `llm_api_keys` in
  `~/.config/scribe/config.yaml`, so the key lives per-machine and never in a
  shareable KB repo.
- Optional `llm.pricing` map (USD per 1M input/output tokens) bakes real dollar
  costs into the cost ledger for hosted models.
- Non-anthropic providers auto-flip absorb pass-2 to JSON mode (the `claude -p`
  tools path is anthropic-only), and every seam parsing hosted-model JSON
  defends against shape drift.

### Added — single-KB quality of life
- `scribe config update` appends commented docs for options added since the KB
  was scaffolded, so an older `scribe.yaml` can adopt new settings without a
  hand-merge (defaults unchanged).
- Extraction prompts now carry a research-before-create dedup protocol — the
  model checks for an existing article before proposing a new page, cutting
  near-duplicate fan-out.
- `scribe sync` folds linked git worktrees into their main project entry instead
  of enrolling each worktree as a separate project.
- `scribe doctor` flags foreign LaunchAgents that drive the same binary or KB
  (duplicate jobs running twice per slot); `scribe lint`/`doctor` detect
  unresolved git conflict markers left in articles by a botched merge.
- Quieter startup, a `--version` flag, and a one-line strictness-hold summary in
  place of one held-article line per file.

### Changed — runaway-spend backstop now covers every metered provider
- `sync.daily_anthropic_output_token_ceiling` is generalized to
  `sync.daily_output_token_ceiling` (the old key is still honored). It halts the
  day's run once the output-token ceiling is hit across anthropic **and** hosted
  providers; local Ollama is exempt (free). `doctor`'s ceiling check follows.

### Changed — `scribe cost` is multi-KB and provider-aware
- Aggregates **every registered KB by default** — hosted providers bill per API
  key and one key usually serves all of a machine's KBs, so the combined total
  matches the provider dashboard (verified to the cent against Together). Scope
  to one KB with `--kb <name|path>`, `-C`, `SCRIBE_KB`, or by running inside a KB.
- Adds **By provider** and **By KB** rollups, so spend per backend (anthropic /
  hosted / local) and per KB is visible at a glance.
- Measured dollars are now the headline number; the estimate for un-instrumented
  calls moved to the Coverage footnote instead of the old unreadable
  `$92.80+~$0.45` cell. Numbers are comma-grouped, wallclock is humanized
  (`47h20m`), and the tables carry header/total rules.

### Added — KB registry + KB-agnostic scheduler (#26)
- A machine-level KB registry (`kbs:` in the user config) drives
  `scribe each -- <subcommand>`, which runs a command in every registered KB.
  Cron LaunchAgents now invoke `scribe each` instead of a hardcoded KB, so one
  job set serves every KB; per-KB behavior still comes from each KB's own
  `scribe.yaml`/`scribe.local.yaml`.
- `scribe.local.yaml` (gitignored) is the per-machine override layer — provider
  routing, capture handles, subscriptions — applied after team-config trust
  enforcement, so it always wins locally without leaking to a shared KB.

### Security — team-mode trust now locks the full LLM routing surface
- The team-KB trust layer locks `llm.provider`/`llm.model` and every per-op
  provider/model (absorb passes, contextualize, dream, extract, session-mine,
  assess, deep-ingest, relations) — not just the URLs. A *named* hosted
  provider (`together`/`groq`/…) carries a built-in base URL, so the previous
  "every URL is locked, so a provider flip can only reach a trusted endpoint"
  reasoning was false once #43 landed: a pushed `provider: together` redirected
  a teammate's KB content to Together with nothing to catch it. All twelve
  (provider, model) pairs now revert to the trusted snapshot on drift and show
  up in `scribe config diff`. KBs trusted before this shipped keep working
  unchanged — the next `scribe sync` silently records the current routing as
  trusted (no re-approval needed unless other keys also drifted).
- `ingest.inbox_path` is now containment-checked: a value that resolves outside
  the KB root is refused, so a repo-controlled config can't make `sync` drain
  an out-of-tree directory and ingest arbitrary local files.
- KBs never harvest each other: ingestion and discovery walk up to the nearest
  `scribe.yaml`, so a session or project nested inside another KB is never mined
  into this one (no more `readme.md → readme.md.md` self-extract fan-out).
- `scribe` fails closed on an unparseable `scribe.yaml` for gate and LLM
  commands rather than silently proceeding with defaults.

### Fixed — hosted-provider follow-ups
- Top-level `llm.model` now cascades into the absorb passes for hosted
  providers, so the documented "move the whole pipeline to the cloud" config no
  longer fails on the absorb/contextualize stage with an empty/`haiku` model.
  Contextualize also cascades `llm.provider` like the other passes.
- `scribe init` re-pointing `kb_dir` preserves the user config's api keys, KB
  registry, and contributor instead of rewriting the file wholesale.
- Hosted-provider 429s are recorded as `rate_limit` (not `other`) in the cost
  ledger; `scribe cost` rows sort by the dollar figure they actually display
  and the table renderer tolerates ragged rows.

### Added — output & CLI ergonomics (#15, #16, #17)
- `scribe lint` groups warnings by class in the default view — e.g.
  `412× index_tier missing  (run: scribe tier write --missing-only)` — instead
  of a flat per-file stream that buried real signal under hundreds of identical
  lines. `--verbose`/`-v` restores the per-file lines; `--quiet`/`-q` (used by
  `sync` mid-extract) prints only per-file ERRORs plus the verdict. Errors stay
  per-file in every mode. (#15)
- `scribe --help` groups the 60+ subcommands into titled sections — Core,
  Content, Quality, Team, System, Debug — via Kong `group:` tags, with a
  regression test that fails if a new command lands ungrouped. (#16)
- `scribe status` separates the backlog **held by policy** (strictness=high with
  no absorb opt-in, or projects over `sync.max_extract_files`) from genuinely
  **pending** work, so a steady-state held backlog no longer reads as actionable.
  (#17)

### Changed — build/deploy split & quieter discovery (#18, #20)
- `make build` now compiles only to the repo-local `./bin/scribe` and never
  touches `~/.local/bin`; the deploy moved to a separate `make install`. On
  macOS this stops a routine rebuild from invalidating the chat.db Full Disk
  Access grant — only `install` replaces the live binary (and reminds you to
  re-run `scribe fda`). (#18)
- `sync --discover` collapses the per-project "unchanged, skipping" lines into a
  single summary instead of one line per project, so the cron log surfaces real
  activity. (#20)

### Internal — lint ratchet, coverage, dependencies
- The lint ratchet enables 17+ more golangci-lint analyzers (gocritic, intrange,
  perfsprint, errchkjson, usestdlibvars, usetesting, wastedassign,
  rowserrcheck/sqlclosecheck, …) and fixes every hit; `nolintlint` now requires
  each `//nolint` to name its linter and a reason. (#32)
- Substantially expanded `cmd/scribe` test coverage — structural lint phases,
  identity proposals, session-log repair/pre-filter, graph subcommands, capture
  I/O, cost estimation and retry policy. (#34)
- Dependency bumps: `go-sqlite3` 1.14.47, `html-to-markdown` 2.5.2, plus CI
  actions (`actions/checkout`, `actions/setup-go`, `golangci-lint-action`, …)
  via Dependabot (#44–#49).

> Note: features #15–#18 and #20 above were originally developed before the
> hosted-provider work but were accidentally closed unmerged when a base branch
> was deleted; they were relanded (patch-equivalent, reconciled against current
> `main`) via #50.

## [0.2.29] — 2026-06-03

Harden the shared LLM-action executor against the failure class behind a real
KB-corruption incident: destructive ops (overwrite, provenance writes, decay
flags) are now gated by how much the model that proposed them actually saw.
Plus a contextualize-quality fix and a clean security baseline.

### Fix — only a content-grounded consumer may overwrite a curated doc
- `applyWikiActions` is shared by ~8 consumers; the `AllowOverwrite: true`
  option — designed for pass-2 absorb, which regenerates a page from that
  page's *own* full source — had been copy-pasted to every call site. A
  session-mine run consequently overwrote an 88-line, 14-study research hub
  with a thin session-grounded reconstruction.
- New `entityWriterApplyOptions()` policy: dream, session-mine, codex-mine,
  assess, project-extract, and deep-extract all run with `AllowOverwrite`
  off and `ProtectProvenance` on. **pass-2 absorb is now the only consumer
  that overwrites** — a single, defensible line.
- `ProtectProvenance` restricts `update_frontmatter` to a safe key allowlist
  (`updated`, `status`, `tags`, …) and drops identity/provenance keys
  (`sources`, `created`, `title`, …) a blind consumer cannot have grounded.

### Fix — decay markers can no longer land on fresh docs
- The decay-candidate marker asserts "stale, >60 days old, deletion
  candidate." A dream run that ignored the (often empty) stale list had
  stamped 114 markers on docs updated <60 days prior. `applyWikiActions` now
  refuses a decay-marker append when the target's `updated:` is within 60
  days, and skips a double-stamp when a marker is already present. Both
  guards run before the dry-run gate, so `dream --dry-run` surfaces them.
- The legacy monolithic `dream.md` delete step now re-verifies staleness from
  the article's own `updated:` and never deletes on a marker alone — closing
  the only path that could act destructively on a bogus marker.

### Fix — contextualize stops leaking the capture date and inverting stats
- The raw article's YAML frontmatter (which carries an ingest `captured:`
  date) is stripped before the model sees the body; the authoritative source
  and publication date are passed via `SOURCE_META` instead. Kills the
  "study dated June 2026" class where a small model grabbed the capture month
  as the publication date.
- The prompt adds a "name the topics, not the numbers" rule, and a new
  `degenerateContextReason` check rejects breadcrumb/echo output instead of
  splicing it — the file is retried next run rather than persisting garbage.

### Build — one Go-version source, clean vuln baseline
- Go toolchain pinned to 1.26.4 from a single place (go.mod `toolchain` plus
  `go-version-file` in CI); clears stdlib advisories GO-2026-5037 /
  GO-2026-5039 and bumps x/net, x/sys, x/crypto, x/text, and
  html-to-markdown/v2. `make ci` (test + race + golangci-lint + govulncheck)
  is green.

## [0.2.28] — 2026-05-27

Make `contextualize` attribute from fact, not guesswork — and recommend a
Mixture-of-Experts local model that delivers 27–30B-class quality at
small-model speed on Apple Silicon.

### Fix — contextualize attributes from captured source metadata
- New `contextualizeSourceMeta` (contextualize.go) pulls `title` +
  `source_url`/`source_path` from each raw article's frontmatter and feeds it
  into the `contextualize.md` prompt as an authoritative `{{SOURCE_META}}`
  field, instructing the model to take the publisher from the source URL's
  domain — not from an organization merely *discussed inside* the article.
- Removes the small-model failure where the retrieval paragraph invented the
  source (e.g. a 4B model attributing a Turing Post newsletter to "Jack Clark
  at Anthropic", or copying the prompt's own example paragraph). Both raw and
  wiki contextualize paths flow through the one fixed function; the change is
  provider/model-agnostic (Anthropic or Ollama).
- No regression: articles without a source field (~30% of a real corpus) fall
  back to body inference exactly as before, and `loadPrompt`'s placeholder
  guard strips an unsupplied `{{SOURCE_META}}` cleanly.

### Docs — recommend qwen3:30b-a3b for high-quality local writes
- README local-mode now recommends `qwen3:30b-a3b-instruct-2507` (MoE, ~3B
  active params) for the high-quality `absorb.pass2` role on Apple Silicon:
  benchmarked ~4× faster than dense `gemma3:27b` (≈41 vs ≈10 tok/s on an M4
  Pro, ≈90 tok/s via MLX) at comparable quality, because LLM decode is
  memory-bandwidth-bound and MoE activates far fewer params per token.
  `gemma3:4b` remains the default contextualize model.

## [0.2.27] — 2026-05-25

Stop a KB from ingesting itself, and ship the cleanup tooling for KBs already
hit. Reported by a user whose `scribe.yaml` repo was being processed as one of
its own source projects, producing duplicate wiki pages (`readme.md`,
`readme.md.md`, `readme_md.md`). The trigger had **six** independent entry
points, plus a feedback loop — every sync auto-commits, so the KB's git SHA
changes and it re-extracts on every run — so the duplicates grew without bound.
Empirically the contamination came through **session mining**, not project
discovery, so the session-side guards are load-bearing, not just the obvious
"detect `scribe.yaml` and skip".

### Fix — a KB can no longer ingest itself (all six vectors)
- Shared predicate `isScribeKB` / `isWithinKB` / `sessionInKB` (manifest.go),
  consulted at every ingestion door:
  - project discovery, Claude + Codex — `manifest.isIgnored`
  - already-manifested re-extraction — `projectsNeedingExtraction` (sync.go)
  - cron triage SQL — `buildKBExcludeClause` (triage.go)
  - SessionEnd hook queue, which mines by ID and bypassed triage — `hook.go`
  - legacy IDs already in the pending queue — `preFilterSessions` (sync.go)
  - Codex session mining — `codex_mine.go`
- `validateActionPath` (wiki_actions.go) refuses to *write* a doubled `.md.md`
  page — closes the filename-as-title fingerprint at the seam.

### Add — cleanup tooling for KBs already contaminated
- `scribe lint` flags self-ingestion artifacts: `*.md.md` (ERROR), `<x>_md.md`
  shadowing `<x>.md` (WARN), and directories named after the KB itself (WARN).
- `scribe lint --fix` (full run) now also, all git-recoverable:
  - removes/renames the filename-as-title duplicates (`foo.md.md`, `foo_md.md`),
  - collapses **byte-identical** duplicate pages, keeping the shallower
    canonical path (frontmatter-differing near-twins stay a human call),
  - removes paths carrying an unsubstituted `{{VAR}}` template placeholder
    (e.g. `projects/{{DOMAIN}}/…`).
- `scribe lint --duplicates` (new): structural, no-LLM content-duplicate scan —
  exact normalized-body hashes + token-overlap near-dups via an inverted index
  — writes `wiki/_duplicates.md` for review. Report-only.
- `scribe doctor` adds `kb-as-project` (manifest lists a scribe KB) and
  `placeholder-artifacts` (a `{{VAR}}` leaked into a KB path) warnings.
- New weekly `lint-duplicates` LaunchAgent (Sat 1:15am); `scribe cron install`
  picks it up. The existing weekly `lint --fix` job runs the cleanups above.

### Fix — alias YAML corruption (surfaced during the sweep)
- `apply-identities` wrote unquoted `- @handle` alias entries — invalid YAML
  that silently corrupted `people/*.md`. `yamlQuoteScalar` (new) quotes at every
  alias-write site; `normalizeAliasesBlock` (lint_fix.go) repairs already-broken
  files via `lint --fix`, conservatively (already-valid quoting is left intact).

### Tests
- New coverage: KB-detection predicates, triage exclude clause, doubled-ext
  path rejection, doctor `kb-as-project` + `placeholder-artifacts`,
  self-ingestion / byte-identical / placeholder dup detection + fix, YAML scalar
  quoting, alias-block repair, content-duplicate exact + near tiers. `make ci`
  clean (golangci-lint 0 issues, `-race`, govulncheck).

## [0.2.24] — 2026-05-16

Unify envelope content sanitization into one apply-time seam. 0.2.23
fixed the path/op robustness class centrally (every envelope consumer
inherits `validateActionPath`), but the two content guards — fabricated
`[cNN-fM]` fact-ID strip and `related:` YAML normalize — were hand-wired
into only the two absorb call sites. The other six envelope consumers
(dream, assess, extract, deep, session-mine, codex-mine) could still
write local-model-corrupted content straight to disk. Under a 100%-ollama
config every one of those runs on a local model, so this was the exact
0.2.23 corruption class, one field over, on the callers that never got
the fix.

### Fix — content robustness now centralized like the path guards
- New `sanitizeEnvelopeContent` seam runs at the top of
  `applyWikiActions`, beside the existing path-guard boundary, gated by
  `ApplyOptions.SanitizeContent` (+ `ValidFactIDs`; nil ⇒ strip every
  `[cNN-fM]`, matching the prompt's drop-the-bracket fallback).
- pass-2's ~40-line inline strip block and absorb-single's hand-rolled
  `normalizeEnvelopeRelated` call are deleted — both route through the
  seam with identical behavior.
- dream / assess / extract / deep / session-mine / codex-mine opt in
  with one line each and inherit both content guards; the
  local-model corruption gap on those six paths is closed.
- Backward compatible: callers that don't set `SanitizeContent` are
  byte-identical to before; repairs log through the `envelope` channel
  (no `ApplyResult` schema change). single-pass now also strips
  fabricated fact-IDs (it runs no facts pass, so any `[cNN-fM]` there
  was always fabricated).

### Tests
- `wiki_actions_test`: opt-in strips all IDs + normalizes `related:`;
  `ValidFactIDs` keeps grounded IDs and strips the rest; opt-out is
  byte-identical; already-correct `related:` survives intact.

## [0.2.23] — 2026-05-16

Pass-1 entity fan-out cap + local-model pass-2 hardening. Three bugs
surfaced by the 2026-05-15 gemma3:27b-vs-12b pass-2 A/B (see
`docs/entity-fanout-cap-plan.md` + the `local-model-followup-plan.md`
2026-05-16 addendum). The headline fix is a chunker floor, not a model
downgrade — `pass2_model` stays `gemma3:27b`.

### Fix — runaway entity fan-out (thermal root cause)
- `chunkByHeadings` split at *every* heading with no minimum size: a
  588-word note became 13 ~45-word "chapters" → ~35 entities → pass-2
  ground the GPU ~80 min serially.
- New `chunkOptions.MinChunkBytes` (default 6 KB) coalesces
  sub-minimum heading sections; large sections are untouched; `0`
  disables. Also clears the `gemma3:4b` pass-1 timeout/parse
  instability on big docs.

### Fix — local models corrupt `related:` frontmatter
- Local models emit invalid YAML for `related:` (bracket-stripped
  bare lists, escaped garbage). `normalizeRelatedFrontmatter` rewrites
  any form back to canonical quoted `"[[X]]"`, applied via
  `normalizeEnvelopeRelated` before the pass-2 and single-pass
  applies. Model-agnostic; passthrough when there is no frontmatter /
  no `related:`.

### Fix — model-invented top dir dropped the entity
- A hallucinated top directory (`middleware/foo.md`) silently dropped
  the entity. New `errUnknownTopDir` sentinel + opt-in
  `ApplyOptions.RemapUnknownTopToWiki` re-homes it under `wiki/`. The
  remap is re-validated, so absolute / traversal / `_`-prefixed paths
  stay hard-rejected and the shared sandbox is unchanged for every
  other envelope caller.

### Tests
- `chunker_test`, `wiki_actions_test`; existing chaptered/headings
  fixtures realigned to the corrected contract.

### Verdict
- Keep `pass2_model: gemma3:27b` — `gemma3:12b` corrupts ~47% of
  `related:`. The thermal fix is the fan-out cap, not a model
  downgrade. Fix B (a hard `MaxEntities` cap) is deliberately
  deferred.

## [0.2.22] — 2026-05-15

Codex session mining (C3) — closes the Codex loop. Discovery (0.2.15)
finds projects touched only via Codex; the AGENTS.md handshake
(0.2.17) makes Codex sessions write drop files; **0.2.22 distills the
Codex sessions themselves into the KB**, the same triage→envelope→wiki
treatment ccrider sessions get. Scribe now has full (not partial)
Codex support.

### Why this was small
The only ccrider-specific surface in the session-mine path was the
transcript source. Everything downstream (renderTranscriptForPrompt,
runSessionEnvelopeOnce, applyWikiActions, the session-extract prompt
family) is transcript-source-agnostic and reused unchanged.

### Schema (verified, not guessed)
A real Codex CLI "review this project" session run in this repo on
2026-05-15 produced a 176-event rollout that served as the schema
probe. The earlier C3 plan's event-type table was materially wrong;
the parser is built against ground truth (fixture pinned at
`testdata/codex/rollout-transcript.jsonl`):

- Codex writes the **OpenAI Responses-API item schema**. `response_item`
  is the canonical model I/O stream and the **only** one consumed.
- `event_msg` is a parallel UI/telemetry stream whose content-bearing
  events (`user_message`, `agent_message`) **duplicate**
  `response_item/message`; the rest is noise (`token_count` is the
  single most frequent event). Consuming both double-counts every
  turn — the trap the guessed table fell into.
- `reasoning` items are `encrypted_content` only — unrecoverable,
  skipped. The synthetic leading `<environment_context>` user turn is
  dropped so it can't skew triage scoring.

### Added
- `fetchCodexTranscript` (codex_transcript.go) → `[]sessionTurn`,
  the same shape ccrider mining consumes. Malformed line → skip
  (non-fatal); empty rollout → empty slice.
- `walkCodexRollouts` — lookback-windowed rollout walk; unlike
  `walkCodexSessions` it does **not** dedupe by cwd (each session is a
  distinct minable transcript).
- `scoreText` — pure, in-process triage scorer (ccrider scores via
  FTS5 BM25; Codex rollouts aren't in any DB). Shares
  `TriageConfig.Resolve()` so there is one keyword/weight definition.
- `wiki/_codex_sessions_log.json` — durable processed-set keyed by the
  rollout's session_meta id (survives session resume); mirrors
  `_sessions_log.json`, reuses its generic helpers.
- `mineCodexSessions` driver + sync Phase 2.55 hook. Reuses the
  session-mine provider/config and the `session-extract-*` prompt
  family (no new prompts). Respects the 0.2.21 `--dry-run` contract.
- `codex:` config block (`mine`, `sessions_max`, `lookback_hours`,
  `min_score`); surfaced in `scribe doctor`.

### Opt-in
Mining spends LLM tokens per session, so it is **opt-in**: set
`codex: { mine: true }` in scribe.yaml (matches `absorb.atomic_facts`'
opt-in precedent). It is a silent no-op without `codex_sessions_dir`.
Discovery and the handshake remain on by default as before.

## [0.2.21] — 2026-05-15

Read-only / portability contract hardening. Three contract violations
surfaced by a Codex CLI review of this repo (2026-05-15), all verified
against the code before fixing.

### Why
- `scribe doctor` / `scribe status` and any `--dry-run` appended a run
  record to `output/runs/` (which auto-commits to the KB repo) — so
  diagnostics and previews were self-modifying.
- `loadConfig` rewrote `scribe.yaml` (temp-write + rename) on *any*
  invocation missing a top-level `absorb:` key, including read-only
  ones — a hidden write on every inspect.
- `doctor` hard-FAILed when `~/Library/Messages/chat.db` was
  unreadable and pointed at the macOS-only `scribe fda`, even on
  Linux (README-supported) or on macOS with capture intentionally
  unused — a false hard failure off the capture happy-path.

### Change
- New optional `ReadOnly()` interface; `main()` skips the run-record
  write when the selected command is read-only. `doctor`/`status`
  implement it; every `--dry-run` invocation is detected generically
  via the `DryRun` field (no per-command boilerplate).
- `loadConfig` is now pure — it never writes. The first-use `absorb:`
  discoverability backfill moved to `maybeBackfillAbsorbBlock`,
  invoked only from the mutating entrypoints (`sync` on a real run;
  `init` already had its own explicit, confirmable backfill). UX is
  unchanged (cron sync backfills within one cycle).
  `SCRIBE_NO_CONFIG_BACKFILL=1` still forces strict purity everywhere.
- `doctor`'s FDA probe is capability-aware: only a hard FAIL on
  `darwin` *and* with capture configured; otherwise a skip (non-
  darwin) or `warn` (macOS, capture unconfigured). Never blocks
  Linux / capture-off setups.

### Tests
- `commandIsReadOnly` gate (doctor/status/`--dry-run` true; real
  `sync` false), `loadConfig` purity, `maybeBackfillAbsorbBlock`
  (append / `SCRIBE_NO_CONFIG_BACKFILL` / existing-key no-op), and
  FDA capability matrix (Linux emits no FAIL via a testable
  `runtimeGOOS` seam; macOS+capture-off warns, never FAILs).

## [0.2.20] — 2026-05-15

FxTwitter empty-tweet fix. An empty-text tweet (deleted, protected,
media-only, or one FxTwitter couldn't extract) is now a **failed**
fetch instead of a fake success.

### Why
- `fetchFxTwitter` returned success whenever `code==200 && tweet.id
  != ""` — it never checked that the tweet actually had text. A
  deleted/protected tweet still has a valid id, so it produced a
  ~12-word attribution-only body (`> ` empty blockquote + `— @user
  on <date>` + original-link) reported as `fetched_via: fxtwitter`.
- That fake-success article landed in `raw/articles/`, cleared the
  stub heuristics just enough to look real, and absorb burned a
  gemma3:27b two-pass on zero content. Worse, `capture --refetch`
  re-"succeeded" on it every run (non-empty boilerplate body) so the
  dead link was never parked — an effective per-link refetch loop.
  This was a major contributor to scriptorium's x.com backlog (60
  such captures) and the "Tweet content was never captured (empty
  blockquote)" absorb log noise.

### Change
- Extracted the response→result mapping into `fxTweetToResult` (pure,
  unit-testable without an HTTP round-trip) and added an
  empty/whitespace `tweet.text` guard that returns an error.
- An empty tweet now falls through to the next fetch tier
  (trafilatura → jina) and ultimately the intentional stub/park/
  refetch path: written as `fetched_via: stub`, skipped by absorb,
  parked in `wiki/_unfetched-links.md`, terminal (no loop).
- `trafilatura` and `jina` already rejected empty output; this brings
  FxTwitter in line with the other two tiers.

### Operational
- Existing fake-success x.com articles already in a KB are unaffected
  on disk, but with scriptorium at `strictness: high` (0.2.19) they
  no longer auto-absorb. They can be cleaned up by hand or left for
  `capture --refetch`, which will now correctly park the dead ones
  instead of re-"succeeding" forever.

## [0.2.19] — 2026-05-15

Eager absorb-log heal. Follow-up to 0.2.18's salvage: `loadAbsorbLog`
now rewrites a recovered log clean **immediately**, instead of relying
on the caller's article-completion `saveAbsorbLog`.

### Why
- 0.2.18 salvaged the corrupt log in memory but only persisted the
  repair when an article finished pass-2 and the caller saved. On
  scriptorium's config (gemma3:27b, `pass2_parallel: 1`) the first
  article takes 60-90 min of serial pass-2; a run interrupted before
  then left the file corrupt, so the next run re-evaluated the whole
  backlog from the same broken state — an effective cross-run loop
  that looked like "sync is stuck" (observed: a 77-min run with the
  log still unhealed because no article had completed yet).

### Change
- `loadAbsorbLog`, on successful single-value salvage, calls
  `saveAbsorbLog(path, salvaged)` before returning. The heal is now
  durable the instant *any* code path (absorb, ingest, estimate)
  opens the log — interruption-safe.
- The total-garbage fail-open path deliberately does **not** rewrite:
  overwriting an unrecoverable file with an empty log would destroy
  whatever a human might want to inspect. Only files we successfully
  recovered the real data from get clobbered.
- Clean files still take the strict-parse fast path with zero writes
  (idempotent — no rewrite churn on every load).

### Tests
- `TestLoadAbsorbLog_SalvagesAndEagerHeals`: file on disk is clean
  immediately after `loadAbsorbLog` with no caller save; a second
  load is byte-stable.
- `TestLoadAbsorbLog_TotalGarbageFailsOpenAndLeavesFileIntact`:
  unrecoverable file is left untouched for inspection.

### Operational note (not code)
- scriptorium `scribe.yaml`: `absorb.strictness` flipped `medium →
  high`. The raw/ backlog was 328 articles dominated by 59 x.com
  captures (many empty-blockquote failed fetches) all getting the
  full two-pass gemma3:27b absorb. `high` restricts auto-absorb to
  `absorb: true` / named-domain articles. Config-only, in the user's
  KB, not this repo.

## [0.2.18] — 2026-05-15

Envelope executor hardening. A single misbehaving envelope action could
silently corrupt scribe-generated artifacts and take the whole absorb
phase offline until the file was hand-repaired. Root-caused from a real
scriptorium incident: the dream/extract envelope `append`-ed an
LLM-fabricated record onto `wiki/_absorb_log.json`, which then failed
`json.Unmarshal` (`invalid character '{' after top-level value`) on
every subsequent `scribe sync`, aborting absorb each run.

### Fix — executor rejects writes to generated artifacts (Layer 1)
- `validateActionPath` now rejects any action whose basename starts
  with `_` (`_index.md`, `_backlinks.json`, `_absorb_log.json`,
  `_hot.md`, `_staleness.jsonl`, …). Every underscore-prefixed KB file
  is derived — regenerated by `scribe index` / `backlinks` / `stale
  build` / `sections build` / `contextualize` / the absorb-log writer.
  A model has no legitimate reason to author one. Deterministic guard;
  doesn't depend on prompt obedience. The bad action is recorded in
  `res.Errors` instead of mutating disk. Basename-checked, so a
  `_`-file in any wiki subdir is caught.

### Fix — append-to-missing promotes to create (Layer 2)
- `applyWikiActions` "append" case: when the target is missing
  (`errors.Is(err, fs.ErrNotExist)`), the content is written via
  `writeFileAtomic` as a new file and logged, instead of erroring.
  The model's intent ("this content belongs at this path") is still
  satisfiable; honoring it beats discarding a generation because the
  model picked the wrong op for a new file. Layer 1 runs first, so a
  `_`-prefixed missing target is still rejected, never promoted.

### Fix — absorb log is no longer abortable (Layer 3)
- `loadAbsorbLog` attempts single-value salvage on parse failure:
  `json.Decoder.Decode` reads exactly one JSON value and ignores
  trailing bytes, recovering the valid leading object. The caller's
  `saveAbsorbLog` then rewrites the file clean — self-healing on the
  next `scribe sync`, no manual step, no data loss (only the
  fabricated trailing fragment is dropped). If even the leading object
  is unparseable, it fails open with an empty log (absorb re-evaluates
  by content hash; `checkAbsorbDecision` dedupes) rather than aborting
  the phase. Verified against the real corrupt scriptorium file: 331
  entries recovered, fragment dropped.

### Hardening — prompt rule (Layer 4, defense in depth)
- 11 envelope prompts (`dream-*`, `extract-*`, `assess-ollama`,
  `deep-extract-*`, `session-mine-*`, `session-extract-*`,
  `absorb-pass2-json`) gained an explicit "NEVER target a file whose
  basename starts with `_`; use `create` for new, `append` only for a
  file you were shown exists" rule. Layer 1 is the actual guarantee;
  this reduces wasted generations (rejected actions still cost tokens)
  and improves local-model output.

### Tests
- `wiki_actions_test.go`: `_`-prefix rejection table (incl. subdir +
  nested cases, and underscore-mid-name still accepted); append→create
  promotion; existing-append unchanged; `_`-prefixed append still
  rejected (Layer 1 wins over Layer 2). The pre-existing
  `TestApplyWikiActions_AppendMissingFails` was rewritten to assert
  the new promote-not-fail contract.
- `absorb_log_test.go`: trailing-garbage salvage + self-heal
  round-trip, total-garbage fail-open, clean-file regression guard.

## [0.2.17] — 2026-05-15

Cross-agent KB handshake. `scribe init` now writes its KB block to **`~/.codex/AGENTS.md`** as well as `~/.claude/CLAUDE.md`, so OpenAI Codex CLI sessions get the same loop Claude Code sessions get: query the KB before decisions, write drop files for reusable knowledge. Pairs with the Codex *project discovery* shipped in 0.2.15 — discovery finds the projects, the handshake makes Codex sessions populate them. The drop-file half was always agent-agnostic (`scribe sync` scans `.claude/<kb>/` by path regardless of which agent wrote the file); this closes the instruction-injection half.

### `scribe init` — Codex AGENTS.md block
- New embedded `templates/codex-agents-md.md` — ~95% identical to `claude-md-kb.md`, three deliberate deltas: (1) leads with `qmd query`/`qmd get` via shell instead of the `mcp__plugin_qmd_qmd__*` MCP tool (Codex configures MCP differently in `~/.codex/config.toml`; shell qmd is always available), (2) an explicit note that `.claude/<kb>/` is the *shared* drop location both agents use, not Claude-specific, (3) opening paragraph mentions Codex project discovery.
- `installClaudeMD` generalised to `installAgentMD(path, tmpl, vars, check, yes)`; `installClaudeMD` + new `installCodexMD` are thin wrappers. Behaviour byte-identical — same four cases (missing / present-without-markers / in-sync / drifted), user content outside the markers never touched. The shared `<!-- scribe:begin … -->` markers are HTML comments, valid in any markdown file, so they work unchanged in AGENTS.md.
- New `--no-codex-md` flag mirroring `--no-claude-md`. The 2026-05-13 throwaway-path guard covers both handshakes — `scribe init -p /tmp/...` writes neither global file.
- Status-mode init collects template vars once and reuses them for both handshakes (was double-prompting in interactive mode).

### Doctor — `~/.codex/AGENTS.md block` row
- New row mirroring `~/.claude/CLAUDE.md block`: OK when the scribe markers are present, WARN when the file or block is missing. Never FAIL — Codex is optional. AGENTS.md is a softer contract than `~/.claude/CLAUDE.md` (Codex churned `codex.md` → `instructions.md` → `AGENTS.md`, and Desktop/managed installs may manage their own), so the row reports *presence of the scribe block*, not "Codex is reading it" — the latter isn't probeable.

### Tests
- `TestInstallCodexMD_Lifecycle` exercises create / in-sync no-op / drift-refresh / user-content-preserved against a fake `$HOME`. `TestInstallCodexMD_CheckModeNeverWrites` locks `--check` read-only. The existing throwaway-path and `--bind` regression guards extended to assert Codex AGENTS.md behaviour too.

### Out of scope (deliberate)
- Registering qmd as a Codex MCP server (auto-editing `~/.codex/config.toml`) — the shell `qmd query` fallback works everywhere; bigger blast radius, separate plan if wanted.
- Codex SessionStart hooks (`~/.codex/hooks.json`) as a dynamic alternative to a static AGENTS.md block — cleaner long-term, but H1 ships the static block first because it matches the proven Claude path exactly.
- Project-level `AGENTS.md` injection — only the global `~/.codex/AGENTS.md` is scribe-managed.

Plan: `docs/codex-handshake-plan.md`.

## [0.2.16] — 2026-05-14

Two follow-up fixes to the 100%-Ollama landing in 0.2.14. Closes the last `claude -p` callsite that fired during a normal `scribe sync` run, and stops the auto-flip log lines from repeating on every `loadConfig`.

### Fix — project extraction was still hitting Anthropic

- `extractProject` (sync.go) was the last `runClaude` callsite in the normal sync flow. Even with `llm.provider: ollama` set in `scribe.yaml`, sync silently billed Anthropic for every project's extraction step — `ollama ps` stayed empty during sync runs because none of the actual LLM work was hitting the local server.
- New `ExtractConfig` (`extract:` block in scribe.yaml) routes the per-project extraction step the same way dream/assess/deep do. Fields: `provider`, `model`, `ollama_url`, `mode` (tools | envelope), `max_file_chars`, `max_total_chars`, `timeout_min`, `num_ctx`. Defaults inherit from `llm:`.
- Auto-flip: non-anthropic provider forces `mode: envelope` (legacy tools path requires `claude -p`).
- New `cmd/scribe/extract_envelope.go` mirrors `deep_orchestrator.go` at project granularity. Go gathers the context (drops → KB `CLAUDE.md` → project `CLAUDE.md`/`README` → changed files → doc dirs), inlines it into a bounded prompt under `MaxTotalChars` (default 32 K), the model emits one `EnvelopeV2`, scribe applies through `applyWikiActions`.
- New `prompts/extract-anthropic.md` (preserves the legacy tool-mode prompt) and `prompts/extract-ollama.md` (envelope-mode JSON-out prompt) — picked by `promptForProvider("extract", …)`.
- Verified end-to-end against scriptorium: `xuku-enaia-main` (0 changed files) and `phd_knowledge-temp` extracted via gemma3:12b @ num_ctx=16384, ~1 minute per project, 3-4 envelope actions applied each, zero Anthropic calls.

### Fix — auto-flip log lines flooded sync output

- The "<op>.provider forces mode=…" log lines fired on every `loadConfig` call. A single `scribe sync` calls `loadConfig` 5+ times across its subcommand entry points, so the same 5 lines printed 25-30 times per run; subprocess scribes (lint, scan, index) added another batch per spawn.
- New `logAutoFlipOnce(key, …)` (config.go) prints each (op, provider) auto-flip exactly once per process. Mutex-guarded map keyed by `<op>:<provider>` so a config that flips multiple ops still surfaces every meaningful state change.
- New `SCRIBE_QUIET_CONFIG=1` env var suppresses every auto-flip log call. `runCmdErr` automatically sets it when the spawned binary's basename is `scribe`, so child processes inherit silence without affecting unrelated tools (`qmd`, `git`).
- Net effect on scriptorium's `scribe sync` output: the 5 auto-flip lines that previously printed 25-30 times per run now print exactly once at startup. Subprocess output (lint warnings, sections-build stats) is unaffected.

### Tests
- 5 new tests in `ollama_followup_test.go`: `extract` joins the inheritance + auto-flip + num_ctx-fallback test matrix that already covered dream/assess/deep/session-mine/relations; `TestLogAutoFlipOnce_DedupesPerKey` locks the dedup contract.

## [0.2.15] — 2026-05-14

Codex CLI project discovery. `scribe sync --discover` now walks `~/.codex/sessions/` alongside `~/.claude/projects/`, picking up projects you've only ever touched from Codex. Discovery only — Codex session *mining* is a separate, larger track (deferred behind the 100%-Ollama session-mine envelope).

### Codex sessions are first-class for discovery
- New `codex_sessions_dir: ~/.codex/sessions` config key (default points at the standard Codex CLI rollout root). The scribe.yaml template, `init` summary, and `applyDefaults` home-expansion all pick it up.
- New `cmd/scribe/codex.go`: `readCodexSessionMeta` parses just the first JSONL line of a rollout (the `session_meta` event) to extract the verbatim `cwd` — no `decodeClaudePath`-style ambiguous-dash rebuild needed. 1 MB scanner buffer ceiling defends against future growth of `base_instructions.text`.
- `walkCodexSessions` enumerates rollouts in descending YYYY/MM/DD partition order and yields each unique `cwd` once. Most-recent rollout wins on cwd disagreements (mid-project renames).
- `SyncCmd.discoverCodex` mirrors the existing Claude branch in `discover` — same `manifest.isIgnored`, `hasSignificantContent`, `manifest.resolveDomain`, and `ensureRepoYAML` flow. Codex failures log and continue; never block the Claude pass.

### Manifest schema — `discovered_from`
- New `discovered_from` field on `ProjectEntry` (`"claude" | "codex" | "both"`). Back-compat: empty reads as `"claude"` since every pre-existing entry came in through the Claude scanner.
- Idempotent `MergeDiscoveredFrom` promotes the field to `"both"` when a project is seen from a second source, so cross-agent projects stay one manifest entry.

### Doctor — `codex_sessions_dir` row
- New row alongside `claude_projects_dir`. OK when the dir exists and a recent rollout still parses with a non-empty `cwd` (schema-drift sentinel — a future Codex rename of the field shows up as a WARN here instead of silently breaking discovery). WARN on missing dir, zero rollouts, or empty config. Never FAIL — Codex is optional.
- Rollout count is shown in the OK detail (capped at 5000+).

### Tests
- 13 new tests in `codex_test.go`: `readCodexSessionMeta` happy/empty/malformed/wrong-type, fixture-pin against the on-disk shape, `walkCodexSessions` dedup + descending-order race, `discoverCodex` adds-new + Claude→both promotion, `DiscoveredSource` back-compat + `MergeDiscoveredFrom` idempotency, `codexRolloutCount` limit honouring, `codexProbeRollout` recency.
- `testdata/codex/rollout-fixture.jsonl` locks the parser to today's session_meta layout.

### Out of scope
- Codex session *mining* (ccrider-equivalent FTS5 indexer + sync wiring) — deferred behind the 100%-Ollama session-mine envelope so we don't reinvent the schema. Plan in `docs/codex-discovery-plan.md` Phase C3.
- Codex `memories/`, `rules/`, `skills/` cross-agent sharing — different problem.
- Reading Codex's SQLite (`state_5.sqlite`, `logs_1.sqlite`, `session_index.jsonl`). Desktop-private; walking rollouts directly is the robust contract.

## [0.2.14] — 2026-05-14

100% Ollama. Every LLM-driven subcommand — `dream`, `assess`, `deep`, `session-mine`, `relations migrate`, and the four absorb passes that weren't already local — now runs end-to-end against a local Ollama server with zero `claude -p` calls. The Anthropic path stays the default; flipping the whole pipeline to free/offline is a single `llm.provider: ollama` line in `scribe.yaml`.

### `llm:` top-level routing block
- New `llm:` block in `scribe.yaml` sets provider/model/ollama_url/num_ctx defaults that every per-op section inherits when its own provider/model is empty. The pre-existing per-op blocks (`absorb.pass2_provider`, `absorb.facts_provider`, `contextualize.provider`) still win when set.
- Six per-op default-resolvers (`applyDreamDefaults`, `applyAssessDefaults`, `applyDeepIngestDefaults`, `applySessionMineDefaults`, `applyRelationsDefaults`, `applyAbsorbDefaultsWithLLM`) inherit from `LLMConfig` in a consistent order: per-op value → `llm.*` → built-in default.
- Auto-flip: a non-anthropic top-level provider forces the right *mode* on every op that has one. `dream.mode → orchestrator`, `assess.mode → envelope`, `deep_ingest.mode → envelope`, `session_mine.mode → envelope`, `absorb.pass2_mode → json`. The legacy `claude -p` paths can't drive Ollama; the auto-flip prevents silent no-ops and logs the override.
- Claude alias under `provider: ollama` (e.g. forgetting to update `model: sonnet`) gets coerced to `gemma3:4b` with a log line via `coerceProviderModel`, so a half-finished migration never 404s the local server.

### Phase 4C/4D/4E orchestrators
- `dream` orchestrator (Phase 4D): Go walks `dreams/`, builds the orient packet (recent log + inventory + stale list + contradictions), inlines it into a single bounded prompt, parses one `EnvelopeV2` JSON document back. The legacy hour-long monolithic `claude -p` path remains available via `dream.mode: monolithic` for users who want it.
- `assess` orchestrator (Phase 4E): Go walks the source tree (200 entry cap), inlines top-level docs (12K char cap) + recent git log, asks the model for one envelope. The new `errAssessWalkDone` sentinel replaces `filepath.SkipDir` from a file callback so partial walks return what they gathered instead of empty.
- `deep` orchestrator (Phase 4E): per-directory envelope subtask. Each directory's .md files are concatenated (24K char cap, head/tail trim) and the model emits one envelope per directory. `runDeepExtractEnvelope` accumulates `envelope_actions_applied` / `envelope_actions_errored` into `runStats` for the per-run JSONL row.
- `session-mine` envelope path (Phase 4C): the ccrider FTS5 path now reads transcripts in Go (no MCP), inlines them into a bounded prompt, parses one envelope. Two-prompt-per-task wrapper picks `session-mine-anthropic.md` vs `session-mine-ollama.md` based on resolved provider. Once-only fallback warning logs which prompt was missing so users notice mis-named variants.

### `WikiActionEnvelope` V2 — `MetaAction` (Phase 4C)
- New `MetaAction` ops cover the side-channel writes that don't fit inside the wiki-dirs sandbox: `log_append` (top-level `log.md`), `sessions_log_append` (`sessions/<YYYY>/<MM>/<DD>.md`), `rolling_memory_append` (`<domain>/<stem>.md` under a closed-stem allowlist).
- `meta.rolling_targets` in `scribe.yaml` lets each KB pin its own stems. Empty defaults to `[learnings, decisions-log]` (the pre-4C set). Path-traversal validation drops anything containing slashes or `..` with a log line.
- `parseEnvelopeV2` is the new entry point — accepts both V1 and V2 envelopes, logs a hint when a V1 envelope carries `meta` (forgot to set `version: 2`), warns on unknown future versions.

### `num_ctx` plumbing
- Every envelope op tags its `context.Context` with `withOllamaNumCtx(ctx, …)` before calling the LLM provider. Ollama reads the value from the request body; Anthropic ignores it.
- Per-op `num_ctx` defaults: dream 16384, assess 32768, deep 16384, session-mine 16384, absorb.pass2 16384, absorb.single_pass 16384. Each falls through `LLMConfig.NumCtx` → built-in floor when unset.
- Absorb pass-2 + single-pass got new `pass2_num_ctx` / `single_pass_num_ctx` fields. The pre-4C pass-2 path loaded Ollama with the default 8192 even on a 27B model, silently truncating the tail of dense articles.

### HTTP client timeout
- Removed the 10-minute `http.Client.Timeout` cap from the Ollama provider. Every caller already wraps the request in a `context.WithTimeout` carrying the per-op `TimeoutMin` (dream 20m, session-mine 8m, deep 10m, assess 10m, absorb.pass2 25m). With `Stream: false` on `/api/generate`, the client cap had to cover full generation — a 12B model cold-loading + a sizable orient packet routinely blew past 10 min and surfaced as the misleading "Client.Timeout exceeded while awaiting headers". Context timeout is now the single source of truth; users tune via `TimeoutMin` per op.

### Per-task prompt variants
- Each task that needs different framing on local vs Anthropic ships two prompts: `<task>-anthropic.md` + `<task>-ollama.md`. `promptForProvider(task, provider)` picks the right one; a missing ollama variant logs a one-time fallback warning (mutex-guarded) and uses the anthropic prompt. New prompt pairs: `absorb`, `absorb-pass1`, `absorb-pass1-chapter`, `assess`, `deep-extract`, `dream`, `session-extract`, `session-mine`.

### Observability
- Every orchestrator populates `runStats` (mode, project, envelope_actions_applied, envelope_actions_errored) which `writeRunRecord` flushes into `output/runs/<YYYY-MM-DD>.jsonl`. `scribe doctor --section freshness` reads those rows.
- `dream` log line now shows the resolved provider/model/mode (`model: ollama/gemma3:12b, mode: orchestrator`) instead of always printing the CLI flag default ("sonnet"), which was misleading on orchestrator-mode runs.

### Doctor — `localmode` resolves inheritance
- `scribe doctor --section localmode` now reads the *effective* `absorb.pass2` provider/model after `LLMConfig` inheritance, not the raw `absorb.pass2_provider` field. A KB that pinned `llm.provider: ollama` and left `absorb.pass2_provider:` empty used to look misconfigured to doctor; it now reports the correctly inherited value and warns only when the resolved provider isn't ollama-on-an-actually-pulled-model.
- New check: `llm_model_pulled` — warns when `llm.model` is set but not pulled locally. Fix line: `ollama pull <model>`.

### Tests
- 51 new tests in `ollama_followup_test.go` covering the inheritance chain (`LLMConfig.Model` reaches dream/assess/deep/session-mine/relations), per-op model wins, `Pass2NumCtx`/`SinglePassNumCtx` fallback chain, prompt-pair resolution, envelope V1↔V2 compatibility, MetaAction config-driven allowlist, transcript role mapping for `tool`/`tool_use`/`tool_result`, and `coerceProviderModel` alias swaps.
- `wiki_actions_meta_test.go` covers the three MetaAction ops + the rolling-targets allowlist boundary.

### Verified end-to-end against scriptorium
- 3445-article KB, dream cycle completed in ~70 seconds on gemma3:12b at `num_ctx=16384`. 3 envelope actions applied, dream committed + pushed cleanly. Same KB, `absorb.pass2` continues to run gemma3:27b at the bumped context window; `ollama ps` now correctly shows `CONTEXT 16384` instead of the silently-truncating 8192.

## [0.2.13] — 2026-05-14

### Fix — `scribe init -p` no longer foot-guns global state on temp paths
- `scribe init -p /tmp/...` (and any path under `/tmp`, `/private/tmp`, `/var/folders`, or `$TMPDIR`) used to silently retarget `~/.claude/CLAUDE.md`'s scribe-managed block and rewrite `~/.config/scribe/config.yaml`'s `kb_dir` when invoked with `--yes`. That's wrong for what is almost always a smoke test, and on 2026-05-13 it triggered a cascade: a stray `scribe init -p /tmp/freshkb --yes` repointed the user config; `scribe watch` noticed the kb_dir change and ran a 76-minute `scribe sync --max 2` against the throwaway KB overnight, billing anthropic tokens against a directory that had nothing to absorb.
- New `isThrowawayPath` check refuses to retarget global state when the bootstrap target is under one of those temp prefixes. The KB scaffold (`scribe.yaml`, `wiki/`, `.gitignore`, etc.) is still written; only the two destructive global writes are skipped.
- New `--bind` flag is the explicit opt-in for the rare case where a temp-pathed KB really is meant to be primary. Without `--bind`, throwaway paths print a clear `Re-run with --bind if you really want this to be your primary KB.` notice and stop.
- New `--no-claude-md` flag suppresses the `~/.claude/CLAUDE.md` block refresh regardless of mode (works in both bootstrap and status paths). Useful when you want to scaffold a real KB but defer the global-context wiring.
- Normal (non-temp) paths still bind globals as before when `--yes`/`--force`/`--bind` is set. No behavior change for `scribe init -p /Users/me/Projects/my-kb --yes`.

## [0.2.12] — 2026-05-14

Local-mode production readiness. The Phase 4B + followup work shipped in 0.2.11 made the absorb pipeline runnable end-to-end against local Ollama models; this release closes the operational gaps so the heavy crons (`com.scribe.sync-projects`, `com.scribe.sync-sessions`) can resume running safely against the new stack.

### Doctor — `localmode` section
- New `scribe doctor --section localmode` validates the absorb pipeline's local-provider knobs against the runtime environment so misconfigurations surface *before* a 20-min sync wastes wallclock.
- Four checks: ollama daemon reachable at `absorb.contextualize.ollama_url`; `absorb.pass2_model` actually pulled locally (parses `/api/tags`); `absorb.atomic_facts` is on when `pass2_provider=ollama` (model fabricates `[cN-fM]` citations without ground-truth fact IDs to cite); `sync.daily_anthropic_output_token_ceiling` is configured (recommended ≥2_000_000 after the 2026-05-11 runaway).
- A single 2s `/api/tags` probe is shared across the checks that need the model list. `SCRIBE_DOCTOR_SKIP_OLLAMA=1` skips the network call for offline CI.
- Doctor enumerates the section in `--section` help and runs by default.

### Config — `SCRIBE_PASS2_{MODE,PROVIDER,MODEL}` env overrides
- Three new env vars let one-shot scripts flip pass-2 routing without mutating `scribe.yaml`. Empty values are no-ops. The existing auto-flip-to-json-when-provider-is-not-anthropic logic still wins, so a misconfigured `SCRIBE_PASS2_MODE=tools` combined with `SCRIBE_PASS2_PROVIDER=ollama` still engages json mode with a log line.
- Use case: `scripts/absorb-compare.sh` now switches modes per run via env var instead of `sed`-editing the yaml + a `scribe.yaml.bak` restore-on-trap. One source of truth, no half-rolled-back state on crash.

### scribe.yaml scaffold — surface every local-mode knob
- `scribe init` template (`templates/scribe.yaml`) and `absorbDefaultYAMLBlock()` now emit commented hints for every knob that landed in 0.2.11: `pass2_parallel`, `pass2_mode`, `pass2_provider`, `atomic_facts`, `facts_model`, `facts_timeout_min`, `facts_provider`, and the new `sync.daily_anthropic_output_token_ceiling`. Users editing scribe.yaml by hand can now discover the full local-mode surface without reading source.
- `pass1_timeout_min` template value bumped 3 → 5 to match the in-code default (the bump landed in 0.2.11's `absorbDefaults()` after dense long-form articles SIGKILLed on haiku at 3 min).

### Lint
- `// #nosec G101` on `budgetBypassEnv = "SCRIBE_BYPASS_BUDGET"` — gosec G101 flagged the env-var-name literal as a "potential hardcoded credential" because the string contains `BUDGET`. It is not a credential; the comment documents the rationale and keeps `make ci` green.

### Verified empirically against scriptorium
- Fact-ID stripper: 0 fabricated `[cNN-fM]` brackets survived a real `gemma3:27b` + `atomic_facts` absorb run (10 entities, 63 real facts, 42 distinct cited IDs). The defense-in-depth path fired once mid-run on entity "AuthoredUp" and stripped 2 brackets cleanly.
- Budget ceiling: with `daily_anthropic_output_token_ceiling: 1000` and today's anthropic output already at 19,499 tokens, sync aborted on the first claude-extraction call with `daily anthropic output-token ceiling reached: used 19499 / limit 1000` and exited 0 (cron-safe). `SCRIBE_BYPASS_BUDGET=1` bypasses cleanly. Production value set to 2_000_000 in scriptorium before re-enabling heavy crons.

## [0.2.11] — 2026-05-11

### Lint — relax per-type relation allowlist
- `specializes` and `instance_of` are now permitted on `decision`, `solution`, `research`, `tool`, `project`, `idea` (previously restricted, in some cases empty). Both kinds are universally meaningful: a research paper can specialize another research paper; a tool can be an instance of a pattern; a decision can specialize a broader decision.
- Motivation: the Phase 6A v2 LLM relation classifier produced semantically valid `specializes`/`instance_of` edges across these types, which the old per-type schema then flagged as errors. Real-world classifications matched the relaxed schema.
- `pattern` and `person` allowlists unchanged.
- No data migration required — existing typed edges in scriptorium frontmatter immediately validate clean.

## [0.2.10] — 2026-05-07

### Phase 6A v2 — LLM relation classifier
- New `scribe relations migrate` walks every wiki article with a non-empty `related:` list, batches the wikilinks per source, and asks the LLM to classify each into the closed set of typed kinds (`supersedes`, `applies_to`, etc.). High-confidence classifications move from `related:` to the typed field; everything else stays in `related:` as before.
- Closed-set guarantees: post-parse validation rejects any kind not allowed for the source's `type:` (e.g. `supersedes` on a research article never writes). `--min-confidence` (default `medium`) skips low-confidence verdicts. `--no-reverse` opts out of auto-injecting the inverse edge on the target.
- `--dry-run` previews without writing. `--assisted` prompts for `[Y/n]` per edge. `--limit N` caps articles per run for cost control. `--model` defaults to `haiku` (cheapest path that still produces well-formed JSON in our tests).
- Per-article opt-out: `relations_locked: true` in frontmatter skips the article entirely. Hand-curated KBs can pin specific articles before running.
- Audit trail: every change writes `wiki/_relations_migration_<ts>.jsonl` (committed). `scribe relations migrate-revert <log>` replays the file in reverse to undo a run — including the auto-reverse edges. Sidecar cache lives at `wiki/_relations_classifier/<source>.json` (gitignored) so re-runs short-circuit already-classified edges.
- Reasoning rationale stored per-edge: model, confidence, and a one-line "why" survive in both the migration log and the classifier sidecar.
- 11 unit tests covering candidate collection, dry-run no-op, threshold enforcement, kind rejection on type mismatch, null-kind preservation, log round-trip, and full revert.

## [0.2.9] — 2026-05-07

### Phase 7B — Declarative views (v1)
- New `wiki/_views/<name>.scribe-view.yaml` files declare reusable KB slices: filter expression + sort spec + column projection. `scribe view <name>` evaluates the file and prints the result.
- Schema (subset of Obsidian Bases semantics, scribe-flavored): `filters` (and/or/not tree with leaf clauses `{field, op, value}`), `sort` (per-field asc/desc), `view.columns` (positional), `view.limit`. Closed-set ops: `eq`, `ne`, `lt`, `le`, `gt`, `ge`, `in`, `has`, `contains`, `exists`, `missing`. Mixed container/leaf shapes and unknown ops fail at parse time.
- `scribe view --list` enumerates registered views with their `description:`. `scribe view <name> --show` dumps the parsed schema (no evaluation). `scribe view <name> --json | --csv` switches output format from the default Markdown table.
- Frontmatter-only filters by design — no body content scan, no joins, no aggregates. Adding ops is a one-line switch arm; new shapes belong in v2.
- Three reference views shipped in `scriptorium/wiki/_views/`: `active-decisions-enaia`, `stale-research`, `orphan-patterns`.
- `--no-extract` shortcut not needed — sync's `--max=0` already does it.

### Sync — `--max-absorb` flag
- `scribe sync --max-absorb N` overrides `absorb.max_per_run` from scribe.yaml for a single run. Useful for one-shot backlog drains; default 0 keeps the config-driven behavior. `--dry-run --estimate` honors the override too.

## [0.2.8] — 2026-05-07

### Phase 6C — Staleness ledger (v1: date + source signals)
- New `wiki/_staleness.jsonl` ledger captures one entry per article that fires at least one signal. Two signals in v1: `date` (article's `updated:` is older than its type's half-life) and `source` (opt-in HEAD probe of `source_url:` returned 4xx/5xx or a network error).
- Type half-lives (defaults, scribe.yaml override deferred): decision 180d, pattern 365d, solution 365d, research 90d, tool 365d, idea 90d, project 60d, anything else 365d. Articles with `status: superseded` (research or decision) are never date-stale.
- `scribe stale build [--check-urls] [--max-urls N]` rebuilds the ledger. URL probes are off by default (network), capped at 100/run, parallel-bounded to 8. Idempotent — preserves `first_observed_at`. Removes the file when no entries remain.
- `scribe stale list [--signal date|source] [--type ...]` prints triaged candidates. `scribe stale show <id-or-path>` prints the JSON entry.
- `scribe doctor --section stale` summarises one warn line per active signal kind.
- Ledger is a derived artifact — gitignore template + scriptorium .gitignore already cover it under `output/` patterns; explicit `wiki/_staleness.jsonl` ignore added to template.
- Reference staleness (citing `[[X]]` where X has been superseded) ships in v2 once Phase 6A v2 LLM migrator populates typed `supersedes:` chains across the corpus.
- **Known limitation**: scribe's own `lint --fix` and `tier write` bump `updated:` on every touch, so a freshly-backfilled KB will show 0 date-stale articles even when content is genuinely old. v2 will baseline against git-derived "last content change" instead. The signal becomes useful again as soon as the KB stops being mass-rewritten.

### Doctor — `vault` section
- New `scribe doctor --section vault` flags stray vault-tool scaffolding directories (`logseq/`, `pages/`) in a non-Logseq KB. Surfaces file count + directory size with a one-line `rm -rf … && echo … >> .gitignore` remediation.
- Catches the case where Logseq ran once and left a thousand-file `bak/` autosave tree behind, which silently bloats the Obsidian graph and pads commit diffs.

## [0.2.7] — 2026-05-07

### Phase 6B — Contradiction ledger (v1: derived from typed edges)
- New `wiki/_contradictions.jsonl` ledger built from typed `contradicts:` edges. Each entry pairs two articles canonically (sorted), assigns a stable FNV-1a pair ID, and tracks `first_observed_at` / `last_seen_at` / `resolved_at` / `resolution_note`. Symmetric A↔B edges collapse to one entry; one-directional edges still produce one entry with a single source.
- `scribe contradictions build` rebuilds the ledger from disk. Idempotent — preserves `first_observed_at` across rebuilds, drops entries whose underlying edges are gone (deletes the file when empty). Wired into `scribe sync` next to `sections build`.
- `scribe contradictions list` shows pair / resolved-state / first-observed / sources. `scribe contradictions show <id>` prints one entry. `scribe contradictions resolve <id> <note>` marks an entry resolved while keeping it on file as a paper trail.
- `scribe doctor --section contradictions` warns once per unresolved pair. The intent is gentle nagging, not blocking commits.
- Ledger is a derived artifact — added to gitignore template + scriptorium .gitignore.

LLM pass-2 contradiction discovery (auto-detected, not just declared) ships in 6B v2.

### Phase 6A — Typed relations (v1: schema + manual surface)
- Frontmatter gains 10 typed-edge keys: `supersedes, superseded_by, contradicts, applies_to, derived_from, instance_of, specializes, extends, cited_by, informs`. Each carries `[[Wikilink]]` payloads, same shape as `related:`. Untyped `related:` stays as the easy-out for genuinely loose connections.
- Closed set per article type validated by `scribe lint`: decision (supersedes/superseded_by/contradicts), solution (applies_to/derived_from), pattern (instance_of/specializes/applies_to), research (extends/cited_by/informs), tool (derived_from), idea (instance_of).
- `scribe relations get|set|rm <article>` — manual editing surface with idempotent set, list-shape preservation, and per-type kind validation.
- `scribe relations graph <article>` — prints typed neighborhood (outbound + inbound) for orientation before touching a heavily-referenced article.
- `scribe relations check [--fix]` — bidirectional integrity audit. Verifies that every supersedes has a superseded_by, every instance_of has a specializes, etc. `--fix` auto-injects the missing reverse on the target's frontmatter.
- New `relations_locked: true` frontmatter key reserved for the LLM migration step (Phase 6A v2): pre-commits which articles the migrator must skip.
- `resolveArticleArg` now also tries `wiki/<arg>` so commands work whether the user passes `decisions/foo.md` or `wiki/decisions/foo.md` (KBs sometimes carry both).

LLM-driven migration (`scribe relations migrate` and `--assisted` mode) ships in 6A v2.

## [0.2.6] — 2026-05-07

### Phase 7A — Skill bundle
- Embedded `scribe-kb` agent-skill bundle (7 files, ~30 KB): top-level `SKILL.md` + 6 reference docs (`FRONTMATTER`, `WIKILINKS`, `STRUCTURE`, `DROP_FILES`, `QUERY`, `COMPAT`). Follows the [agentskills.io specification](https://agentskills.io/specification) so any Claude Code / Codex CLI / OpenCode session can adopt it without per-vendor adaptation.
- `scribe skill install [--target <dir>] [--check] [--force]` writes the embedded tree to `<KB-root>/.claude/skills/scribe-kb/` by default. Idempotent (SHA-256 short-circuit on unchanged files). Hand edits flagged with `<!-- scribe-skill: hand-edited, do not overwrite -->` are preserved unless `--force`.
- `scribe skill install --check` reports drift between the embedded version and what's on disk. Non-zero exit on drift, suitable for pre-commit / CI.
- `scribe skill list` prints the bundle contents (path + size).
- Source of truth: `cmd/scribe/skills/scribe-kb/`. Update content there; embed picks it up on `make build`.

## [0.2.5] — 2026-05-07

### Phase 5A — Section sidecar
- New `wiki/_sections/<dir>/<slug>.json` parallel tree captures every wiki article's H1/H2/H3 structure (id, title, level, line range, byte range, token estimate). Anchor IDs follow Obsidian/Logseq `^slug` convention so wikilinks like `[[Article#^methods]]` work in either vault tool.
- `scribe sections build` recomputes every sidecar (regex pass, no LLM, ~1s for 1500 articles). Wired into `scribe sync` next to `backlinks`/`index`.
- `scribe sections list <article>` prints the section index. `scribe sections get <article> <id>` prints one section's body. Both accept either a file path or a frontmatter title.
- Sidecars are derived artifacts — added to gitignore template + scriptorium .gitignore.

### Phase 5B — Tiered index hint
- New `index_tier:` frontmatter field with closed set `stub | brief | standard | deep | reference`. Computed from body word count + section count + (for raw articles) `fetched_via`. `index_tier_override:` lets a human pin a value that survives recomputes.
- `scribe tier list [--tier X] [--missing]` shows tier per article with counts. `scribe tier compute <article>` prints the rationale (words, sections, computed value). `scribe tier set <article> <tier>` writes the override. `scribe tier write --missing-only|--all [-n]` backfills the computed tier into frontmatter.
- Lint warns (not errors) on missing tier so the field rolls out without a flag-day migration.
- `validate.go` rejects out-of-set values for `index_tier` and `index_tier_override`.

### Phase 7C — Defuddle fetcher tier
- New tier between trafilatura and jina in the cascade: `arxiv → fxtwitter → trafilatura → defuddle → jina`. Picks up JS-heavy modern sites where trafilatura returns empty. Optional dependency — silently skipped when `defuddle` isn't on PATH.
- `--fetcher defuddle` is now a valid forced choice.

## [0.2.4] — 2026-05-07

### Capture
- Cross-device iMessage now captured. The self-chat query dropped `is_from_me = 1` and added DISTINCT. A user signed into iPhone (handle = phone) and Mac (handle = Apple-ID email) sends from one device to the other; the Mac's chat.db records `is_from_me = 0` even though it's the user's own message → previously the link was silently dropped on the receiving device.

### Refetch
- `rewriteRawArticleBody` now updates `title:` when the existing value is the URL-derived slug stub-capture stamps in. Slug = no whitespace inside the quotes; any space marks a human-edited title and is preserved. Past behavior left the slug forever even after a successful trafilatura/jina fetch returned a real `<title>`.

## [0.2.3] — 2026-05-07

### Lint
- `idea` added to `validTypes`. `ideas/` is in `wikiDirs` but the type was rejected, so any idea-typed article failed lint by construction.
- `superseded` added to research's allowed status set, mirroring the same value already accepted for decision. A research note replaced by a follow-on plan has the same lifecycle shape as a superseded decision.

## [0.2.2] — 2026-05-07

### Dependencies
- `github.com/mattn/go-sqlite3` 1.14.42 → 1.14.44
- `github.com/fsnotify/fsnotify` 1.9.0 → 1.10.1
- `golang.org/x/net` 0.47.0 → 0.53.0 (indirect)
- `golang.org/x/sys` 0.38.0 → 0.43.0 (indirect)

## [0.2.1] — 2026-05-07

### Capture
- `capture.self_chat_handles` (list) replaces `self_chat_handle` (singular). iMessage creates a distinct chat per address you message yourself with — accounts using both phone + Apple-ID email lost half their links to the unconfigured chat. Legacy singular still honored; `SCRIBE_SELF_CHAT_ID` env override now accepts comma-separated values.
- macOS `handle` table fanout fix: each (id, service) pair gets its own ROWID. Capture now collects every ROWID per id and queries with `IN (?,?,...)` so messages joined via the iMessage-vs-SMS ROWID stop disappearing.

### Fetch
- arxiv-aware tier ahead of trafilatura/jina. Routes any `arxiv.org/{abs,pdf,html}/<id>` URL to the richest available source — `/html/<id>v1` first (full paper, ~1s), `/pdf/<id>` + marker fallback (universal, ~10–30s), jina last-resort. Frontmatter enriched with title/authors/published/categories from `export.arxiv.org/api/query`. Honors HTTP 429 Retry-After with one polite retry.

### Absorb
- Chapter-aware path now accepts the `headings` strategy, not just `toc`. Markdown articles with H1-H6 structure get chapter-paralleled pass-1 instead of falling through to a single 17K+ shot at haiku. Same `chapter_threshold: 3` gate applies.
- Rate-limit matcher scoped to stderr only. Scanning combined stdout+stderr produced massive false positives whenever the model's response or article content discussed rate-limiting as a topic (~10% of real-world articles). Genuine API rate-limit *responses* still surface structurally via the JSON envelope.
- `pass1_timeout_min` default bumped 3 → 5 minutes for the dense long-tail.
- 1.5s polite pacing between successful contextualize calls — bursty Haiku quotas were stranding the rest of the queue mid-run.

### Lint
- `Frontmatter.Stack` is now `any` so list-valued `stack: [Go, SQLite, ...]` frontmatter parses cleanly. Lint also surfaces the actual yaml.v3 error instead of the catch-all "missing or invalid YAML frontmatter".

### Observability
- New `output/errors/<date>.jsonl` ledger captures full stderr/stdout tails (~50 lines each) when `claude -p` fails on non-rate-limit paths. Terminal output stays terse; debugging gets the context.

## [0.2.0] — 2026-04-28

### Ingest pipeline
- Watched inbox + Go-native DOCX/EPUB conversion; `doctor convert` section.
- Phase 2A: lazy `uv` bootstrap, smart routing, image sidecar.
- Phase 2B: OCR confidence gate + inbox idempotency.
- Phase 2C: `TORCH_DEVICE` knob + MPS crash-retry.
- Phase 3A: TOC sidecar + 3-tier chunker (data layer).
- Auto-route PDF/HTML through tier 0 + tier 1 dispatcher.
- Surface marker stats in `scribe ingest` file frontmatter.

### Absorb pipeline
- Phase 3A.5: chapter-aware pass-1 with merge.
- Phase 3B: atomic-fact extraction + pass-1 grounding.
- Phase 3B.5: pass-2 verbatim citation enforcement.
- Phase 3C: content-aware absorb idempotency.
- Phase 4A: facts pass via `llmProviderGenerator` (local-model groundwork).
- Phase 4B groundwork: wiki action envelope.

### Observability
- Phase 3D: cost ledger + `scribe cost` subcommand.
- Phase 3D.5: `claude -p --output-format json` for token accounting.
- Track `contextualize` / `contradictions` calls; tag ops in ledger.
- Distinguish cancel-cascade from real errors.
- Line-scan stdout for JSON envelope (CMUX hooks compatibility).

### Status / KB ops
- KB-wide backlog (projects + sessions + drop files) in `scribe status`.

### Docs
- Paste-and-run install commands for `qmd`, `ccrider`, `claude` in README.
- Local-model support plan with Phase 4A/4B progress.

## [0.1.5] — 2026-04-24

- `goreleaser` brews block generates the published formula correctly.

## [0.1.4] — 2026-04-24

- Pull `ccrider` via brew; updated install hints.

## [0.1.3] — 2026-04-24

- Earlier release-pipeline fixes.

## [0.1.2] — 2026-04-22

- Initial published release iteration.

## [0.1.1] — 2026-04-21

- Early packaging fixes.

## [0.1.0] — 2026-04-21

- First tagged release.
