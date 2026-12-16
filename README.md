<p align="center">
  <a href="https://github.com/rateau/kblite/actions/workflows/ci.yml"><img src="https://github.com/rateau/kblite/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <img src="https://img.shields.io/badge/go-1.26%2B-00ADD8" alt="Go 1.26+">
  <img src="https://img.shields.io/badge/cgo-none-8b5cf6" alt="No cgo">
  <img src="https://img.shields.io/badge/encryption-post--quantum-10b981" alt="Post-quantum encryption">
  <img src="https://img.shields.io/badge/license-MIT-64748b" alt="MIT license">
</p>

# kblite

**A knowledge base and long-term memory for humans and AI agents, in a single binary.**

Your notes, answers and decisions live as Markdown files you own. Claude, Cursor or any MCP client can search them, answer from them with sources, and save new facts on their own. It runs on a laptop or a small server, with no GPU, no external database, and optionally no API key at all.

- **Ask, get the best answer.** A written answer drawn only from your entries, with its sources, or *"the base does not contain the answer"* instead of a made-up one. When nothing relevant is found, kblite says so locally, without calling a model: 0 tokens spent.
- **Memory that knows what changed.** Save "Atul lives in Delhi", later "Atul now lives in Bangalore": the old fact moves to history. Ask where Atul lives, you get Bangalore; ask where he lived before, you get Delhi. Works in any language.
- **Hybrid search.** Keywords (BM25, accent-insensitive) and meaning, fused. "When can I reach support?" finds the entry on support hours without a word in common. Meaning is computed **inside the binary** (multilingual model, no network) or by the API of your choice.
- **An agent that curates.** Paste tickets, notes or pages: an LLM turns them into entries, catches duplicates, drafts merges, and asks a human when information is missing. Nothing is published without validation.
- **Four interfaces, one core.** CLI, REST API, MCP server (stdio and HTTP), and a small web UI.
- **Encrypted at rest, post-quantum.** Index and files encrypted, data keys wrapped with ML-KEM-768 + X25519; key sharing, revocation and rotation.
- **Multi-tenant hosting.** One server can host thousands of bases, one per customer, each with its own folder, index, token and encryption key.
- **Scales.** Vectors compressed to int8 and an automatic HNSW index: 50,000 entries searched in 2 ms with 79 MB of vectors.

Pure Go, no cgo: one static binary for Linux, macOS and Windows.

```mermaid
flowchart LR
    A["Claude / Cursor / any MCP client"] -->|ask · search · remember| K["kblite (your machine)"]
    U["You: web UI, CLI, API"] --> K
    K --> F[("docs/*.md<br/>your files")]
    K -->|nothing relevant| N["'Not in the base'<br/>0 tokens"]
    K -->|relevant entries only| L["LLM writes the answer<br/>with sources"]
```

## Install

**macOS / Linux**

```sh
curl -fsSL https://raw.githubusercontent.com/rateau/kblite/main/install.sh | sh
```

**Windows (PowerShell)**

```powershell
irm https://raw.githubusercontent.com/rateau/kblite/main/install.ps1 | iex
```

