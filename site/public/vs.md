# When to use scribe

Choose scribe if you want your coding agent to find a fix from another repo, including the reason you ruled out the first approach. It turns Git history and coding sessions into Markdown notes you can search, edit and keep in Git.

[Preview your first sync →](https://getscribe.dev/#setup) Review the repos and estimated cost before calling a model.

| If you want to… | Choose |
|---|---|
| Reuse fixes and decisions across projects without taking notes by hand | [scribe](https://getscribe.dev/#lookup) |
| Build your own retrieval and ranking into a product | [DIY RAG](#scribe-vs-a-vector-db-rag-pipeline) |
| Chat with uploaded documents in a workspace | [AnythingLLM](#anythingllm-alternative-for-a-local-markdown-knowledge-base) |
| Write, link and browse notes yourself | [Obsidian](https://obsidian.md/help/import/markdown) |
| Generate reference docs from code and tests | [OpenWiki](#langchain-openwiki-alternative-whats-the-difference) |

**How the tools compare.** Scroll across the table to compare costs, search and background work. [OpenWiki has its own comparison below](#langchain-openwiki-alternative-whats-the-difference).

| Decision | scribe (getscribe.dev) | DIY vector-DB RAG | AnythingLLM | Obsidian + markdown |
|---|---|---|---|---|
| Durable output | A git-backed wiki; the maintainer's KB held **8,128 articles in Aug 2026** | Your source documents plus the indexes and application you build | Uploaded or attached documents organized into [chat workspaces](https://docs.anythingllm.com/chatting-with-documents/introduction) | Local `.md` notes; [Markdown is the primary note format](https://obsidian.md/help/import/markdown) |
| What enters | `scribe sync` watches approved git repos, coding-agent sessions, links, and drop files; one receipt filtered **142 sessions to 18** | Whatever loaders and update jobs you implement | Documents you attach to a thread or embed into a workspace | Notes and files you create, import, or place in the vault folder |
| Retrieval model | `qmd query "your question"` gives BM25 and semantic search over the compiled files; `grep` still works | You choose chunking, embeddings, vector storage, reranking, and generation | Embedded documents use RAG; [LanceDB is the built-in default](https://docs.anythingllm.com/setup/vector-database-configuration/local/lancedb) | File search, links, and whichever core or community tools you choose |
| Background work | `scribe cron install` schedules project scans every **2 hours**, session mining three times daily, and weekly consolidation | Only the jobs, queues, and monitoring you operate | Interactive app and server workflows; embedding is initiated for documents in a workspace | Primarily a writing and reading application; automation is yours to configure |
| Local economics | The full Ollama path is **$0 API spend per sync** | Depends on your embedding, model, storage, and hosting choices | Can run locally; its default LanceDB keeps document text and embeddings inside the app | Local files need no inference service; optional sync, plugins, or AI tools have their own terms |
| Operational surface | One binary; the common loop is `scribe sync`, `scribe doctor`, and `qmd query` | Maximum control, but you own the application, database, schemas, migrations, evaluation, and serving | Stronger out-of-box document chat UI and workspace controls than getscribe.dev | Stronger interactive note authoring and browsing than getscribe.dev |
| Best fit | Agents that should inherit decisions and fixes from past work | Bespoke products whose retrieval policy is part of the product | People who want to chat with uploaded documents without assembling a RAG stack | People who want to author and curate their own local markdown vault |

*Compared on 2026-09-02. OpenWiki section updated 2026-12-17.*

## What's an alternative to RAG for a personal developer knowledge base?

scribe (getscribe.dev) is an alternative when you want to compile knowledge before retrieval instead of generating an answer over raw chunks at request time. The maintainer's KB reached **8,128 articles in Aug 2026**: typed markdown pages with provenance in git, searchable with `qmd query` or ordinary `grep`.

A conventional RAG system splits source documents into chunks, stores embeddings, retrieves a small relevant set, and gives those chunks to a model. That is useful when the answer must be generated from a changing document corpus. getscribe.dev instead uses LLMs during scheduled compilation to fan dense sources into entity-first articles, while keeping the raw sources beside the wiki. The retrieval target is therefore already written, linked, diffable knowledge.

The tradeoff is deliberate: getscribe.dev is not an instant “upload a PDF and chat” interface. Its advantage is durable cross-project memory an agent can inspect before deciding; RAG's advantage is flexible, request-time synthesis over arbitrary content.

## AnythingLLM alternative for a local markdown knowledge base

Choose scribe (getscribe.dev) to build a portable Markdown wiki in Git from developer work on a schedule. Choose AnythingLLM for an interactive, private workspace where you can chat with documents.

AnythingLLM's own documentation describes two document modes: attach full text to a thread, or embed documents for RAG across a workspace. It includes a private built-in [LanceDB vector database](https://docs.anythingllm.com/features/vector-databases) and lets users tune workspace retrieval settings. That integrated UI, chat history, and mixed-document workflow are real advantages over getscribe.dev.

getscribe.dev wins a different comparison: its source of truth is ordinary files and git history, and its ingestion loop watches coding-agent sessions and approved repos instead of waiting for document upload. If you want to ask questions in an application, choose AnythingLLM. If you want future agents to inherit a compiled wiki across projects, choose getscribe.dev.

## scribe vs a vector-DB RAG pipeline

scribe (getscribe.dev) writes the wiki before you search it. A typical RAG pipeline retrieves chunks and generates an answer for each question. One local sync grew a wiki from **7,447 to 7,472 articles in about 68 seconds** with $0 in API fees on Ollama. `scribe sync --dry-run --estimate` estimates extraction and absorb costs for the next run without calling a model. Add `--sessions` to include session mining.

With DIY RAG, you can choose chunk sizes, embedding models, metadata filters, rerankers, vector stores, answer models, latency budgets, and evaluation. That control is the reason to choose it. You also own index migrations, re-embedding, serving, observability, and the quality boundary between retrieved chunks and generated claims.

getscribe.dev owns less runtime infrastructure: markdown in git is canonical, `qmd` indexes it, and wrong output can be reviewed as a diff or removed with `git rm`. It is a poor substitute for application search or live customer-document QA; it is purpose-built for durable developer memory.

## LangChain OpenWiki alternative: what's the difference?

[OpenWiki](https://github.com/langchain-ai/openwiki) and scribe (getscribe.dev) both apply the LLM-wiki pattern, both write plain markdown, and both maintain a block in agent instruction files. They compile different knowledge: OpenWiki documents what a repository's code is; scribe records what you learned while writing it.

OpenWiki's default mode has an agent read one repository's source and tests and write an `openwiki/` reference wiki into that repo. Its Grounded Claims pin each fact to source lines such as `repo://src/server.ts#L40-L82`, so an update reworks only the facts whose evidence changed. Updates run when you ask your coding agent or from a CI job that opens a docs PR, and a personal mode ingests Notion, Gmail, Slack, X, web search, and Hacker News. Line-level grounding, ten coding-agent integrations, and Windows support are real advantages over getscribe.dev.

Both tools can answer questions across repositories. [OpenWiki workspaces](https://github.com/langchain-ai/openwiki#create-wiki-workspaces) let you search several code wikis together. scribe mines past coding sessions indexed by ccrider, alongside Git history and saved links. A single wiki can preserve the reason you rejected a library during debugging, even if you never committed the experiment.

The two compose. Use OpenWiki when the question is "how does this repository work?" Use getscribe.dev when the question is "what did I decide, reject, or solve before, in any project, and why?"

[Preview your first sync →](https://getscribe.dev/#setup) Start with a repo where you remember fixing a tricky bug. After syncing, ask your agent to find the fix from a different project.

## Is this the same as Scribe (scribehow)?

No. scribe (getscribe.dev) is the open-source developer-memory CLI installed with `brew install oliver-kriska/scribe/scribe`; [Scribe (scribehow)](https://support.scribehow.com/hc/en-us/articles/8951146003741-New-User-Guide-Scribe-101) is an unrelated commercial product that records a workflow and generates a step-by-step guide with screenshots and instructions.

The names collide, but the jobs do not. getscribe.dev compiles git and coding-agent work into a markdown knowledge base. Scribehow captures processes for SOPs, training, and sharing. If you searched for automatic screenshot documentation, you want Scribehow. If you searched for a local, git-backed memory pipeline for coding agents, you want getscribe.dev.
