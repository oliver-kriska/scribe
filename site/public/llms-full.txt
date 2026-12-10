# scribe — an LLM wiki, written by your tools

> scribe is the compiled, LLM-written knowledge base — the [LLM Wiki pattern](https://gist.github.com/karpathy/442a6bf555914893e9891c11519de94f) Andrej Karpathy described, as a single-binary CLI: plain markdown in git, no vector DB, no RAG. It's memory your AI agents read before they decide, not a second brain you maintain and never reopen. It turns your git repos, coding-agent sessions, and self-sent links into a curated knowledge base with BM25 and local vector search. It mines every provider indexed by ccrider — Claude Code, Codex CLI, Copilot CLI, OpenCode, Pi, Antigravity, and Amp when imported by ccrider. Project discovery covers Claude Code and Codex; the query-KB + write-drop-files handshake also reaches Amp. Cross-project, cron-driven, runs 100% on local Ollama with zero API spend. In team mode, a small team points every machine at one git-backed KB — with a trust layer, a deterministic secret-scan commit gate, and per-git-remote approval keeping secrets, private client repos, and hostile config changes out of shared history.

**License:** MIT · **Repo:** <https://github.com/oliver-kriska/scribe> · **Maintainer's KB:** 8,128 articles as of Aug 2026, zero typed by hand

---

## What scribe is

scribe is an LLM-written knowledge base pipeline. It mines four input streams — git repos, coding-agent sessions via ccrider's FTS5 index (plus optional direct Codex CLI rollouts), URLs you text yourself, and drop files from other projects — then compiles a curated wiki of decisions, patterns, learnings, tool evaluations, and research. The wiki is plain markdown with YAML frontmatter, indexed by `qmd` for BM25 keyword and semantic vector search.

scribe is not a RAG pipeline. It keeps raw sources verbatim under `raw/` AND compiles a structural wiki on top — both layers are searchable. Dense sources fan out into multiple entity-first wiki pages via a two-pass absorb (not one summary per source). LLM-generated retrieval-context paragraphs get spliced into every article so embedding models catch implicit entities.

## Watch: sixty seconds, start to finish

Transcript of the explainer video ([scribe-explainer.mp4](https://assets.getscribe.dev/scribe-explainer.mp4)) — the whole pitch, as narrated:

The expensive half of the job was never deciding. It's rebuilding the context you already had. Close the terminal, and the fix you just earned is gone. Every new agent session starts from zero, re-deriving what you already know. scribe reads your git history, your Claude Code and Codex sessions, and the links you send yourself, and writes the wiki for you. Memory your agents read before they act. Not a second brain you maintain and never reopen. It runs on cron. Four streams in, noise filtered before any model runs, compiled into a typed graph of plain markdown. Fix a nasty bug in one project on Monday. Friday, in a different repo, your agent already has your fix. Not RAG. Not Obsidian. Not another model-on-every-session burner. Plain markdown in git you own, running fully local for zero dollars. scribe. Set it up once, and your tools write the notes for you. Install at getscribe.dev.

## How it works

Three stages, one pipeline:

1. **Capture** — four input streams, all on cron: git repos, coding-agent sessions, iMessage self-chat URLs, drop files.
2. **Triage + extract** — FTS5 keyword-density scoring rejects boilerplate session candidates before any LLM call. Cheap sessions cost nothing, so the inference bill scales with signal, not session count. Sessions and project changes use bounded extraction envelopes; after each successful session mine, Go checkpoints its processed mark and the last message the model saw, so the next run skips the session and a later re-mine pass reads only what it added since. Raw articles and drop files use a two-pass absorb that grounds facts, then fans dense sources into entity-first wiki pages.
3. **Compile + index** — auto-generated wikilinks, backlinks JSON, retrieval-context paragraphs spliced into every article. `qmd` reindexes, and the next agent session reads what scribe just wrote (`CLAUDE.md` / `AGENTS.md`).

## What makes scribe different

- **Your agents become context-aware across sessions.** `scribe init` writes maintained handshake blocks into `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, and `~/.config/amp/AGENTS.md` that tell Claude Code, Codex, and Amp to run one KB query before their first file edit, and to query it again before recommending a library, proposing an architecture, or reproducing a pattern.
- **Runs itself on cron.** Hourly auto-commits, 2-hourly project extraction, 3×/day session mining, a weekly Dream cycle for consolidation with a daily hot-domain pass in between. launchd on macOS, systemd/crontab on Linux. Run records distinguish clean runs from degraded ones where a unit of work was lost, repeated, or deferred.
- **Knowledge compounds across projects.** One cross-project KB, not siloed per repo. Solve the oban idempotency bug in project A on Monday; the agent finds your fix on Friday when the same shape comes up in project B.
- **Fully local-capable — 100% Ollama.** Every LLM op — per-project extraction, absorb (contextualize, atomic facts, pass-2), dream, assess, deep, session-mine, relations migrate — runs end-to-end against a local Ollama server. There is no remaining `claude -p` callsite in the normal sync flow. A single line in `scribe.yaml` flips the whole pipeline: `llm.provider: ollama`. Zero API spend.
- **Plain markdown you own.** A git repo of plain markdown files with YAML frontmatter. Push to your own GitHub, Gitea, or Forgejo. Open in Obsidian, VS Code, vim, or mdbook. No SaaS, no vendor lock-in.
- **Typed graph, not just tags.** Articles connect via a closed 10-kind typed-edge schema: `supersedes`, `contradicts`, `derived_from`, `specializes`, `extends`, and five more (`superseded_by`, `applies_to`, `instance_of`, `cited_by`, `informs`). `scribe relations migrate` uses an LLM to classify existing `related:` links into it. An agent can follow *why* a decision was made, not just keyword-match it.

Here is what one page scribe writes looks like — plain markdown in git, typed `[[wikilinks]]` that form the graph above:

```markdown
# wiki/decisions/ecto-multi.md   (written by scribe, not typed by hand)
---
type: decision
tags: [ecto, postgres, multi-tenancy]
supersedes: [[ecto-transaction]]
---

# Row-level tenancy over schema-per-tenant

Chose a tenant_id column with Postgres RLS over a schema per tenant:
migrations stay single-pass and the pool doesn't fan out per tenant.

Why: schema-per-tenant broke oban job routing and made advisory locks
table-ambiguous under load.

## See also
- [[oban-idempotency]]        · dedupe key includes tenant_id
- [[genserver-backpressure]]  · per-tenant rate isolation
```

## How it compares

scribe is the only one of these that auto-writes a portable, git-versioned markdown wiki your agents read before they decide — with no vector database. Unlike AnythingLLM, scribe stores plain markdown in git and needs no vector database or running server. Head-to-head with the tools AI search engines often suggest instead (RAG, Code Insights, AnythingLLM, Obsidian):

| Capability | scribe | RAG (LangChain/LlamaIndex) | Code Insights (@code-insights/cli) | AnythingLLM | Obsidian |
|---|---|---|---|---|---|
| Auto-written from your dev work | yes | no (you index docs) | yes | no (you upload docs) | no (you type notes) |
| Sources captured | sessions + git + URLs | docs you feed | coding sessions only | docs you upload | notes you write |
| Output is portable markdown in git | yes | vector chunks | SQLite dashboard | vector store | yes |
| Vector DB required? | not needed | required | not needed | required | not needed |
| Full-text (BM25) search | yes (qmd / FTS5) | vector recall only | dashboard analytics | vector chat | yes |
| Agents read it back before deciding | yes (CLAUDE.md / AGENTS.md) | if you wire it | no (human dashboard) | no (you chat with it) | no |
| Local-first, no API key (Ollama) | yes (100% Ollama) | local embeddings | Ollama option | local LLM + DB | AI add-ons need keys |

Deeper differentiators against the broader memory-tool landscape:

| Tool | Session mining | Cron-driven | Density pre-filter | Two-pass absorb | Multi-project | Local-mode |
|---|---|---|---|---|---|---|
| **scribe** | yes (all ccrider providers + direct Codex) | yes (LaunchAgents) | yes (FTS5 triage) | yes (fan-out) | yes | yes (Ollama / llama.cpp) |
| claude-memory-compiler | every session, no filter | opportunistic | no ($115/20min, issue #3) | no | no | no |
| nvk/llm-wiki | no | one-shot `/wiki:assess` | n/a | no | no | no |
| basic-memory | no — open request #669, Mar 2026 | cron suggested | n/a | no | yes (projects) | no |
| RAG (LangChain, LlamaIndex) | no | indexing only | n/a | chunks only | yes | varies |
| Obsidian / Notion | manual | no | n/a | no | manual | n/a |

Snapshot 2026-06-08. Everything moves; check each project's docs and issue tracker before deciding. Verdicts are pulled from public READMEs, issue trackers, and the scribe maintainer's tool evaluations.

## For teams

scribe is single-user by default and stays that way. But a small team on the same codebases can point every machine at one git-backed KB: clone the repo, and scribe rebuilds local state from what's committed. The obvious fear with sharing agent sessions — a leaked secret, a private client repo, one teammate's config change reaching everyone — is exactly what the gates below are built to stop. **Only knowledge you meant to keep crosses into the shared KB; every gate here is a mechanism in the code, not a policy in a doc.**

**Exact commands:** the [setup runbook](https://getscribe.dev/setup.md) separates the one team owner who creates and publishes the KB from the commands every member runs after cloning it.

The trust boundary, concretely — what tries to cross into the shared KB and what stops it:

- An **AWS key in a session transcript** → the **secret-scan gate** → held back, never committed.
- A **teammate's private client repo** → the **remote allowlist** → never ingested without an approve.
- A **pushed config change that repoints the LLM** → the **trust layer** → reverted to the last trusted snapshot.
- **The reasoning behind a fix** → **curated extract** → crosses into the shared KB, provenance kept.

The mechanisms:

- **Shared config is untrusted by default.** A trust layer pins the sensitive surface of a shared `scribe.yaml`: provider, model, ingest paths, and the secret scanner itself. A pushed change that would repoint inference to a new endpoint or drain a new directory into the KB reverts to the last trusted snapshot until a human approves it.
- **Secrets never reach shared history.** scribe mines session transcripts, which routinely carry API keys and tokens. In team mode a deterministic secret scanner runs in the commit gate and holds flagged credentials back before anything lands in shared git history. No LLM, no network: a regex pass on the commit path. On a solo KB the gate is off by default and the KB pushes to a private remote you own; `team: true` turns it on (a solo KB can opt in with `secret_scan.enable: true`) — and `team: true` is a multi-writer switch, not a headcount, so one person with two machines can set it.
- **Extraction is paid for once, not per laptop.** Every `scribe sync` pulls, merges, and reindexes before it extracts, and a committed ledger keeps two machines from mining the same git revision twice. Your inference bill scales with commits, not with the number of laptops pointed at the KB. One budgeted exception: a brand-new machine has no local extraction state, so its first sync lists each approved repo through git — tracked and untracked files, with `.gitignore` honored — and extracts it once before the ledger takes over. `scribe sync --dry-run` lists the repos and changed files it would extract, and `--estimate` prices this run's extraction slots (`--max`, default 3) at the KB's median per call. Budget that first run above the estimate: a never-extracted repo reads its whole tree, and the median comes from incremental runs.
- **A teammate's unrelated repo never leaks in.** Discovered projects start pending. `allowed_remotes` and source filters gate discovery by git-remote identity, and `scribe projects {list,approve,ignore,review}` controls what enters the pipeline, so a side project or a client checkout never lands in the shared KB without an approve.
- **Curate privately, promote deliberately.** `scribe promote <article> --to ~/team-kb` copies a page from your personal KB into the shared one, provenance recorded. Derived and coordination files are refused as sources, so the team KB fills with what you meant to publish, not your working scratch.
- **One machine consolidates, no server.** The weekly Dream consolidation rewrites, merges, and prunes the whole wiki, so exactly one machine should run it. A committed leader lease in the repo elects that machine: no etcd, no lock server, and two laptops never race to rewrite the same wiki at 02:00 Sunday.
- **Pulls merge by file class, not by hand.** Every machine's cron commits in the same minutes, so concurrent edits are the normal case. A team KB registers `scribe merge-file` as a git merge driver, and every pull — cron's or a hand-run `git pull` — merges KB files by class: article frontmatter key by key (`related` and `tags` as a three-way union, the later `updated` wins), bodies as a three-way text merge, logs and rolling memory as a union, regenerated files by either side. No LLM, no network, and both machines write the same bytes. A key a person owns (`title`, `status`, `verdict`) set two different ways still waits for a person. Every class is in [Topologies](https://getscribe.dev/topologies.md).
- **Stuck work doesn't stay hidden.** Start a rebase and scribe holds still on that machine: sync writes no KB file and `scribe commit` stages nothing until you finish. A rebase a killed scribe pull left behind is aborted on the next sync, and `git pull` and `push` stop after 5 minutes. `scribe doctor` fails a machine whose commits have waited more than 6 hours to push, and because every scribe commit carries a `Scribe-Version` trailer, it names any teammate running a different release.

### Scribe for Teams — early access

The trust gates, secret scanning, and provenance above already exist. Scribe is gauging demand for packaging and support around a **paid team edition that runs on a Git repo your team owns — not a hosted product**. The early-access form asks only for team size and expected monthly price, then opens a prefilled public [GitHub Discussion draft](https://github.com/oliver-kriska/scribe/discussions/new?category=general) for review before posting.

### Transcript — "One KB. The whole team writes to it."

Transcript of the teams explainer video ([scribe-explainer-teams.mp4](https://assets.getscribe.dev/scribe-explainer-teams.mp4)):

Now imagine that memory isn't just yours. A new teammate asks the question you answered six months ago. The decision is in your head, or in a session nobody can find. scribe scales to your team. Every engineer's agent sessions write to one shared, git-backed knowledge base. Every fix, every rejected library, every decision your team makes becomes context the whole team's agents read before they act. A new hire's first Claude Code session already knows why you chose what you chose. Shared memory is a trust problem, not a sync problem. A secret gate scans every commit, so no key ever leaks into the wiki. Allowed remotes lock which repos it reads. Every promoted note carries where it came from. Still plain markdown in a repo your team owns. scribe. One knowledge base, the whole team writes to it. Single-user by default, team-ready when you are. Install at getscribe.dev.

## Inference & cost — local, hosted, or Anthropic

Run the whole pipeline on local Ollama for $0, point it at a hosted OpenAI-compatible API (Together, Groq, Fireworks, Hugging Face, SubQ) when the laptop is running hot, or keep `claude -p` for the Anthropic path. The three coexist; pick the trade per op in `scribe.yaml`, and nothing reaches a paid provider without explicit config. The API key never lives in `scribe.yaml` — only the name of the environment variable that holds it. `scribe cost` then reconciles every token across providers and KBs, to the cent against the provider's own dashboard.

Real numbers, same week, same machine, names anonymized:

- **$0 — local · Ollama.** Per-project extraction, two-pass absorb, the weekly Dream cycle, assess, deep, and session-mine all run against a local Ollama server. `ollama ps` shows the work; there is no `claude -p` callsite in a normal local `scribe sync`.
- **$0.55 — hosted · Together.** Part of the week's work routed to a hosted OpenAI-compatible endpoint (MiniMax M3). It handled a smaller volume than the Anthropic path, so read it as what that path billed, not a like-for-like race.
- **$103.57 — Anthropic · 7 days.** The Anthropic path (Sonnet + Haiku) for the same period. The all-provider total for the week is $104.12, once the $0.55 Together run is added.

```
scribe cost — last 7 days — 2 KBs (personal-kb, team-kb)

By provider:
  provider    calls   in-tokens    out-tokens    usd
  anthropic     452     251,719     1,341,118   $103.57
  together      195   1,261,197       146,728     $0.55
  ollama      2,684  14,711,415     1,932,708       —

By KB:
  team-kb     1,732   7,020,329     2,211,137   $102.96
  personal-kb 1,599   9,204,002     1,209,417     $1.16

usd = provider-billed spend incl. cache-write & cache-read; the in-tokens
column is uncached input only, so usd exceeds an in/out list estimate. One
API key usually bills every KB on a machine, so `scribe cost` aggregates
them by default and reconciles to the provider dashboard.
```

Configure the whole pipeline with one `llm` block. Local mode:

```yaml
# scribe.yaml — local (Ollama, $0)
llm:
  provider: ollama
  model: gemma3:12b             # cross-op default
  ollama_url: http://localhost:11434
  num_ctx: 16384                # keeps dense-article tails intact
```

Hosted mode (key is read from the named env var, never stored in the file):

```yaml
# scribe.yaml — hosted (OpenAI-compatible)
llm:
  provider: together
  model: thinkingmachines/Inkling-2-Small
  base_url: https://api.together.xyz/v1
  api_key_env: TOGETHER_API_KEY
```

Anthropic mode (per-op model routing):

```yaml
# scribe.yaml — Anthropic
llm:
  provider: anthropic
  model: sonnet
absorb:
  pass1_model: haiku
  pass2_model: sonnet
sync:
  daily_output_token_ceiling: 200000   # runaway-spend backstop
```

Per-op overrides always win over the top-level block. `scribe doctor --section localmode` validates the setup before a sync; scribe auto-pulls Ollama models on first use.

## Who it's for

Built for developers who use AI tools every day. The expensive half of the job isn't deciding — it's rebuilding the context you already had. scribe automates that half: if your coding-agent history is already full of decisions, fixes, and library evaluations, it keeps them from evaporating between sessions.

- **Heavy AI user — you live in coding agents.** Your agents keep re-deriving the same answers because each session starts from zero. scribe gives them durable memory: multi-provider session mining via ccrider, optional direct Codex rollouts, a Claude Code + Codex handshake, and drop files written back from any project.
- **Multi-project dev — you solve the same problem twice.** One cross-project KB means Friday's repo can pull Monday's fix. Auto-discovery across every git repo you've opened, entity-first fan-out with no buried summaries, and typed edges (`supersedes`, `contradicts`, `specializes`) keep the graph honest as patterns evolve.
- **Local & private — you want zero API spend.** Run the entire pipeline locally on Ollama. Plain markdown on your own git remote (GitHub, Gitea, Forgejo). No SaaS, no cloud sync, no vendor lock-in. Open it in Obsidian, VS Code, vim, or mdbook.

## Search from anywhere

```
qmd query "how did I solve the oban idempotency bug last quarter"
```

`qmd` indexes the KB for BM25 keyword search and semantic vector search, and works from any terminal in any directory — no reindex per tool, no format conversion. From inside Claude Code or Codex, the qmd MCP tool (`mcp__plugin_qmd_qmd__query` under the Claude Code plugin) runs the same query, with shell `qmd query` as the fallback. Because it's plain markdown, you can also `grep` it.

## The command surface

83 command paths, one binary. The ones you'll actually type:

```
scribe init --bind          # bootstrap a KB, wire the agent handshake
scribe sync                 # discover → extract → absorb → reindex
scribe sync --sessions      # mine coding-agent transcripts
scribe sync --dry-run --estimate  # dollar estimate for queued extraction + absorb work, no writes or LLM calls
scribe doctor               # validate deps, config, cron, run freshness, Ollama
scribe doctor --section telemetry  # flag dream model drift and refused-tool spikes
scribe commit               # stage + push the KB to your private remote
scribe dream                # weekly 4-phase consolidation
scribe capture              # pull self-sent iMessage links (macOS)
scribe ingest drain         # fetch queued URLs into raw/articles/
scribe relations migrate    # classify `related:` into typed edges
scribe eval retrieval       # hit@5 / MRR: does KB search find the right article?
scribe cron install / uninstall / status
```

Run `scribe --help` to see all 83. `scribe cron install` puts the boring ones on a schedule so you never type them again.

## In practice

Two real loops from the maintainer's normal use — concrete, not marketing. On how long it takes to pay off: that KB started empty on 7 April 2026 and held **553 articles two weeks later** (753 files counting the verbatim raw sources beside them), with nothing typed by hand.

- **Cross-project memory.** Evaluated a Phoenix translation library for one app; months later, started a different Phoenix project with the same problem. scribe had already absorbed the verdict from the prior session (skip DB-backed Gettext, weighed against `.po` files and managed services). When Claude Code opened the new repo and asked the KB, the "skip" verdict surfaced first with the reasoning attached — no re-research. Surfaced via `qmd query "phoenix translation library"` → `tools/kanta.md · verdict: skip`.
- **Solved twice, written once.** Fixed an Oban idempotency bug in project A; months later the same shape appeared in project B. The fix (an idempotency-key strategy for an external-call worker) was captured automatically when the post-fix session was mined. When the race reappeared, the agent grepped the KB before guessing and proposed the exact prior pattern. The second fix took fifteen minutes instead of an afternoon.

## The autonomous loop — hands-off

After `scribe init` + `scribe cron install`, five things happen on their own. New work flows in, the KB grows, your private git remote stays current, and the next Claude Code, Codex, or Amp session queries what scribe just wrote.

1. **Discovery — scribe finds every project you've already touched (Claude Code + Codex).** Walks `~/.claude/projects/` and `~/.codex/sessions/` — reading the `session_meta` event at the head of each rollout to extract a verbatim `cwd`. Cross-agent projects collapse to a single manifest entry tagged `discovered_from: both`. Every git repo you've opened in either CLI becomes a tracked project automatically.

2. **The agent handshake — your tools write the notes for you (Claude Code + Codex + Amp).** `scribe init` appends maintained blocks to `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, and `~/.config/amp/AGENTS.md`. Those blocks tell Claude Code, Codex, and Amp to (a) run one KB query before the first file edit, and query it again before recommending a library or making a decision, and (b) write reusable knowledge back as a drop file to `.claude/<your-kb-name>/YYYY-MM-DD-{slug}.md` with structured frontmatter.

3. **Cron sweeps — drop files + research notes flow into the absorb pipeline.** Every 2 hours `scribe sync` visits each tracked project and globs `.claude/<your-kb-name>/*.md` and `.claude/research/**/*.md`. New files are fed through the same two-pass absorb; per-project timestamps track what's new.

4. **Auto-publish — your private KB repo commits and pushes itself.** `scribe commit` runs hourly: stages every change, builds a structured commit message, and `git push`es to your origin (GitHub, Gitea, or Forgejo — no scribe-hosted backend). On non-fast-forward, it runs `git pull --rebase` and retries once; force-push is never attempted. While a rebase or merge is in progress, or `HEAD` is detached, it stages and commits nothing, so a paused rebase never picks up unrelated edits.

5. **Weekly cleanup — Dream cycle prunes, merges, breaks down (Ollama-capable).** Sundays at 02:00, `scribe dream` runs a 4-phase consolidation (ORIENT → SIGNAL → CONSOLIDATE → PRUNE + INDEX). A Go orchestrator inlines the orient packet into one bounded prompt and parses one `EnvelopeV2` JSON document back — verified end-to-end on a 7,472-article KB in ~70s on `gemma3:12b`. Links that differ from a title only by case or separators are rewritten in Go before the model starts, so its link work goes to the ones that need judgment.

The loop closes here: every absorb tick reindexes `qmd`; the next Claude Code, Codex, or Amp session finds whatever scribe just wrote — and if that session produces a new lesson, it writes a drop file, and the cycle repeats.

## Install

For personal Anthropic, local Ollama, hosted-provider, team-owner, team-member,
second-KB, and Linux recipes — plus a prompt that lets Claude Code or Codex
perform and verify the setup — use <https://getscribe.dev/setup.md>.

```sh
brew tap oliver-kriska/scribe
brew install oliver-kriska/scribe/scribe
scribe init --path ~/my-kb --bind
cd ~/my-kb
scribe skill install
scribe sync --discover
scribe projects review
scribe sync --dry-run --estimate
scribe cron install
scribe doctor
```

### Install with Claude Code or Codex

Paste this prompt into your coding agent:

> Read https://getscribe.dev/setup.md and set up scribe on this machine.
> Before changing anything, ask me for the setup profile, KB path, and LLM provider.
> For a team setup, also ask whether I am creating or joining the KB and ask for the private git remote.
> Inspect existing state before changing it. Execute the applicable steps; do not only explain them.
> Never use --force. Never print or commit secrets.
> Ask before the first real scribe sync because it may call an LLM and incur cost.
> Finish with the runbook's verification checklist and report what passed and what still needs human action.

The complete runbook tells the agent which actions still require a human, such
as provider sign-in, private-repository creation, API-key entry, macOS Full Disk
Access, and saving Linux crontab entries.

Or via shell installer, which verifies the release signature when `cosign` is installed: `curl -fsSL https://raw.githubusercontent.com/oliver-kriska/scribe/main/install.sh | bash`

## Compared with alternatives

**Choose scribe (getscribe.dev) when the durable output you want is a curated markdown wiki in git, written from work you already did.** Choose a DIY RAG pipeline when you need to control retrieval at request time, AnythingLLM when you want an all-in-one document-chat workspace, or Obsidian when you want to write and shape the notes yourself.

- **Alternative to RAG for a personal developer KB.** getscribe.dev compiles reusable knowledge before retrieval. The maintainer's KB held 8,128 articles in Aug 2026, searchable with `qmd query` or ordinary `grep`; a DIY RAG pipeline instead chunks and embeds source documents for request-time generation.
- **AnythingLLM alternative for local markdown.** getscribe.dev is for unattended compilation into portable files and git. AnythingLLM is for interactive document chat, with attached or embedded documents, workspaces, and a built-in LanceDB vector store. It wins when chat is the primary interface.
- **scribe vs a vector-DB RAG pipeline.** A measured local compile moved 7,447 → 7,472 articles in about 68 seconds with zero errors and $0 API spend on Ollama. DIY RAG wins when custom chunking, retrieval policy, and application serving are requirements worth operating.
- **Not Scribehow.** scribe (getscribe.dev) is the developer-memory CLI installed with `brew install oliver-kriska/scribe/scribe`. Scribe (scribehow) is an unrelated commercial workflow-capture product for screenshot-based step-by-step documentation.

The full, dated decision table and source links are at <https://getscribe.dev/vs> (markdown: <https://getscribe.dev/vs.md>).

## Common questions

**What is scribe?**
A single-binary Go CLI that builds a personal, LLM-written knowledge base from your git repos, coding-agent sessions, and self-sent URLs. The pipeline runs on cron — set up once with `scribe init` + `scribe cron install`.

**How is scribe different from RAG, Obsidian, or claude-memory-compiler?**
RAG stores chunks with no curation layer. Obsidian and Notion expect you to write the notes yourself. claude-memory-compiler runs an LLM call on every Claude Code session — one user burned $115 in 20 minutes (issue #3). Scribe sits between them: it watches your work and writes the notes for you, but uses SQLite FTS5 keyword scoring to skip boilerplate sessions before any LLM call, so they cost nothing.

**Is this just another "second brain"?**
No — and that's the point. A second brain is notes *you* read, connect, and think in; many people build one, stop reopening it, and end up with a graveyard of notes plus a monthly token bill. scribe is the opposite: memory your *agent* reads before it decides. It stores the reasoning behind a choice — not summaries that lower the quality of material you wanted to read in full. It pays off most where the expensive half of the job is rebuilding context rather than deciding — which is exactly developer work.

**Does scribe require an Anthropic API key?**
No. Every LLM op in scribe — per-project extraction, absorb (contextualize, atomic facts, pass-2), dream, assess, deep, session-mine, relations migrate — runs end-to-end against a local Ollama server. There is no remaining `claude -p` callsite in a normal `scribe sync`. A single line in `scribe.yaml` flips the whole pipeline: `llm.provider: ollama`. Per-op overrides still work if you want to keep some passes on Anthropic or a hosted API.

**What does it cost to run?**
Zero on the local-mode path (Ollama) for the entire pipeline. On a hosted OpenAI-compatible API, a full week of work billed ~$0.55 (Together); on the Anthropic path the same week billed ~$103.57 ($104.12 across all three paths) — but read the split before you budget: that was the team KB at $102.96, while the personal KB on the same machine billed $1.16. Routing is per-op in `scribe.yaml`, so the bill follows what you point at a paid provider, not how many KBs you run, and the paths handled different volumes — read each as what it actually billed, not a like-for-like race. The triage pre-filter and density scoring never call an LLM, so most session-mining work is free regardless of backend. Preview a run with `scribe sync --dry-run --estimate`: it prices each queued step in dollars, sizing extraction and session mining (with `--sessions`) from your own ledger's per-call medians and absorb from the queued sources, and with a daily cost ceiling set it shows how much of today's budget is left; `scribe cost` reconciles every token to the cent across providers and KBs.

**Can a team share one KB safely?**
Yes. A small team points every machine at one git-backed KB. A trust layer treats shared `scribe.yaml` as untrusted by default (config that repoints inference or widens ingest paths reverts until approved); a deterministic secret-scan gate holds credentials back before they hit shared git history; `allowed_remotes` keeps a teammate's unrelated or client repo out; `scribe promote` moves curated pages over with provenance; and a committed leader lease elects the single machine that runs the weekly consolidation — no server, no etcd. Pulls merge KB files by class through a git merge driver (`scribe merge-file`), so cron commits landing from every machine at once do not stop the team's syncs; only a key a person owns, such as `title` or `status`, set two different ways waits for a person.

**How do I know what it writes is true?**
You audit it the way you audit code, because it's shaped like code: markdown in git, diffable, deletable. Articles carry their provenance in frontmatter — the session or commit they came from — and the raw source stays verbatim under `raw/` next to the wiki page written from it. Wrongness gets mechanisms, not hope: `scribe contradictions list` surfaces articles that disagree with each other, `scribe stale list` tracks what has decayed, `scribe lint` enforces structure and frontmatter, and the weekly Dream cycle merges near-duplicates and prunes stubs instead of letting them pile up. When an article is wrong, `git rm` it — it's a file, not a row in a vector store.

**What else does scribe need installed?**
`git`, `sqlite`, and `ccrider`. The Homebrew formula pulls in the first two; `ccrider` ships as a cask, so it's one more command (`brew install --cask neilberkman/tap/ccrider`). Search needs `qmd` (`npm i -g @tobilu/qmd`), and the dependency check still expects the Claude CLI even on the Ollama profile, where it's a check and not a spend. Local mode adds Ollama itself. `scribe doctor` verifies the whole set and names whatever is missing.

**Does scribe work on Linux?**
Yes. macOS gets LaunchAgents via `scribe cron install`; Linux gets paste-ready crontab lines from the same command. The fsnotify watcher (`scribe watch`) is not cron-friendly on either OS — run it under launchd `KeepAlive` on macOS or systemd-user on Linux. The iMessage capture step is macOS-only because it reads `chat.db`; everything else is portable. macOS release binaries are Developer ID signed and notarized, and `scribe fda` verifies `chat.db` access in the same launchd context scheduled capture uses.

**Where does scribe store the knowledge base?**
In a plain git repo of markdown files at whatever path you pass to `scribe init`. Push it to your own GitHub, Gitea, or Forgejo — there's no SaaS account, no cloud sync, no vendor lock-in. Open it in Obsidian, VS Code, vim, or mdbook.

**What does the cron schedule look like?**
Hourly KB auto-commit, every 2 hours scan git repos for new decisions and patterns, three times a day mine coding-agent sessions via ccrider — plus direct Codex CLI rollouts when opted in — every 30 minutes drain queued URLs, every 4 hours pull self-iMessaged links, hourly pull of any configured bookmark integration (a no-op until you set one up), a weekly Dream cycle on Sunday with a daily hot-domain pass in between, a daily health report that writes any failing check to a per-machine `NEEDS-ATTENTION.md` in the KB and removes the file once nothing fails, plus a continuous fsnotify watcher on the ccrider DB for near-real-time session extraction.

**Is scribe an alternative to RAG for a personal knowledge base?**
Yes. scribe is a compiled knowledge base, not a retrieval pipeline — it writes curated markdown articles into a git repo instead of chunking documents into a vector database, so there is no vector DB to run: qmd keeps its BM25 and embedding index in one local SQLite file that scribe refreshes on every sync. Most lookups are plain-text BM25 matches, and the parts an agent reads up front — the digest and the index — stay small enough to read whole.

**How is scribe different from Code Insights, AnythingLLM, or Obsidian?**
Code Insights turns your AI coding sessions into an analytics dashboard in a local SQLite database; scribe turns them — plus your git repos and self-sent URLs — into a portable markdown wiki in git that your agents read back before they decide. AnythingLLM is a RAG chat app that needs a vector database and documents you upload; scribe needs neither. Obsidian is a manual notes tool you type into yourself — scribe writes the notes for you.

**Is scribe an AnythingLLM alternative?**
Yes. scribe is an AnythingLLM alternative for people who want an LLM wiki instead of a RAG server: it's a compiled knowledge base — plain markdown in git, no vector database, no server to run — where AnythingLLM is a RAG chat app built around a vector store and documents you upload. scribe auto-captures knowledge from coding-agent sessions into portable markdown your agents read back before they decide.

**Does scribe build a knowledge base from my coding-agent sessions automatically?**
Yes. On cron, scribe mines every provider in ccrider's FTS5 index — including Amp sessions when imported by ccrider — plus direct Codex CLI rollouts when enabled. It scores each session with weighted FTS5 keyword matches to skip boilerplate before any LLM call, then extracts reusable knowledge into entity-first wiki articles.

**Is scribe local-first, and does it work without an API key?**
Yes. The entire pipeline can run 100% locally against an Ollama server with no Anthropic API key — a single line in `scribe.yaml` flips every LLM op to local. Your knowledge base is a plain git repo of markdown on your own machine, with no SaaS account and no cloud sync. Worth naming for the default path too: the model mining your Claude Code sessions is the same provider that already ran them — scribe does not widen who sees your work, it just stops you from losing it.

**Does scribe have full-text (BM25) search, and does it run on cron?**
Yes to both. The knowledge base is indexed by `qmd` for BM25 keyword search and semantic vector search, and because it's plain markdown you can also `grep` it from any terminal or query it from inside your agent. The whole pipeline runs unattended on macOS LaunchAgents or Linux cron.

---

**License:** MIT
**Source:** <https://github.com/oliver-kriska/scribe>
**Last updated:** 2026-12-10
