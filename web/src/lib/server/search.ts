import type { D1Database, R2Bucket } from '@cloudflare/workers-types';
import type {
	BlockOccurrence,
	CorpusStats,
	FacetCount,
	ScriptDetail,
	ScriptSearchResult,
	SearchFilters,
	SearchResponse
} from '$lib/types';
import { compileMovieFieldSql, parseCompoundQuery, type FieldName } from './query';

function splitCsv(val: string | null | undefined): string[] {
	if (!val) return [];
	// Avoid splitting corporate/name suffixes like ", Inc.", ", LLC", ", Ltd.", ", Jr."
	return val
		.split(/,\s*(?!(?:Inc\.?|LLC\.?|Ltd\.?|L\.?L\.?C\.?|Corp\.?|Co\.?|Jr\.?|Sr\.?|II|III)\b)/i)
		.map((s) => s.trim())
		.filter(Boolean);
}

function escapeHtml(s: string): string {
	return s
		.replace(/&/g, '&amp;')
		.replace(/</g, '&lt;')
		.replace(/>/g, '&gt;')
		.replace(/"/g, '&quot;')
		.replace(/'/g, '&#39;');
}

function buildSnippetHtml(rawSnippet: string): string {
	// D1 FTS5 snippet() uses sentinel tokens \u0001 and \u0002 so we safely escape HTML first.
	const collapsed = rawSnippet.replace(/\s+/g, ' ').trim();
	return escapeHtml(collapsed).replace(/\u0001/g, '<mark>').replace(/\u0002/g, '</mark>');
}

export function extractFiltersFromUrl(url: URL): SearchFilters {
	const get = (k: string) => (url.searchParams.get(k) ?? '').trim();
	const rawMode = get('mode');
	const mode: SearchFilters['mode'] =
		rawMode === 'phrase' || rawMode === 'fts' ? rawMode : 'smart';
	const rawSort = get('sort');
	const sort: SearchFilters['sort'] =
		rawSort === 'relevance' || rawSort === 'year' || rawSort === 'title' ? rawSort : 'matches';
	const rawType = get('type').toLowerCase();
	const type: SearchFilters['type'] =
		rawType === 'dialogue' || rawType === 'action' ? rawType : '';

	return {
		q: get('q'),
		mode,
		sort,
		director: get('director'),
		actor: get('actor'),
		writer: get('writer'),
		producer: get('producer'),
		studio: get('studio'),
		distributor: get('distributor'),
		publisher: get('publisher'),
		company: get('company'),
		genre: get('genre'),
		title: get('title'),
		year: get('year'),
		rating: get('rating'),
		character: get('character'),
		spoken_by: get('spoken_by'),
		scene: get('scene'),
		type
	};
}

export function hasAnySearchCriteria(f: SearchFilters): boolean {
	return Boolean(
		f.q ||
			f.director ||
			f.actor ||
			f.writer ||
			f.producer ||
			f.studio ||
			f.distributor ||
			f.publisher ||
			f.company ||
			f.genre ||
			f.title ||
			f.year ||
			f.rating ||
			f.character ||
			f.spoken_by ||
			f.scene ||
			f.type
	);
}

async function resolveSpokenBySql(
	db: D1Database,
	actors: string[]
): Promise<{ clauses: string[]; params: (string | number)[] }> {
	const clauses: string[] = [];
	const params: (string | number)[] = [];
	for (const actorQ of actors) {
		const res = await db
			.prepare(
				`SELECT mc.script_id, mc.character_name
				 FROM movie_credits mc
				 JOIN people p ON p.id = mc.person_id
				 WHERE mc.role = 'actor' AND LOWER(p.name) LIKE ?
				 LIMIT 200`
			)
			.bind(`%${actorQ.toLowerCase()}%`)
			.all<{ script_id: number; character_name: string }>();

		const rows = res.results ?? [];
		if (rows.length === 0) {
			clauses.push('1 = 0');
			continue;
		}
		const pairConds: string[] = [];
		for (const r of rows) {
			const tokens = (r.character_name || '')
				.match(/[A-Za-z0-9']+/g)
				?.filter((t) => t.length >= 3) ?? [];
			if (tokens.length > 0) {
				const tokenOrs = tokens.map(() => 'LOWER(b.character_name) LIKE ?').join(' OR ');
				pairConds.push(`(b.script_id = ? AND (${tokenOrs}))`);
				params.push(r.script_id, ...tokens.map((t) => `%${t.toLowerCase()}%`));
			} else {
				pairConds.push('(b.script_id = ?)');
				params.push(r.script_id);
			}
		}
		clauses.push(`(${pairConds.join(' OR ')})`);
		clauses.push(`b.block_type = 'dialogue'`);
	}
	return { clauses, params };
}

export async function searchScripts(
	db: D1Database,
	filters: SearchFilters,
	limit = 50,
	offset = 0
): Promise<SearchResponse> {
	const t0 = performance.now();
	const cappedLimit = Math.min(Math.max(limit, 1), 100);
	const safeOffset = Math.max(offset, 0);

	const whereSql: string[] = ["s.status = 'ok'"];
	const whereParams: (string | number)[] = [];

	const explicitPairs: Array<[FieldName, string]> = [
		['director', filters.director],
		['actor', filters.actor],
		['writer', filters.writer],
		['producer', filters.producer],
		['studio', filters.studio],
		['distributor', filters.distributor],
		['publisher', filters.publisher],
		['company', filters.company],
		['genre', filters.genre],
		['title', filters.title],
		['year', filters.year],
		['rating', filters.rating]
	];
	for (const [fname, val] of explicitPairs) {
		if (val) {
			const compiled = compileMovieFieldSql(fname, val, false);
			whereSql.push(compiled.sql);
			whereParams.push(...compiled.params);
		}
	}

	const pq = parseCompoundQuery(filters.mode === 'smart' ? filters.q : '');
	if (filters.mode === 'smart') {
		whereSql.push(...pq.movieWhereSql);
		whereParams.push(...pq.movieWhereParams);
	} else if (filters.mode === 'phrase' && filters.q) {
		pq.ftsExpr = `"${filters.q.replace(/"/g, '""')}"`;
	} else if (filters.mode === 'fts' && filters.q) {
		pq.ftsExpr = filters.q;
	}

	if (filters.character) pq.characters.push({ value: filters.character, negated: false });
	if (filters.spoken_by) pq.spokenByActors.push(filters.spoken_by);
	if (filters.scene) pq.scenes.push({ value: filters.scene, negated: false });
	if (filters.type) pq.blockType = filters.type;

	const usesBlocks = Boolean(
		pq.ftsExpr || pq.characters.length || pq.spokenByActors.length || pq.scenes.length || pq.blockType
	);

	const scriptCols = `
		s.id, s.title, s.release_year, s.mpaa_rating, s.script_date,
		s.directors, s.writers, s.actors, s.studios, s.distributors,
		s.publishers, s.genres, s.imdb_id, s.detail_url, s.script_url, s.word_count
	`;

	let results: ScriptSearchResult[] = [];

	if (usesBlocks) {
		const bWhere: string[] = ["s.status = 'ok'"];
		const bParams: (string | number)[] = [];

		// Pre-resolve movie-level facets (director, actor, studio, distributor, year, etc.) first.
		// When a common word like "time" is paired with director:"Christopher Nolan", resolving the
		// ~7 matching script IDs first avoids running correlated EXISTS subqueries across 35,000+ FTS hits!
		if (whereSql.length > 1) {
			const idRes = await db
				.prepare(`SELECT s.id FROM scripts s WHERE ${whereSql.join(' AND ')}`)
				.bind(...whereParams)
				.all<{ id: number }>();
			const matchingIds = (idRes.results ?? []).map((r) => r.id);
			if (matchingIds.length === 0) {
				return {
					query: filters.q,
					mode: filters.mode,
					fts_expr: pq.ftsExpr,
					used_blocks: true,
					elapsed_ms: Math.round((performance.now() - t0) * 100) / 100,
					total_matching_scripts: 0,
					total_occurrences: 0,
					results: []
				};
			}
			if (matchingIds.length <= 200) {
				bWhere.push(`b.script_id IN (${matchingIds.map(() => '?').join(',')})`);
				bParams.push(...matchingIds);
			} else {
				bWhere.push(...whereSql.slice(1));
				bParams.push(...whereParams);
			}
		}

		for (const ch of pq.characters) {
			const op = ch.negated ? 'NOT LIKE' : 'LIKE';
			bWhere.push(`LOWER(b.character_name) ${op} ?`);
			bParams.push(`%${ch.value.toLowerCase()}%`);
			if (!ch.negated) bWhere.push(`b.block_type = 'dialogue'`);
		}
		if (pq.spokenByActors.length > 0) {
			const resolved = await resolveSpokenBySql(db, pq.spokenByActors);
			bWhere.push(...resolved.clauses);
			bParams.push(...resolved.params);
		}
		for (const sc of pq.scenes) {
			const op = sc.negated ? 'NOT LIKE' : 'LIKE';
			bWhere.push(`LOWER(b.scene_heading) ${op} ?`);
			bParams.push(`%${sc.value.toLowerCase()}%`);
		}
		if (pq.blockType) {
			bWhere.push(`b.block_type = ?`);
			bParams.push(pq.blockType);
		}

		type BlockRow = {
			id: number;
			title: string;
			release_year: number | null;
			mpaa_rating: string;
			script_date: string;
			directors: string;
			writers: string;
			actors: string;
			studios: string;
			distributors: string;
			publishers: string;
			genres: string;
			imdb_id: string;
			detail_url: string;
			script_url: string;
			word_count: number;
			block_id: number;
			line_start: number;
			line_end: number;
			scene_heading: string;
			character_name: string;
			block_type: string;
			block_text: string;
			snip: string;
			score: number;
		};

		let rows: BlockRow[] = [];
		// Build a combined FTS5 MATCH expression using character_name/scene_heading when no text query is given,
		// so character:"MORPHEUS" or scene:"INT. BAR" hit the FTS5 inverted index directly (fast even without idx_blocks_char!).
		const ftsParts: string[] = [];
		if (pq.ftsExpr) {
			ftsParts.push(filters.mode === 'fts' ? pq.ftsExpr : `text : (${pq.ftsExpr})`);
		}
		for (const ch of pq.characters) {
			if (!ch.negated && ch.value.trim()) {
				ftsParts.push(`character_name : "${ch.value.replace(/"/g, '""')}"`);
			}
		}
		for (const sc of pq.scenes) {
			if (!sc.negated && sc.value.trim()) {
				ftsParts.push(`scene_heading : "${sc.value.replace(/"/g, '""')}"`);
			}
		}

		if (ftsParts.length > 0) {
			const ftsQuery = ftsParts.join(' AND ');
			const sql = `
				SELECT ${scriptCols},
				       b.id AS block_id, b.line_start, b.line_end, b.scene_heading,
				       b.character_name, b.block_type, b.text AS block_text,
				       snippet(blocks_fts, 2, char(1), char(2), ' ... ', 24) AS snip,
				       bm25(blocks_fts, 2.0, 2.0, 1.0) AS score
				FROM blocks_fts
				JOIN script_blocks b ON b.id = blocks_fts.rowid
				JOIN scripts s       ON s.id = b.script_id
				WHERE blocks_fts MATCH ?
				  AND ${bWhere.join(' AND ')}
				ORDER BY score ASC
				LIMIT 1500
			`;
			const res = await db.prepare(sql).bind(ftsQuery, ...bParams).all<BlockRow>();
			rows = res.results ?? [];
		} else {
			const sql = `
				SELECT ${scriptCols},
				       b.id AS block_id, b.line_start, b.line_end, b.scene_heading,
				       b.character_name, b.block_type, b.text AS block_text,
				       substr(b.text, 1, 240) AS snip,
				       0.0 AS score
				FROM script_blocks b
				JOIN scripts s ON s.id = b.script_id
				WHERE ${bWhere.join(' AND ')}
				ORDER BY s.title ASC, b.block_index ASC
				LIMIT 1500
			`;
			const res = await db.prepare(sql).bind(...bParams).all<BlockRow>();
			rows = res.results ?? [];
		}

		const grouped = new Map<
			number,
			{ row: BlockRow; bestScore: number; hits: number; occurrences: BlockOccurrence[] }
		>();

		for (const r of rows) {
			let entry = grouped.get(r.id);
			if (!entry) {
				entry = { row: r, bestScore: r.score, hits: 0, occurrences: [] };
				grouped.set(r.id, entry);
			}
			entry.bestScore = Math.min(entry.bestScore, r.score);
			entry.hits += 1;
			if (entry.occurrences.length < 5) {
				entry.occurrences.push({
					block_id: r.block_id,
					line_start: r.line_start,
					line_end: r.line_end,
					scene: r.scene_heading,
					speaker: r.character_name,
					block_type: r.block_type,
					excerpt: r.block_text.replace(/\s+/g, ' ').trim().slice(0, 260),
					snippet_html: buildSnippetHtml(r.snip || r.block_text.slice(0, 240))
				});
			}
		}

		const items = Array.from(grouped.values());
		if (filters.sort === 'matches') {
			items.sort((a, b) => b.hits - a.hits || a.bestScore - b.bestScore || a.row.title.localeCompare(b.row.title));
		} else if (filters.sort === 'year') {
			items.sort(
				(a, b) =>
					(b.row.release_year ?? 0) - (a.row.release_year ?? 0) ||
					b.hits - a.hits ||
					a.row.title.localeCompare(b.row.title)
			);
		} else if (filters.sort === 'title') {
			items.sort((a, b) => a.row.title.localeCompare(b.row.title));
		} else {
			items.sort((a, b) => a.bestScore - b.bestScore || b.hits - a.hits);
		}

		results = items.map(({ row: r, hits, occurrences }) => ({
			id: r.id,
			title: r.title,
			release_year: r.release_year,
			mpaa_rating: r.mpaa_rating,
			script_date: r.script_date,
			directors: splitCsv(r.directors),
			writers: splitCsv(r.writers),
			actors: splitCsv(r.actors),
			studios: splitCsv(r.studios),
			distributors: splitCsv(r.distributors),
			publishers: splitCsv(r.publishers),
			genres: splitCsv(r.genres),
			imdb_id: r.imdb_id,
			detail_url: r.detail_url,
			script_url: r.script_url,
			word_count: r.word_count,
			match_count: hits,
			occurrences
		}));
	} else {
		// Metadata-only faceted browsing (e.g. director:"Stanley Kubrick" or studio:"Touchstone")
		const orderSql =
			filters.sort === 'title'
				? 's.title ASC'
				: 'COALESCE(s.release_year, 0) DESC, s.title ASC';
		const sql = `
			SELECT ${scriptCols}
			FROM scripts s
			WHERE ${whereSql.join(' AND ')}
			ORDER BY ${orderSql}
			LIMIT 250
		`;
		type ScriptRow = {
			id: number;
			title: string;
			release_year: number | null;
			mpaa_rating: string;
			script_date: string;
			directors: string;
			writers: string;
			actors: string;
			studios: string;
			distributors: string;
			publishers: string;
			genres: string;
			imdb_id: string;
			detail_url: string;
			script_url: string;
			word_count: number;
		};
		const res = await db.prepare(sql).bind(...whereParams).all<ScriptRow>();
		results = (res.results ?? []).map((r) => ({
			id: r.id,
			title: r.title,
			release_year: r.release_year,
			mpaa_rating: r.mpaa_rating,
			script_date: r.script_date,
			directors: splitCsv(r.directors),
			writers: splitCsv(r.writers),
			actors: splitCsv(r.actors),
			studios: splitCsv(r.studios),
			distributors: splitCsv(r.distributors),
			publishers: splitCsv(r.publishers),
			genres: splitCsv(r.genres),
			imdb_id: r.imdb_id,
			detail_url: r.detail_url,
			script_url: r.script_url,
			word_count: r.word_count,
			match_count: 1,
			occurrences: []
		}));
	}

	const totalMatching = results.length;
	const totalOccurrences = results.reduce((acc, r) => acc + r.match_count, 0);
	const paged = results.slice(safeOffset, safeOffset + cappedLimit);

	return {
		query: filters.q,
		mode: filters.mode,
		fts_expr: pq.ftsExpr,
		used_blocks: usesBlocks,
		elapsed_ms: Math.round((performance.now() - t0) * 100) / 100,
		total_matching_scripts: totalMatching,
		total_occurrences: totalOccurrences,
		results: paged
	};
}

export async function getCorpusStats(db: D1Database): Promise<CorpusStats> {
	const [totals, blocksRow, genres, directors, actors, studios, distributors, publishers] =
		await Promise.all([
			db
				.prepare(
					`SELECT
						COUNT(*) AS indexed_scripts,
						SUM(CASE WHEN enriched_at != '' THEN 1 ELSE 0 END) AS enriched_scripts,
						COALESCE(SUM(word_count), 0) AS total_words,
						MIN(release_year) AS year_min,
						MAX(release_year) AS year_max
					 FROM scripts WHERE status = 'ok'`
				)
				.first<{
					indexed_scripts: number;
					enriched_scripts: number;
					total_words: number;
					year_min: number | null;
					year_max: number | null;
				}>(),
			db.prepare(`SELECT COUNT(*) AS cnt FROM script_blocks`).first<{ cnt: number }>(),
			db
				.prepare(
					`SELECT g.name, COUNT(DISTINCT mg.script_id) AS count
					 FROM movie_genres mg JOIN genres g ON g.id = mg.genre_id
					 JOIN scripts s ON s.id = mg.script_id AND s.status = 'ok'
					 GROUP BY g.id ORDER BY count DESC, g.name ASC LIMIT 30`
				)
				.all<FacetCount>(),
			topPeople(db, 'director', 25),
			topPeople(db, 'actor', 25),
			topCompanies(db, 'studio', 25),
			topCompanies(db, 'distributor', 25),
			topCompanies(db, 'publisher', 25)
		]);

	return {
		indexed_scripts: totals?.indexed_scripts ?? 0,
		enriched_scripts: totals?.enriched_scripts ?? 0,
		total_blocks: blocksRow?.cnt ?? 0,
		total_words: totals?.total_words ?? 0,
		year_min: totals?.year_min ?? null,
		year_max: totals?.year_max ?? null,
		genres: genres.results ?? [],
		top_directors: directors,
		top_actors: actors,
		top_studios: studios,
		top_distributors: distributors,
		top_publishers: publishers
	};
}

async function topPeople(db: D1Database, role: string, limit: number): Promise<FacetCount[]> {
	const res = await db
		.prepare(
			`SELECT p.name, COUNT(DISTINCT mc.script_id) AS count
			 FROM movie_credits mc JOIN people p ON p.id = mc.person_id
			 JOIN scripts s ON s.id = mc.script_id AND s.status = 'ok'
			 WHERE mc.role = ?
			 GROUP BY p.id ORDER BY count DESC, p.name ASC LIMIT ?`
		)
		.bind(role, limit)
		.all<FacetCount>();
	return res.results ?? [];
}

async function topCompanies(db: D1Database, role: string, limit: number): Promise<FacetCount[]> {
	const res = await db
		.prepare(
			`SELECT c.name, COUNT(DISTINCT mc.script_id) AS count
			 FROM movie_companies mc JOIN companies c ON c.id = mc.company_id
			 JOIN scripts s ON s.id = mc.script_id AND s.status = 'ok'
			 WHERE mc.role = ?
			 GROUP BY c.id ORDER BY count DESC, c.name ASC LIMIT ?`
		)
		.bind(role, limit)
		.all<FacetCount>();
	return res.results ?? [];
}

export async function getFacetSuggestions(
	db: D1Database,
	type: string,
	q: string,
	limit = 15
): Promise<FacetCount[]> {
	const lim = Math.min(Math.max(limit, 1), 50);
	const like = `%${q.trim().toLowerCase()}%`;

	if (type === 'director' || type === 'actor' || type === 'writer' || type === 'producer') {
		const res = await db
			.prepare(
				`SELECT p.name, COUNT(DISTINCT mc.script_id) AS count
				 FROM movie_credits mc JOIN people p ON p.id = mc.person_id
				 JOIN scripts s ON s.id = mc.script_id AND s.status = 'ok'
				 WHERE mc.role = ? AND LOWER(p.name) LIKE ?
				 GROUP BY p.id ORDER BY count DESC, p.name ASC LIMIT ?`
			)
			.bind(type, like, lim)
			.all<FacetCount>();
		return res.results ?? [];
	}

	if (type === 'studio' || type === 'distributor' || type === 'publisher') {
		const res = await db
			.prepare(
				`SELECT c.name, COUNT(DISTINCT mc.script_id) AS count
				 FROM movie_companies mc JOIN companies c ON c.id = mc.company_id
				 JOIN scripts s ON s.id = mc.script_id AND s.status = 'ok'
				 WHERE mc.role = ? AND LOWER(c.name) LIKE ?
				 GROUP BY c.id ORDER BY count DESC, c.name ASC LIMIT ?`
			)
			.bind(type, like, lim)
			.all<FacetCount>();
		return res.results ?? [];
	}

	if (type === 'company') {
		const res = await db
			.prepare(
				`SELECT c.name, COUNT(DISTINCT mc.script_id) AS count
				 FROM movie_companies mc JOIN companies c ON c.id = mc.company_id
				 JOIN scripts s ON s.id = mc.script_id AND s.status = 'ok'
				 WHERE LOWER(c.name) LIKE ?
				 GROUP BY c.id ORDER BY count DESC, c.name ASC LIMIT ?`
			)
			.bind(like, lim)
			.all<FacetCount>();
		return res.results ?? [];
	}

	if (type === 'genre') {
		const res = await db
			.prepare(
				`SELECT g.name, COUNT(DISTINCT mg.script_id) AS count
				 FROM movie_genres mg JOIN genres g ON g.id = mg.genre_id
				 JOIN scripts s ON s.id = mg.script_id AND s.status = 'ok'
				 WHERE LOWER(g.name) LIKE ?
				 GROUP BY g.id ORDER BY count DESC, g.name ASC LIMIT ?`
			)
			.bind(like, lim)
			.all<FacetCount>();
		return res.results ?? [];
	}

	return [];
}

export async function getScriptDetail(
	db: D1Database,
	bucket: R2Bucket | undefined,
	scriptId: number
): Promise<ScriptDetail | null> {
	const row = await db
		.prepare(
			`SELECT id, title, release_year, runtime_minutes, mpaa_rating, draft_info, script_date,
			        directors, writers, producers, studios, distributors, publishers, genres,
			        imdb_id, detail_url, script_url, word_count
			 FROM scripts WHERE id = ? AND status = 'ok'`
		)
		.bind(scriptId)
		.first<{
			id: number;
			title: string;
			release_year: number | null;
			runtime_minutes: number | null;
			mpaa_rating: string;
			draft_info: string;
			script_date: string;
			directors: string;
			writers: string;
			producers: string;
			studios: string;
			distributors: string;
			publishers: string;
			genres: string;
			imdb_id: string;
			detail_url: string;
			script_url: string;
			word_count: number;
		}>();

	if (!row) return null;

	const castRes = await db
		.prepare(
			`SELECT p.name, mc.character_name AS character
			 FROM movie_credits mc JOIN people p ON p.id = mc.person_id
			 WHERE mc.script_id = ? AND mc.role = 'actor'
			 ORDER BY mc.billing_order ASC, p.name ASC
			 LIMIT 40`
		)
		.bind(scriptId)
		.all<{ name: string; character: string }>();

	// Fetch raw screenplay text from R2 (0 egress!), falling back to reconstructing from script_blocks
	let scriptText = '';
	if (bucket) {
		const obj = await bucket.get(`scripts/${scriptId}.txt`);
		if (obj) {
			scriptText = await obj.text();
		}
	}
	if (!scriptText) {
		const blkRes = await db
			.prepare(
				`SELECT block_type, character_name, text FROM script_blocks
				 WHERE script_id = ? ORDER BY block_index ASC`
			)
			.bind(scriptId)
			.all<{ block_type: string; character_name: string; text: string }>();
		scriptText = (blkRes.results ?? [])
			.map((b) => (b.block_type === 'dialogue' && b.character_name ? `${b.character_name}\n${b.text}` : b.text))
			.join('\n\n');
	}

	return {
		id: row.id,
		title: row.title,
		release_year: row.release_year,
		runtime_minutes: row.runtime_minutes,
		mpaa_rating: row.mpaa_rating,
		draft_info: row.draft_info,
		script_date: row.script_date,
		directors: splitCsv(row.directors),
		writers: splitCsv(row.writers),
		producers: splitCsv(row.producers),
		cast: castRes.results ?? [],
		studios: splitCsv(row.studios),
		distributors: splitCsv(row.distributors),
		publishers: splitCsv(row.publishers),
		genres: splitCsv(row.genres),
		imdb_id: row.imdb_id,
		detail_url: row.detail_url,
		script_url: row.script_url,
		word_count: row.word_count,
		script_text: scriptText
	};
}
