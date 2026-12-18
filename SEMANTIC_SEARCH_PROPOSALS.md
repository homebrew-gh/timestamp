# Search by meaning: proposals

Status: **decided by Sam, 18 Dec 2026** (choices at the end). The normative mechanism is `SCHEMA.md` §11.10 and `INVARIANTS.md` rule 29; where this file and the spec differ, the spec wins.

## Why

Search today is strict whole-word FTS5 (`entries_fts`, default `unicode61` tokenizer). "farm" misses "farms", "farming" and "barn". Across years of diary entries and transcripts, people remember what something was *about*, not its exact words. A small local embedding model turns each passage into a list of numbers that sits close to passages with similar meaning, so "the farm" can find "helping Grandpa with the hay" even when no word matches.

Later, the same vectors give **related entries** ("more like this") and **themes** (groups of entries about the same thing). Naming a theme with a small LLM is a separate, later step and is out of scope here.

## Ground rules (not up for choice)

These follow from `SCHEMA.md` §0 and `INVARIANTS.md`, and the design keeps them:

1. **Optional.** With nothing configured, TimeStamp behaves exactly as today. Search falls back to words.
2. **Local only.** Text goes only to an embedding service the admin configured, through `internal/outbound` and the admin's local-host allowlist (§10.4), the same as `TRANSCRIBE_URL`. Errors show one fixed text: `"search by meaning unavailable"`.
3. **Derived data follows its source (rule 10, invariant 9).** A vector is scored only after the same visibility and token-scope filter that FTS uses (`visibleEntryWhere`). A hidden entry is never ranked, never counted and never named. `related` on a hidden entry is byte-identical to a missing one.
4. **Same exclusions as FTS.** Encrypted entries, fail-closed entries and drafts are never embedded. Shared copies are their own entries, embedded from their own text.
5. **Never in `archives/`, never exported.** Vectors belong to one model and are worthless in 30 years. Vectors can also be partly inverted back into text, so they are as private as the text: a hard delete removes them at once.

## Where it runs

**Proposal A (recommended): an OpenAI-compatible sidecar, `EMBED_URL`.**
The server calls `POST {EMBED_URL}/v1/embeddings` with `EMBED_MODEL`, exactly as transcription calls `TRANSCRIBE_URL`. That one interface already works with Ollama, the llama.cpp server, Hugging Face TEI, Infinity and LocalAI, so Sam can point it at an Ollama he already runs, and the Start9 package can ship a small optional container next to Speaches. The core binary stays pure Go, small and CGO-free (Principles 1, 2 and 6). Speaches is a speech server; I could not confirm that it serves embeddings, so plan on a second small container (llama.cpp server with a GGUF model is about 100 to 600 MB depending on the model).