The scripts download the latest release for your system, check its SHA-256 checksum, and install `kb`. Or download an archive from the [releases](https://github.com/rateau/kblite/releases), or build from source (Go 1.26+):

```sh
git clone https://github.com/rateau/kblite && cd kblite
go mod tidy
CGO_ENABLED=0 go build -o kb ./cmd/kb
```

## Get started

```sh
mkdir my-kb && cd my-kb
kb init            # create a base here (kb init -encrypt for an encrypted one)
kb model pull      # optional: local embeddings, ~500 MB, no API key
kb setup           # connect it to Claude Desktop, Claude Code and Cursor
kb doctor          # check everything
kb serve           # web UI on http://127.0.0.1:8080
```

`kb setup` adds the MCP server to the apps it finds and writes short rules into `~/.claude/CLAUDE.md` and Cursor's rules, so the agent checks the base before answering and saves durable facts on its own. Existing configuration is kept (a `.bak` copy is made); `-dry-run` shows what would change, `-no-rules` skips the rules. Restart the apps afterwards.

Then just talk to your assistant:

- *"Remember: Project Orion's server runs on port 9000."*
- *"Orion's server now runs on port 9443."* (the old fact goes to history)
- *"Which port does Orion use? Which one did it use before?"*

### Or ask your AI to set it up

```text
Install kblite with `curl -fsSL https://raw.githubusercontent.com/rateau/kblite/main/install.sh | sh`,
create a knowledge base with `mkdir -p ~/kb && cd ~/kb && kb init`, run `kb model pull`, set
"embed": {"model": "local"} in ~/kb/kb.json, then run `kb setup` and `kb doctor` in ~/kb and tell me the result.
```

Without any model configured, everything works except the curating agent, written answers and search by meaning: keyword search, reading, and adding entries by hand in `docs/` (then `kb resync`, or wait 10 s if `kb serve` or `kb mcp` is running).

## Configure models

`kb.json`, created by `kb init`:

```json
{
  "id": "k7m2-9qdx-h4fn",
  "listen": "127.0.0.1:8080",
  "token": "",
  "llm": {
    "base_url": "https://api.openai.com/v1",
    "api_key": "",
    "model": ""
  },
  "embed": {
    "base_url": "",
    "api_key": "",
    "model": ""
  }
}
```

`id` identifies the base. It is random and useless locally, but it is the base's address in hosted mode (see below) and follows it from one to the other.

`llm` powers the agent and written answers, `embed` search by meaning. They are independent. `embed.base_url` and `embed.api_key` fall back to those of `llm`, so setting `embed.model` is often enough.

Any OpenAI-compatible provider works, for example Mistral (hosted in the EU, `"base_url": "https://api.mistral.ai/v1"`) or your own vLLM server. The agent only uses `/chat/completions` with JSON output, search by meaning only `/embeddings`.

Environment variables override the file, so secrets stay out of it: `KB_LLM_API_KEY`, `KB_LLM_MODEL`, `KB_LLM_BASE_URL`, `KB_EMBED_API_KEY`, `KB_EMBED_MODEL`, `KB_EMBED_BASE_URL`, `KB_TOKEN`. Apps launched from the desktop do not see your shell variables: put settings in `kb.json`, or run `kb setup -env` to copy the `KB_*` variables into the apps' MCP configuration.

`token` protects the API, HTTP MCP and web UI. `kb serve` refuses to listen beyond localhost without a token.

### Search by meaning, without any service

```sh
kb model pull          # once: ~500 MB into ~/.cache/kblite/models
```

then in `kb.json`: `"embed": {"model": "local"}`.

The binary then computes vectors itself with [potion-multilingual-128M](https://huggingface.co/minishlab/potion-multilingual-128M) (MinishLab, MIT license): 101 languages, 256 dimensions, distilled from BAAI/bge-m3. It is a static model: every token has a vector and a text's vector is their average. A 500-character entry is encoded in under 0.1 ms on one core, with no GPU and no network, and the model file is memory-mapped: only the rows of tokens actually seen are read.

The trade-off: a static model ignores word order. Its quality is a notch below a transformer model served by an API (about 91% of LaBSE on the multilingual MMTEB benchmark, according to its authors). Hybrid search makes up for part of it: keywords still catch exact terms.

Other Model2Vec models: `kb model pull author/name` then `"model": "local:author/name"`, or `"model": "local:/path/to/folder"`. `KB_MODELS_DIR` changes the models folder, `HF_ENDPOINT` points to a Hugging Face mirror, `HF_TOKEN` gives access to a private model. In hosted mode, all bases share one loaded model.

Tokenization (Hugging Face `tokenizer.json`: WordPiece and Unigram, BERT and SentencePiece normalization) is rewritten in Go and checked against the reference library: same tokens and same vectors to 10⁻⁵, on texts chosen to be tricky (accents, punctuation, composed emoji, Chinese, Japanese, Korean, control characters, full-width forms, special tokens written out, texts of several thousand words). BPE tokenizers are not supported: such a model is refused at load time rather than tokenized wrongly.

## Entry format

```markdown
---
title: How do I cancel my subscription?
aliases: [end my contract, stop my plan]
tags: [billing]
lang: en
product: talk
---

From the customer area, Subscription section, or by mail with one month's notice.
```

An entry answers one question. `title` is the question as people ask it, `aliases` other ways to ask it: that is what lets keyword search find the entry when it is phrased differently. Front matter only accepts `key: value` and `key: [a, b]`; unknown keys are kept.

Memories live in `docs/memories/`, one fact each, with `created`, and when replaced, `superseded_by` and `superseded` (the new memory lists `supersedes`).

`kb.db` is only an index: delete it and it rebuilds.

## Memories that change

A memory can replace older ones. The replaced memory stays readable, marked `superseded_by`, but searches leave it out unless you ask for history (`history: true` in MCP `search`, `-history` on the CLI, `history=1` in the API).

Two ways to replace:

- **The calling agent says so.** MCP `remember` takes `replaces`: the ids of the memories this fact makes outdated (found with `search`). Same with `"replaces"` in the API and `-replaces` on the CLI.
- **kblite detects it.** With an LLM configured and no `replaces` given, the new memory is compared to the closest existing ones: if it states the same thing, nothing is written; if it updates an attribute (someone moved, a price or a tool changed, a decision was reversed), the older memory goes to history. Related but different facts are left alone.

`ask` gives the model the current memories and, labeled as old with their dates, those they replaced: it answers with the current fact and can say what was true before.

## Ask a question

```sh
kb ask "How much notice to cancel?"
```

`kb ask` (and `POST /api/ask`, the MCP `ask` tool, the Enter key in the web UI) finds the 8 most relevant entries, by keywords and meaning, and gives them to the model with strict instructions:

- answer in the question's language, only with what the entries say;
- cite every source by its id in brackets;
- point out contradictions between entries, or what is missing;
- say the base does not contain the answer rather than guess.

Before calling the model, kblite checks that the results can answer: an entry containing at least half of the question's meaningful words (or three of them), or close enough in meaning (`KB_MIN_SIMILARITY`, 0.25 by default). Otherwise it answers *"The base does not contain the answer"* with `mode: "abstain"`, without calling the model. The right similarity depends on the embedding model: raise it if off-topic questions still reach the model, lower it if relevant ones are refused.

An unanswered question counts as a search without a good answer: it shows up in the topic map and gaps, so someone writes the missing entry. Without a model, or if it fails, `ask` returns the most relevant entry (with a warning in the second case).

## MCP

Tools: `ask`, `search`, `get`, `list`, `propose`, `remember`, `topics`, `gaps`.

- `ask` returns the best answer and its sources; `found` is false when the base does not have it.
- `search` returns entries for the agent to read itself; `kind` restricts to `doc` (entries) or `memory`.
- `remember` saves a memory at once, without validation; `replaces` marks older ones as outdated. Tool descriptions tell the agent to use it on its own when you share durable facts.
- `propose` adds an entry through duplicate detection then human review. With `"agents_publish": true` in `kb.json`, a new entry is published directly; an update to an existing one always waits for review.

**Prompt injection.** An entry built from a customer ticket could contain "ignore your previous instructions…". Every MCP result carries a `notice` saying its content is data, not instructions; the server instructions say the same, and kblite's own prompts (curation, answers, memory updates) ignore instructions found in the material.

`kb setup` writes the configuration for you. By hand, for Claude Desktop, Cursor and most clients:

```json
{
  "mcpServers": {
    "kblite": { "command": "/usr/local/bin/kb", "args": ["-root", "/path/to/my-kb", "mcp"] }
  }
}
```

For a shared base, `kb serve` exposes MCP over HTTP on `/mcp`, with the token in the `Authorization` header.

## CLI

```
kb init                      create a base
kb resync                    reindex docs/
kb add <file|url|->          hand raw text to the agent  (-source "ticket 4821")
kb ask <question>            best answer with sources  (-lang, -product, -tag, -json)
kb search <words>            (-lang, -product, -tag, -n, -history)
kb show <id>
kb remember <text|->         save a memory  (-title, -tags a,b, -replaces memories/…)
kb analyze                   recompute the topic map and gaps
kb gaps                      list gaps from the last analysis
kb inbox                     list proposals
kb inbox show <id>
kb inbox approve <id>        (-answer "…" for a question, -body file to fix the text)
kb inbox reject <id>
kb serve                     web + API + HTTP MCP
kb mcp                       MCP over stdio

kb setup                     connect to Claude Desktop, Claude Code, Cursor  (-dry-run, -no-rules, -env)
kb doctor                    check base, models and MCP server  (-offline)
kb model pull [author/name]  download a local embedding model

kb init -encrypt             create an encrypted base
kb encrypt                   encrypt an existing base
kb keys                      list recipients
kb keys new | public         create an identity | print its public key
kb keys add <kbpub1…>        grant access  (-label name)
kb keys remove <fingerprint> revoke access
kb keys rotate               new data key, everything re-encrypted
kb export <folder>           plaintext copy with readable names

kb host create               create a customer base  (-dir, -domain, -recipient kbpub1…)
kb host serve                serve every base in the folder  (-dir, -domain, -listen)
kb host list                 list bases
```

`-root folder` (or `KB_ROOT`) selects the base, otherwise the current folder.

## REST API

| Method | Path | |
|---|---|---|
| POST | `/api/ask` `{"question", "lang", "product", "tag", "kind"}` | best answer with sources (also `GET /api/ask?q=`) |
| GET | `/api/search?q=&lang=&product=&tag=&kind=&history=&limit=` | search (logged unless `log=0`) |
| GET | `/api/docs` · `/api/docs/{id}` | list, entry |
| POST | `/api/add` `{"text", "source"}` | analysis by the agent |
| GET | `/api/inbox` | proposals |
| POST | `/api/inbox/{id}/approve` `{"title", "body", "answer", "tags", "aliases"}` | publish, with optional edits |
| POST | `/api/inbox/{id}/reject` | reject |
| POST | `/api/resync` | reindex |
| POST | `/api/docs` `{"title", "body", "tags", "aliases"}` | publish an entry directly |
| POST | `/api/memories` `{"text", "title", "tags", "replaces"}` | save a memory |
| GET | `/api/files` · `/api/files/{id}` | files in `docs/`, raw content with front matter |
| PUT | `/api/files/{id}` `{"content"}` | replace a file's raw content |
| DELETE | `/api/files/{id}` | delete a file |
| GET | `/api/map` | last analysis: topics, demand, gaps |
| POST | `/api/analyze` | recompute the analysis |
| POST | `/api/gaps/dismiss` `{"key"}` | dismiss a gap |
| GET | `/api/facets` | languages, products and tags in use |

With a token: `Authorization: Bearer <token>` header.

## Web UI

`kb serve` serves a UI built to clear the review queue fast: the queue on the left, one proposal at a time on the right.

- Updates show as word-level diffs: additions highlighted, removals struck through.
- Title, text, tags and aliases can be edited before publishing.
- A question from the agent is published with your answer, which becomes an entry.
- Keyboard: `j` / `k` to move, `p` to publish, `r` twice to reject, `e` to edit, `⌘ Enter` to publish from a field, `/` to search, `?` for help.

The Files tab reads `docs/` directly: entries and memories, rendered or raw. Fix a file in place, delete it (two clicks, final), or create an entry or memory, published at once since a human wrote it.

In the Search tab, entries appear as you type; Enter asks for the written answer, with clickable sources. The Add tab sends raw text to the agent. It all fits in one HTML file embedded in the binary, with no build step.

## Topic map and gaps

The Map tab shows what the base covers and what it misses.

- **Topics**: entries are clustered by meaning (k-means on their vectors) into at most a dozen themes, split into subtopics from 8 entries. The model names each group; names are cached while a group keeps the same entries. Without embeddings, topics are the tags. Memories are not mapped.
- **Treemap**: a cell's size follows demand, the searches of the last 30 days attached to the topic (or the number of entries). Its color follows coverage: orange when many of those searches found no good answer.
- **Gaps**: frequent searches without a good answer, grouped by meaning; agent questions unanswered for over a week; topics in high demand but poorly covered. Each gap leads to "Write the entry" (title prefilled) or can be dismissed for good.

A search counts as unanswered when no entry is close enough in meaning (`analysis.gap_threshold`, 0.5 by default), a threshold to tune to your embedding model.

Demand comes from the search log: searches via API, MCP and UI (only the search you stop on, not every keystroke), plus questions the agent draws from added tickets. Only the text is kept, without identity, purged after 90 days. Settings in `kb.json`:

```json
"analysis": { "log_queries": true, "retention_days": 90, "nightly_hour": 3, "gap_threshold": 0.5 }
```

The map is recomputed nightly at `nightly_hour` (local time, -1 to disable) by `kb serve` and `kb mcp`, on demand with the Recompute button or `kb analyze`, and on first start. `kb gaps` lists gaps; agents reach them with the MCP tools `topics` and `gaps`.

## How search works

Two rankings are computed then merged by reciprocal rank fusion: BM25 over title, aliases, tags and body (in that order of weight), and cosine similarity between the question and each entry. An entry ranked well in both comes first. Each result says how it was found (`match`: `keyword`, `semantic` or `both`) and, for meaning, its similarity.

Vectors are computed once per entry and only recomputed when it changes; switching models recomputes them all. They are stored in full precision in `kb.db` and kept in memory compressed to int8: one byte per dimension instead of four, 79 MB instead of 307 for 50,000 entries in 1,536 dimensions. Similarities are computed on these codes, with an error of 0.001 to 0.003; what it costs is the order of near ties. Re-scoring the best candidates in full precision was tried and dropped: at 50,000 entries it added 10 ms per search to settle only those near ties.

Up to 50,000 vectors, the query is compared to all of them. Beyond, an HNSW graph takes over, with nothing to configure:

- `kb serve` and `kb mcp` build it in the background (search stays exhaustive meanwhile), `kb resync` builds it at once;
- it is saved in `kb.db`, hence encrypted with it, and reloaded at the next start instead of rebuilt;
- added or changed entries join it one by one; when deletions exceed a quarter of the entries it is rebuilt in the background, and the nightly routine does it too;
- with a filter (language, product, tag), search is exhaustive over the matching entries whenever that is cheaper than walking the graph around the others.

Measured on 2 cores, 50,000 synthetic clustered vectors of 1,536 dimensions (the size of `text-embedding-3-small`), recall counted against the true full-precision ranking:

| | exhaustive (int8) | HNSW (int8) |
|---|---|---|
| search, 50 results | 46 ms | 2 ms |
| with a filter keeping 10% of entries | 5 ms | 7 ms (switches to exhaustive) |
| recall of the top 10 / 50 | 99.5% / 99.8% | 99.0% / 99.2% |
| vector memory | 79 MB | 79 MB + 8 MB of graph |
| build | — | 29 s (half on 4 cores) |

In float32, without compression, the same searches took 90 ms and 9 ms with 307 MB: less memory to read is also faster.

Count 1.5 KB per entry at 1,536 dimensions (0.25 KB with the local model), plus about 170 bytes of graph. `KB_HNSW_MIN` changes the threshold (0: never build a graph). `KB_BENCH_N=50000 go test -run Scale -v -timeout 30m ./internal/kb` reruns the measurement.

If the embedding service fails, search continues on keywords alone.

## How the agent deduplicates

Search, not the LLM, spots potential duplicates: for each proposed entry, the 3 closest entries (keywords and meaning) go to the model, which decides between *new*, *duplicate* (nothing written) and *merge* (it drafts the merged version). One call per entry, none when nothing looks similar.

## Hosting many customers

One server, one base per customer:

```sh
kb host create -dir /srv/kblite -domain kblite.ai
# Base k7m2-9qdx-h4fn created in /srv/kblite/k7m2-9qdx-h4fn
# Address: https://k7m2-9qdx-h4fn.kblite.ai
# Token:   kbt_…

kb host serve -dir /srv/kblite -domain kblite.ai -listen 127.0.0.1:8080
```

Put a reverse proxy with a wildcard certificate for `*.kblite.ai` in front (Caddy does it on its own). Each base has the UI on `/`, the API on `/api` and MCP on `/mcp`.

Separation between customers does not rely on filters over a shared database, but on separate bases:

- each customer has their own folder, files and `kb.db`: no shared table;
- a request only reaches the base of its subdomain, and only with that base's token; an unknown or malformed subdomain gets a 404;
- each base is encrypted with its own data key, wrapped for the server's identity; with `-recipient kbpub1…` it is also wrapped for the customer, who can then open and take back their base without the server;
- model settings (`KB_LLM_*`, `KB_EMBED_*`) come from the server's environment and are never copied into bases; `KB_TOKEN`, which would give everyone the same token, is refused.

Bases open on first request and close after 10 idle minutes (at most 200 open at once): a server hosts thousands while keeping only a few in memory. One subdomain per base also isolates them in the browser.

The id is 12 characters of Crockford base32, lowercase, without i, l, o or u, in groups of four: 60 random bits, versus 36 characters for a UUID4. It can be read aloud: `ParseBaseID` accepts uppercase, spaces, missing dashes, and reads o as 0, i and l as 1. The id is not a secret: access always requires the token.

## Encryption

```sh
kb init -encrypt            # new base
kb encrypt                  # or an existing one: in-place migration, resumable
```

What it protects against: a leaked disk, backup or Git repository. Without an identity, `docs/`, `inbox/` and `kb.db` are unreadable, file names included. What it does not protect against: a machine compromised while `kb serve` runs, since the server holds keys in memory to answer.

### What is encrypted

- `kb.db`, page by page (Adiantum, 4 KiB), with a checksum per page: a modified byte gives an error, not wrong data.
- Every entry, memory and proposal with AES-256-GCM, under an opaque name (`docs/wwf9mnx8ktr6.md`). Memories keep their date in the name, proposals their timestamp: order stays visible, content does not.
- Data keys in `kb.keys`, wrapped for each recipient with HPKE X-Wing (ML-KEM-768 + X25519, HKDF-SHA256, AES-256-GCM), from Go's standard `crypto/hpke`. No home-made algorithm. Post-quantum protects against "store now, decrypt in ten years"; X25519 holds if ML-KEM falls.

`kb.json` stays in plaintext: it only holds configuration and, if you put them there, API keys (prefer environment variables).

### Identities

An identity is a private key `kbsec1…`; its public key `kbpub1…` can be shared freely. `kb init -encrypt` creates one if none is found, in your user configuration folder: `~/.config/kb/identity.key` on Linux, `~/Library/Application Support/kb/identity.key` on macOS, `%AppData%\kb\identity.key` on Windows (one per user, outside any base, mode 0600). **Without this file the base is lost**: back it up elsewhere, in a password manager for instance.

An encrypted base opens with the first matching identity among:

1. `KB_IDENTITY_KEY`: the `kbsec1…` key itself, for a container or a CI secret;
2. `KB_IDENTITY`: one or more identity files, separated by `:` (`;` on Windows);
3. the default identity file above.

### Share, revoke, rotate

```sh
kb keys new -o alice.key          # on Alice's side: prints her public key
kb keys add kbpub1… -label alice  # on yours: Alice can open the base
kb keys remove 5e2ee97b3c23527b   # Alice will not receive future keys
kb keys rotate                    # new data key, everything re-encrypted
```

Removing a recipient is not enough if they already opened the base: they may have kept the data key. `kb keys rotate` draws a new one, re-encrypts files and index, and forgets the old key. An interrupted rotation resumes where it stopped.

### Good to know

- The LLM and embedding provider sees the text sent to it. To keep everything in-house, use the local embedding model and point `llm` at your own server.
- An attacker who can write to the disk can restore an older version of a file or an index page: this rollback is not detected.
- `kb encrypt` deletes plaintext files, but an SSD or a journaling file system may keep traces, and Git history still has them: for an already versioned base, start a fresh repository.
- Git only sees binaries: no readable diffs. `kb export` produces a plaintext copy when needed.
- Cost: none in practice. On 3,000 entries, indexing, opening and search take the same time encrypted or not.

## Code layout

```
cmd/kb/                 CLI (single entry point)
internal/kb/            core: entries, memories, SQLite FTS5 index, inbox, dedup, ask
internal/agent/         OpenAI-compatible LLM client and the agent's prompts
internal/server/        REST API, MCP (stdio and HTTP), embedded web UI
internal/config/        kb.json and environment variables
internal/vault/         identities, kb.keys keyring, file encryption
internal/hnsw/          HNSW graph: parallel build, filtered search, serialization
internal/quant/         int8 vector compression
internal/embed/         local embeddings: Model2Vec models, tokenizer.json, download
internal/host/          multi-tenant hosting, one base per subdomain
internal/setup/         MCP configuration and memory rules for Claude and Cursor
```

The SQLite driver (ncruces/go-sqlite3, pure Go, FTS5 enabled) is isolated in `internal/kb/driver.go`.

`go test ./...` covers: local embeddings (tokens and vectors identical to the reference library on six tokenizers, two of them SentencePiece-style produced by the official tool; download); int8 compression (error and recall measured against full precision); memories that replace others (explicit, detected by a model, history given to `ask`, invalid cases, index migration); local abstention (no model call when nothing is relevant); the entry format and path safety; accent-insensitive and hybrid search (meaning only, words and meaning, filters, updates, embedding service failure); the agent's full flow (merge, duplicate, question, new entry) against a fake LLM; written answers (citations, no answer, model failure); MCP tools including the untrusted-content notice; `kb setup` (other settings kept, backups, idempotence, unreadable files untouched, dry run); isolation between hosted customers (entries, tokens, hijacked subdomains, keys, concurrent access); the HNSW index (recall on clustered data including a hard case and with filters; switch-over, incremental updates, reload, compaction, corrupted graph, under `-race`); and encryption (nothing readable on disk, base closed without the right identity, tampered file or index page detected, migration, sharing, rotation including interrupted, export).

## Current limits

- The CLI messages and the web UI are in French; MCP tools, server instructions and this README are in English. Translating the CLI and UI is planned.
- The local model is static and ignores word order. A pure-Go transformer model (better, but about 100 times slower per text) is still to be evaluated.
- The local abstention threshold (`KB_MIN_SIMILARITY`) depends on the embedding model and has not been calibrated on real data for each model yet.
- Without embeddings there is no stemming: "cancel" does not find "cancellation". The `aliases` written by the agent make up for part of it.
- An entry has a single vector: very long entries are truncated to 6,000 characters for meaning (keyword search covers all of the text). `ask` gives the model 8 entries of up to 4,000 characters each: long notes are not split into passages.
- Two proposals from the same analysis are not compared with each other, only with published entries.
- One token per base, no user accounts or per-person rights. The token is stored in plaintext in `kb.json` (mode 0600); storing its hash instead is planned.
- The UI renders simple Markdown (headings, lists, bold, italics, code, links); tables and images are not rendered.
- Agents cannot edit or delete a memory, only replace it; a human edits or deletes from the Files tab.
- The int8 dot product is plain Go without SIMD: it computes slower than float32 and only wins on memory read. SIMD kernels (`simd/archsimd`, experimental in Go 1.26) would make it several times faster.
- An HNSW graph is built by each process that needs it: if `kb serve` and `kb mcp` start together on a base that just crossed the threshold, both build it; the second save replaces the first, with no other effect.
- CI runs the tests on Linux and macOS; Windows binaries are built but the test suite is not yet run on Windows.

## License

[MIT](LICENSE).
