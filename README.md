# kblite : SQLite for AI memories

[![CI](https://github.com/rateau/kblite/actions/workflows/ci.yml/badge.svg)](https://github.com/rateau/kblite/actions/workflows/ci.yml)
![License: MIT](https://img.shields.io/badge/license-MIT-64748b)

A knowledge base and long-term memory for humans and AI agents, in a single binary.

Your notes live as Markdown files you own. Claude, Cursor or any MCP client can search them, answer from them with sources, and remember new facts on their own.

- **Answers with sources**, or "not in the base" instead of a made-up answer.
- **Memory that tracks change**: a new fact replaces the old one, which stays as history.
- **Hybrid search**: keywords and meaning, in any language. Embeddings can run inside the binary, no API key needed.
- **Curation agent**: turns tickets and notes into entries, catches duplicates, waits for your approval.
- **CLI, REST API and MCP server.** No UI: [memor.to](https://memor.to) is the hosted app built on kblite.
- **Optional encryption at rest**, post-quantum.
- **Multi-tenant hosting**: one isolated base per customer.

Pure Go, no cgo, runs on Linux, macOS and Windows.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/rateau/kblite/main/install.sh | sh
```

Windows: `irm https://raw.githubusercontent.com/rateau/kblite/main/install.ps1 | iex`

Or build from source with Go 1.26+:

```sh
git clone https://github.com/rateau/kblite && cd kblite
go mod tidy && CGO_ENABLED=0 go build -o kb ./cmd/kb
```

## Quick start

```sh
mkdir my-kb && cd my-kb
kb init            # create a base (kb init -encrypt for an encrypted one)
kb model pull      # optional: local embeddings, no API key
kb setup           # connect it to Claude Desktop, Claude Code and Cursor
kb doctor          # check that everything works
kb serve           # REST API and MCP over HTTP on http://127.0.0.1:8080
```

Then talk to your assistant: *"Remember that Orion runs on port 9443."*, *"Which port does Orion use?"*

## Configure

Edit `kb.json`, created by `kb init`:

```json
{
  "llm":   { "base_url": "", "api_key": "", "model": "" },
  "embed": { "model": "local" }
}
```

- `llm`: any OpenAI-compatible API you choose (a local server, Mistral, vLLM, OpenAI…). Powers the agent and written answers. `base_url` is required as soon as `model` is set: kblite never falls back to a public endpoint. Set `llm.base_url` or `KB_LLM_BASE_URL`. Older bases that still store the previous public default are migrated on open unless `allow_public_llm` is true or `KB_ALLOW_PUBLIC_LLM=1`.
- `embed`: `"local"` after `kb model pull`, or an API model name (then `embed.base_url` or the LLM URL is required).
- Environment variables override the file: `KB_LLM_BASE_URL`, `KB_LLM_API_KEY`, `KB_LLM_MODEL`, `KB_EMBED_MODEL`, `KB_TOKEN`…

Without any model, keyword search and manual editing still work.

`kb analyze` groups entries with one rule: by meaning when at least 4 entries have embedding vectors and those vectors cover at least 90% of published entries, otherwise by the first tag. The CLI prints which branch ran and why. Analyze reuses stored vectors and does not call the embedder when nothing is missing.

## Use

```sh
kb ask "How do I cancel my subscription?"     # best answer with sources
kb search cancel subscription                 # matching entries
kb remember "Orion now runs on port 9443"     # save a fact
kb add ticket.txt                             # let the agent draft entries
kb inbox                                      # review the agent's proposals
```

Entries are Markdown files in `docs/`:

```markdown
---
title: How do I cancel my subscription?
aliases: [end my contract]
tags: [billing]
---

From the customer area, with one month's notice.
```

Run `kb help` for all commands.

## MCP tools

`ask`, `search`, `get`, `list`, `remember`, `propose`, `topics`, `gaps`.

`kb setup` writes the config for you. By hand:

```json
{ "mcpServers": { "kblite": { "command": "/path/to/kb", "args": ["-root", "/path/to/my-kb", "mcp"] } } }
```

`kb serve` also exposes MCP over HTTP on `/mcp`.

## Encryption

`kb init -encrypt` for a new base, `kb encrypt` for an existing one. Files and index are encrypted at rest, and keys are wrapped with ML-KEM-768 + X25519. Your identity file is created in your config folder (`~/.config/kb/identity.key` on Linux): back it up, without it the base is lost. Manage access with `kb keys`.

## Hosting

```sh
kb host create -dir /srv/kblite -domain example.com   # prints the URL and token
kb host serve  -dir /srv/kblite -domain example.com
```

Each customer gets their own subdomain, folder, index, token and encryption key.

## Limits

- CLI messages are in French for now.
- The local embedding model is fast but less accurate than API models.
- One token per base, no user accounts.

## License

[MIT](LICENSE)
