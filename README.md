# ScriptGrep

Open-source, compound full-text screenplay search engine for the [Internet Movie Script Database (IMSDb)](https://imsdb.com/all-scripts.html), built with a **Go** crawler/parser/enricher CLI and a **Server-Side Rendered (SSR) SvelteKit** frontend + API running on **Cloudflare Workers + D1 (SQLite FTS5) + R2**.

All screenplays are sourced from and link directly back to **[IMSDb](https://imsdb.com)**, with film metadata (directors, cast + character roles, studios, distributors, publishers, release years, IMDb IDs, and MPAA ratings) enriched via **Wikidata** (zero API key required) or optional **TMDB**.

---

## Architecture

```
  Go CLI (./bin/scriptgrep)
   ├─ crawl     → Polite concurrent IMSDb crawler + dialogue/action/scene block parser
   ├─ enrich    → Wikidata SPARQL (zero API key) + optional TMDB metadata enrichment
   └─ push-cf   → D1 bulk SQL batch import + R2 raw screenplay upload
                         │
        ┌────────────────┴────────────────┐
        ▼                                 ▼
  Cloudflare D1 (SQLite FTS5)      Cloudflare R2 ($0 egress)
  · scripts + normalized facets    · scripts/{id}.txt (full raw screenplays)
  · script_blocks + blocks_fts
        │                                 │
        └────────────────┬────────────────┘
                         ▼
         Cloudflare Workers (SvelteKit 2 + Svelte 5 SSR)
         · Server-rendered search & full screenplay reader
         · /api/search, /api/facets, /api/script/:id, /api/stats
```

### Why SvelteKit + Cloudflare Workers (vs. Laravel on Cloudflare)?
* **Cloudflare Workers** run V8 isolates (not PHP-FPM), so running Laravel on Cloudflare requires **Cloudflare Containers** (Docker + PHP + cold starts + active container billing + no native D1 driver).
* **SvelteKit (`@sveltejs/adapter-cloudflare`)** compiles directly to a Cloudflare Worker with native **D1** and **R2** bindings, real **edge SSR**, ~0 ms cold starts, and **$0–$5/mo flat** hosting cost even at millions of searches/month.

---

## Compound Query Syntax

Combine exact phrases, FTS5 boolean/proximity logic, movie metadata facets, and screenplay structure filters in a single search:

```text
# Exact phrase + director
director:"Stanley Kubrick" "HAL 9000"

# Actor + speaker character cue + phrase
actor:"Keanu Reeves" character:"MORPHEUS" "red pill"

# Lines spoken by an actor's character (resolved via cast credits)
spoken_by:"Heath Ledger" "prom"

# Boolean OR across companies + year range
(studio:"Miramax" OR distributor:"Warner Bros") year:1990..2005 "money"

# Proximity + dialogue-only + genre exclusion
NEAR("high" "school", 2) type:dialogue -genre:Horror

# Scene location heading + phrase
scene:"COFFEE SHOP" "coffee"

# Browse by publisher, director, studio, distributor, or decade
publisher:"DC Comics" director:"Christopher Nolan" year:2000s
```

Supported filter prefixes: `director:`, `actor:`, `writer:`, `producer:`, `person:`, `studio:`, `distributor:`, `publisher:`, `company:`, `genre:`, `title:`, `year:` (`1999`, `1990..2005`, `>=2010`, `1990s`), `rating:`, `character:`, `spoken_by:`, `scene:`, `type:` (`dialogue` | `action`), plus `-field:value` negation.

---

## Quick Start

### 1. Build the Go CLI

```bash
go build -o bin/scriptgrep ./cmd/scriptgrep
```

### 2. Crawl & Enrich IMSDb

```bash
# Crawl a small test batch (or omit --limit to crawl all ~1,295 scripts; fully resumable)
./bin/scriptgrep crawl --db imsdb.db --workers 6 --rate 4 --limit 50

# Enrich with directors, actors, studios, distributors, publishers, and release years via Wikidata
./bin/scriptgrep enrich --db imsdb.db

# Check local corpus stats
./bin/scriptgrep stats --db imsdb.db
```

### 3. Deploy to Cloudflare (Workers + D1 + R2)

```bash
cd web
bun install

# Initialize remote D1 schema
bunx wrangler d1 execute scriptgrep-db --remote --yes --file=schema.sql

# Build & deploy the SSR SvelteKit Worker
bun run build
bunx wrangler deploy
```

### 4. Push Crawled Data to Cloudflare D1 & R2

```bash
./bin/scriptgrep push-cf --db imsdb.db --d1 scriptgrep-db --r2 scriptgrep-raw --worker-dir web
```

---

## License

[MIT](LICENSE)
