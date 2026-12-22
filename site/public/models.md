# Models for scribe

Start with **Inkling-2-Small** for session mining or **DeepSeek Flash 1214 Spot** for lower page-writing costs. [Local Ollama tests below.](#june-2026-local-ollama)

## 22 December 2026: Together and SubQ

All four Together models wrote 24 usable pages in 24 attempts. Blind scores are out of 10. Treat differences under 0.5 as noise.

| Model | Page cost (USD) | Page score | Valid sessions | Session score |
|---|---:|---:|---:|---:|
| Inkling-2-Small | $0.0097 | 8.3 | **24/24** | 7.4 |
| DeepSeek V4.1 Flash 1214 Spot | **$0.0015** | 8.4 | 23/24 | 7.2 |
| DeepSeek V4.1 Flash 1214 | $0.0057 | 8.7 | 23/24 | 7.7 |
| MiniMax M3.1 Flash | $0.0025 | 6.2 | 21/24 | 6.0 |

[Set up Inkling or DeepSeek](https://getscribe.dev/setup.md#choosing-a-together-model)

### Planning, context and project extraction

Each cell shows **score · valid calls / attempts**. The planning calls below used **one chapter at a time**. Inkling missed five planning calls even though it completed every page and session. MiniMax returned the most valid project extractions, but its pages scored lowest.

| Model | Plan pages | Add context | Extract projects |
|---|---:|---:|---:|
| Inkling-2-Small | 7.3 · 19/24 | 8.4 · 24/24 | 8.1 · 13/18 |
| DeepSeek 1214 Spot | 7.7 · 24/24 | 8.4 · 24/24 | 7.9 · 15/18 |
| DeepSeek 1214 | 7.6 · 24/24 | 8.6 · 24/24 | 7.7 · 12/18 |
| MiniMax M3.1 Flash | 7.2 · 24/24 | 7.7 · 24/24 | 6.0 · 18/18 |

On hosted providers, scribe requests up to **32,768 output tokens** for article planning (absorb pass 1), project extraction and Dream passes. A reasoning model can spend part of that budget before it writes its first word.

**Whole articles.** DeepSeek 1214 Spot returned 24/24 usable plans for single chapters. On ten whole articles tested twice each, it returned 16/20 usable plans at 8,192 tokens and 20/20 at 32,768. The longest reply used 13,170 tokens including reasoning.

**Project extraction.** The table counts first attempts at 16,384 tokens. Inkling returned six usable replies in six further attempts at 32,768.

**Dream.** Inkling-2-Small ran the same prompt ten times per limit. It returned 6/10 usable replies at 8,192 tokens and 10/10 at 32,768. None of the latter used more than 7,910 tokens, so this small test cannot tell us whether the higher limit helped.

### Extracting atomic facts

The facts pass has its own **8,192-token limit**. With default reasoning, only **5 of 96** calls returned usable JSON. The models often spent the entire budget on reasoning. If you enable `absorb.atomic_facts`, set `absorb.facts_reasoning` for the model that extracts facts.

| Model | Setting | Valid replies | Cost per call |
|---|---:|---:|---:|
| Inkling-2-Small | `low` | 24/24 | $0.0047 |
| DeepSeek 1214 Spot | `off` | 24/24 | $0.0008 |
| DeepSeek 1214 | `off` | 12/12 | $0.0034 |
| MiniMax M3.1 Flash | `off` | 24/24 | $0.0024 |

We reran two articles with DeepSeek 1214 Spot and reasoning off instead of MiniMax M3.1 Flash with default reasoning. The fact count rose **from 42 to 190** on one article and **from 0 to 144** on the other. Both the model and the setting changed, so we can't attribute the increase to the setting alone.

Run `scribe doctor --section telemetry` to check your own results. With at least eight recent chapters to check, scribe warns if 25% or more yielded no usable facts.

Other providers may reject Together's `off` setting. [December test notes and model IDs](https://github.com/oliver-kriska/scribe/tree/cfc9e4d506e99acb3725e0cfc04ef84e65e04fec#hosted-mode--openai-compatible-providers-cheap-no-local-gpu)

### Speed and cost per session

The same six sessions ran four times per model. This round also included SubQ's Savant 1.5 at its promotional rate. DeepSeek Spot cost about a quarter as much per session as the standard build but took twice as long.

| Model | Valid sessions | Median time | Cost per session call |
|---|---:|---:|---:|
| Inkling-2-Small | 24/24 | 22.2s | $0.0104 |
| DeepSeek 1214 Spot | 23/24 | 31.1s | $0.0018 |
| DeepSeek 1214 | 23/24 | 15.4s | $0.0070 |
| MiniMax M3.1 Flash | 21/24 | 21.8s | $0.0044 |
| Savant 1.5 (SubQ) | 21/24 | 50.4s | $0.0024 |

## 9 December 2026: Together and SubQ

Inkling replaced November's pick, MiniMax M3.1 Flash. Both completed every call, but Inkling quoted sources more faithfully. SubQ Savant scored similarly to Inkling and took a median of 116 seconds per session, compared with 18 seconds for Inkling.

The table shows **valid calls · median time** for each task. Scores list **pages / sessions**. A dash means the test or score was unavailable.

| Model | Pages | Sessions | Scores | Cost per page call |
|---|---:|---:|---:|---:|
| Inkling-2-Small | 12/12 · 5s | 12/12 · 18s | 7.6 / 7.6 | $0.0082 |
| Savant 1.4 (SubQ) | 11/12 · 41s | 10/12 · 116s | 7.7 / 7.5 | $0.0050 |
| MiniMax M3.1 Flash | 12/12 · 6s | 12/12 · 21s | 7.0 / 7.2 | $0.0026 |
| Step-5 | 12/12 · 6s | 12/12 · 9s | 6.6 / 7.0 | $0.0148 |
| Muse Spark Open 816B A42B | 12/12 · 9s | 12/12 · 12s | 6.3 / 6.8 | $0.0190 |
| DeepSeek V4.1 Flash | 11/12 · 4s | 11/12 · 9s | — | $0.0051 |
| DeepSeek V4 Pro 0813 | 12/12 · 6s | 10/12 · 11s | — | $0.0195 |
| DeepSeek V4.1 Flash 1017 | 12/12 · 12s | 9/12 · 20s | — | $0.0080 |
| Inkling | 11/12 · 20s | — | — | $0.0245 |
| Glimpse 1.0 | 12/12 · 24s | — | — | $0.0262 |
| GLM-5.3 Flash | 10/12 · 35s | — | — | $0.0078 |
| Kimi K3.1 Pro | 12/12 · 111s | — | — | $0.0840 |
| Hy4 | 0/12 | — | — | $0.0504 |

Hy4 spent its entire output budget without returning a page on any attempt. The cost column includes those failed calls. [9 December results](https://github.com/oliver-kriska/scribe/tree/6923f176275eeab43664165e1c2961544cdd35f8#hosted-mode--openai-compatible-providers-cheap-no-local-gpu)

## 9 November 2026: Together

Together retired MiniMax M3 on 7 November. Its successor, MiniMax M3.1 Flash, had the lowest page cost and the highest scores among the four finalists tested that month. A brief provider outage accounts for the smaller sample sizes in some rows.

The table shows **valid calls · median time** for each task. Scores list **pages / sessions**. A dash means the test or score was unavailable.

| Model | Pages | Sessions | Scores | Cost per page call |
|---|---:|---:|---:|---:|
| MiniMax M3.1 Flash | 11/11 · 8s | 12/12 · 22s | 8.3 / 7.6 | $0.0024 |
| DeepSeek V4.1 Flash | 11/11 · 4s | 11/12 · 8s | 6.8 / 7.4 | $0.0045 |
| GLM-5.3 | 12/12 · 24s | 12/12 · 36s | 7.7 / 6.4 | $0.0202 |
| Beam 1.0 501B A23B | 12/12 · 8s | 12/12 · 21s | 6.2 / 5.8 | $0.0082 |
| DeepSeek V4 Pro 0813 | 11/12 · 10s | 12/12 · 23s | — | $0.0230 |
| gpt-oss-120b | 12/12 · 19s | 12/12 · 29s | — | $0.0029 |
| Ripple 65B Preview | 12/12 · 5s | 12/12 · 8s | — | $0.0031 |
| Nemotron 3.5 Super VL | 12/12 · 37s | 12/12 · 42s | — | $0.0053 |
| Muse Glimmer 30B | 12/12 · 74s | — | — | $0.0147 |
| GLM-5.3 Flash | 8/9 · 118s | — | — | $0.0059 |

[9 November results and exclusions](https://github.com/oliver-kriska/scribe/tree/9ff22ccc6c63a6f5d13b022be520484ba327dd90#hosted-mode--openai-compatible-providers-cheap-no-local-gpu)

## July and August 2026: early tests

These were repeated checks on individual inputs. They measured response format and speed, without blind quality scores.

| Model | Date | Valid replies | Median time |
|---|---|---:|---:|
| DeepSeek V4 Flash 0731 | 10 Aug | 20/20 | 6.3s |
| MiniMax M3 | 10 Aug | 20/20 | 13.7s |
| Gemini 3.1 Flash Lite | 14 Jul | 20/20 | ~2.1s |
| MiniMax M3 | 14 Jul | 20/20 | ~8s |

July used a single article about SQLite. In August, both models wrote a page on every attempt for a topic that had repeatedly produced empty pages in production. The test couldn't establish which model would prevent that failure.

## June 2026: local Ollama

Two articles tested whether the model reversed a ratio or invented a publication date when adding search context. **Qwen3** passed both checks and wrote the most detailed summaries. **Gemma 4** passed both with a smaller download.

| Ollama model | Size | Time per article | Checks passed |
|---|---:|---:|---:|
| qwen3:30b-a3b-instruct-2507 | ~19 GB | 15–18s | 2/2 |
| gemma4 (12B) | 9.6 GB | 25–27s | 2/2 |
| gemma3:12b | 8.1 GB | 21–25s | 2/2 |
| gemma3:4b | 3.3 GB | 9–17s | 0/2 |

These timings depend on hardware. The two checks cover context summaries only. A model that failed here can still work for a simpler task such as listing entities. [Set up a local wiki](https://getscribe.dev/setup.md#personal-kb).

## How to read the results

Page cost is the average charge per page-writing call in US dollars, including billed reasoning tokens. In the 22 December test, DeepSeek Spot cost about one sixth as much per page as Inkling and missed one session.

The [benchmark harness](https://github.com/oliver-kriska/scribe/blob/main/cmd/scribe/bench_together_test.go) runs scribe's prompts and parsers. A valid page reply must contain a usable action and a body. A reply can pass that check and still misquote a source. Blind Opus judges scored samples of valid replies with the model names hidden.

**Compare models within a date.** The November and 9 December runs repeated six page tasks and six sessions twice. On 22 December, page writing used excerpts for 12 topics, twice each. Session mining ran four times on six sessions. Judges now had the transcripts to check claims, so a change in score across dates doesn't measure a change in the model alone.

Providers change prices and retire models. Check the exact ID before switching, then use `scribe cost` to compare your own bill with these samples.
