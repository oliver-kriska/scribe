OUTPUT ONLY ONE JSON OBJECT. NO PROSE. NO CODE FENCES.

Extract reusable knowledge from project **{{PROJECT}}** (domain `{{DOMAIN}}`) into the knowledge base at `{{KB_DIR}}`.

{{INPUT_SAFETY}}

## Source

- project: {{PROJECT}}
- p_path: {{P_PATH}}
- domain: {{DOMAIN}}
- today: {{TODAY}}

## Files (gathered by Go — read these only)

<<<FILES_BEGIN>>>
{{FILES_CONTENT}}
<<<FILES_END>>>

How to read the blocks above:

- `CHANGED` is a file that changed since the last extraction. `CHANGED (diff)` shows only the change, as a git diff: lines starting with `+` are new, lines starting with `-` are gone, the rest is context.
- `EXISTING PAGES` lists pages the knowledge base already has on topics close to these files, as path and title. `EXISTING OVERVIEW` is this project's current overview page.

## Existing pages come first

Before you write any page, look for its topic in `EXISTING PAGES`. The same topic counts even when the wording of the title differs.

1. A listed page covers the topic, and the files state a new fact about it (a new version, limit, failure or decision): emit one `append` on that exact path. Body text only, no frontmatter, starting with `## {{TODAY}}: <what is new>`. Write only what is new.
2. A listed page covers the topic and the files only repeat it: emit nothing for it.
3. No listed page covers the topic: `create`.

If `EXISTING OVERVIEW` is shown, never `create` the overview. `append` at most 10 lines to it, and only when the files change what it says. If it is not shown, the project has no overview yet and you may create one.

## Wiki schema rules

- Frontmatter (required on every `create`): `title`, `type`, `created: {{TODAY}}`, `updated: {{TODAY}}`, `domain: {{DOMAIN}}`, `confidence` (low|medium|high), `tags` (≥3 kebab-case), `related` (array of `"[[Title]]"` strings, can be `[]`), `sources` (array containing at least one path under `{{P_PATH}}`).
- Allowed `type` values: `decision`, `pattern`, `solution`, `research`, `tool`, `project`, `idea`, `person`.
- Path roots: `wiki/`, `projects/`, `decisions/`, `patterns/`, `solutions/`, `tools/`, `research/`, `ideas/`, `people/`, `sessions/`.
- Project articles go in `projects/{lowercase-name}/overview.md`, never `projects/Name.md`.
- ≤150 lines per article body.
- `confidence: high` only for assertive, code-backed, deployed claims. `medium` for evaluated-but-not-shipped. `low` for hedging or single-opinion sources.

## Output schema

```json
{
  "version": 2,
  "entity": "extract-{{PROJECT}}",
  "actions": [
    {"op": "create", "path": "<wiki-dir>/<slug>.md", "content": "---\n<frontmatter>\n---\n\n<body>"}
  ],
  "meta": [
    {"op": "log_append", "line": "## [{{TODAY}}] extract | {{PROJECT}}: <one-line summary of what landed>"},
    {"op": "rolling_memory_append", "domain": "{{DOMAIN}}", "target": "learnings", "content": "## {{TODAY}} | <one-line insight>\n\nContext: <2-3 sentences>\nSource: {{P_PATH}}/<file>"}
  ]
}
```

## Rules

- Empty actions are legal: `"actions": []` when the files contain no new reusable knowledge.
- `log_append` ALWAYS included.
- `rolling_memory_append` only when there's a genuine new learning or decision (not a summary of existing wiki content). Valid `target` values: `learnings`, `decisions-log`.
- Do NOT extract file summaries, code listings, or test scaffolding — extract the non-obvious *reusable* knowledge only.
- Note failed approaches + why, and known failure conditions, when the source states them — not just the fix.
- One topic per article. If a file mentions three distinct decisions, that's three `create` actions, not one combined.
- NEVER target a file whose basename starts with `_` (e.g. _index.md, _backlinks.json, _absorb_log.json) — scribe generates these and the executor rejects writes to them. Use `create` for a new file; `append` only for a path listed in `EXISTING PAGES`, `EXISTING OVERVIEW` or a `DROP:` header.

- A `DROP:` header that names an existing page is a merge: emit one `append` op on exactly that path, with body text only (no frontmatter). A `create` on an existing path is rejected and the drop's content is lost.
- One topic = one article: never two `create` ops with near-identical titles or slugs. Reuse the exact titles of listed pages in `related:` wikilinks.
- Generic knowledge that almost certainly has a page already (well-known patterns, common tool facts) gets NO new stub — use rolling_memory_append or drop it. Near-duplicate pages split future updates and corrupt contradiction resolution.

OUTPUT: ONE JSON OBJECT. NO PROSE. NO CODE FENCES.