**Proposal B: built into the binary.**
A pure-Go runner (`knights-analytics/hugot`'s native Go backend, or `goformer`) loads a small model from `/data/models/`. Nothing else to install, but it adds a large dependency and model files to the core, runs inference on the server's own CPU in the same process, and only suits small BERT-style models such as all-MiniLM-L6-v2. Could come later behind the same Go interface if a no-sidecar setup turns out to matter.

Either way the code sits behind one small interface (`Embed(ctx, texts []string) ([][]float32, error)` plus the model's id and dimension), so the choice can change later.

## Which model

TimeStamp should not hard-code a model, but the docs and Start9 package need a default. Current small models (figures are vendor or aggregator reports, not our own tests):

| Model | Size | Notes |
|---|---|---|
| nomic-embed-text v1.5 | 137M params, ~270 MB | Apache-2.0, 8K context, Ollama-ready, fast on CPU. Needs `search_query:` / `search_document:` prefixes |
| Qwen3-Embedding-0.6B | ~1.2 GB | Apache-2.0, stronger quality, multilingual, Ollama-ready. Heavier on a home server |
| EmbeddingGemma-300M | ~600 MB | Multilingual, 2K context. Gemma licence terms, not Apache |
| jina-embeddings-v5-text-nano / small | 239M / 677M | Best reported small-model scores; check licence before bundling |
| all-MiniLM-L6-v2 | 22M, ~90 MB | Tiny and fast, but English-only, 256-token limit and dated |

**Recommendation:** default to **nomic-embed-text v1.5** for the Start9 package (CPU-friendly, Apache-2.0, long context for transcripts), with Qwen3-Embedding-0.6B documented as the "better hardware" choice. Before locking it, run a quick check on Sam's own entries: ten real queries, does the right entry come back in the top five.

Per-model settings the server needs: query and document prefixes, and dimension. TimeStamp keeps a small built-in table for known models and lets the admin override (`EMBED_QUERY_PREFIX`, `EMBED_DOC_PREFIX`).

## What gets embedded

- **Text:** title, body (plain text of rich bodies, as for FTS, §11.8), caption, tags, location label, and transcript text (corrections win, §11.1).
- **Not** world context (`world_text`): every entry of the same day would look alike.
- **Chunks:** long text is split into passages of about 200 words with a small overlap, on paragraph and sentence boundaries where possible. An entry's score for a query is its best passage. Chunking is deterministic, so the same text always gives the same chunks.

## How vectors are stored and kept in sync

The tension: invariant 2 says live == rebuilt, and invariant 25 says derived results live on disk so a rebuild needs no jobs re-run. Re-embedding a whole archive after every `reindex` would be slow, but putting vectors in `archives/` breaks ground rule 5.

**Proposal (recommended): split the part that is disk-derived from the part that is a cache.**

1. **`entry_chunks` in the main database (disk-derived).** One row per passage: `entry_id`, `archive_id`, `chunk_no`, `text_sha256`. It is computed only from the entry's files, so `reindex` rebuilds it identically and live == rebuilt holds with no model involved.
2. **A content-addressed vector cache, `/data/index/embeddings.db` (disposable).** A separate SQLite file keyed by `(model_id, text_sha256)` holding the vector (float32, or int8 to save space). Because it is keyed by the text's hash, it can never be stale: changed text has a new hash and simply misses. `reindex` doesn't touch it, so a rebuild keeps every vector it already had. Losing it costs only time. It is outside `archives/`, not in exports and not in the nightly backup.
3. **An `embed` job** (§ jobs table; `dedupe_key = embed:<entry id>`) runs after an entry is created, revised, shared or transcribed, and at startup for any chunk with no vector for the current model. It sends chunks in small batches.
4. **Cleanup:** a hard delete removes that entry's vectors in the same request; the `cleanup` job removes cache rows no `entry_chunks` row points at.
5. **Changing the model** just means new keys. The backfill job fills them in the background; until it finishes, search by meaning covers the entries done so far and the response says it is still indexing.

**Searching:** load the current model's vectors for the archive into memory (cached, invalidated on change), filter to the caller's visible entries with the same SQL as FTS, and score by cosine similarity. A family archive of 10,000 entries is roughly 20,000 passages, about 60 MB at 768 float32 dimensions, scanned in tens of milliseconds. `sqlite-vec` needs a C extension that pure-Go `modernc.org/sqlite` can't load, so brute force is the plan; revisit only if an archive gets big enough to need it.

## How it blends with full-text

- Run both: FTS over the visible entries, and vector similarity over the visible entries. Take the top 100 from each.
- Merge with **reciprocal rank fusion** (score = Σ 1 / (60 + rank)). It needs no tuning, and an exact word match still lands near the top.
- Drop vector-only hits below a similarity floor, so a query with no real match returns little rather than "nearest anything".

**A cheap win that needs no model:** switch `entries_fts` to the `porter unicode61` tokenizer, so "farm" matches "farms" and "farming". It is one migration that recreates the FTS table and re-fills it from `entries`. It helps everyone, including servers with no embedding service, and could land on its own first.

## API shape

- `GET /api/v1/archives/{slug}/entries?q=...&match=words|meaning|both`
  - Default `both` when `EMBED_URL` is set, `words` otherwise. `meaning` with no service configured answers `words` results and says so.
  - With `q`, results are ordered by relevance (`sort=relevance`, the default with `q`) or by date (`sort=date`, today's behaviour). Relevance results are capped at 200 and page with an opaque offset cursor.
  - The response adds `"search": { "match": "both", "meaning": "ready" | "indexing" | "off" }`. No counts, since an archive-wide count would hint at private entries.
- `GET /api/v1/archives/{slug}/entries/{id}/related?limit=10` — entries nearest in meaning to this one, among those the caller can see, leaving out the entry itself and its shared copy or source.
- MCP `search` (Phase 4) gets the same `match` argument; `related` becomes a tool too.
- Both routes go into `docs/openapi.json` and the route sweeps (auth class, hidden == missing).

## Themes (later, noted so the design leaves room)

Cluster each viewer's visible vectors (for example k-means over entry vectors) to suggest themes. Clusters must be computed per viewer's visible set, never shared across people, or a theme's size would leak private entries. Naming a theme with a small local LLM is a separate bolt-on.

## Tests to write first (once chosen)

- Hidden entries are never returned or ranked by `match=meaning|both` or `related`, for every visibility and token scope (extend the privacy sweep).
- Encrypted, fail-closed and draft content never reaches the embedding service (a fake sidecar records every text it receives).
- live == rebuilt still holds with `entry_chunks`; `reindex` keeps the vector cache and queues nothing for text it already has.
- Hard delete removes the entry's vectors in the same request.
- With no `EMBED_URL`, or the service down, search returns word results with `meaning: "off"` and the fixed error text, never a 5xx.
- Porter stemming: "farm" finds "farms" and "farming" (FTS only).

## Sam's decisions (18 Dec 2026)

1. **Where it runs:** a small optional container that TimeStamp calls over `EMBED_URL` (Proposal A). "Most people wouldn't care what model runs as long as the semantic search works." The Start9 package ships it next to Speaches.
2. **Model:** nomic-embed-text v1.5 as the free default for now, upgraded as models get smaller and better. The cache is keyed by model, so an upgrade just re-embeds in the background.
3. **Storage:** left to Claude. Chosen: the vector cache holds both the vectors and which passages each entry has, all in `/data/index/embeddings.db`, keyed by text hash. The main database gains nothing, so live == rebuilt is untouched (simpler than the `entry_chunks` table first proposed).
4. **Timing:** search by meaning is built now. Stemming goes in with it, because it sharpens the words half of the blend.
