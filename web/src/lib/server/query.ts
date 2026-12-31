/**
 * Compound query parser for ScriptGrep on Cloudflare D1 (SQLite FTS5).
 *
 * Supports:
 *   - Plain phrases:      HAL 9000  -> exact phrase "HAL 9000"
 *   - Boolean & NEAR:     ("quantum" OR "relativity") AND NOT "gravity", NEAR("high" "school", 2), cyber*
 *   - Movie facets:       director:"Stanley Kubrick", actor:"Heath Ledger", writer:..., producer:...,
 *                         person:..., studio:"Touchstone", distributor:"MGM", publisher:"Marvel",
 *                         company:"Warner Bros", genre:Sci-Fi, title:"2001", year:1990..2005 / >=2000 / 1990s,
 *                         rating:R, plus negation (-genre:Horror) and OR groups ((studio:A24 OR distributor:A24))
 *   - Screenplay blocks:  character:"PATRICK", spoken_by:"Heath Ledger", scene:"SCHOOL", type:dialogue|action
 */

export type FieldName =
	| 'director'
	| 'actor'
	| 'writer'
	| 'producer'
	| 'person'
	| 'studio'
	| 'distributor'
	| 'publisher'
	| 'company'
	| 'genre'
	| 'title'
	| 'year'
	| 'rating'
	| 'character'
	| 'spoken_by'
	| 'scene'
	| 'type';

const FIELD_ALIASES: Record<string, FieldName> = {
	director: 'director',
	dir: 'director',
	actor: 'actor',
	cast: 'actor',
	star: 'actor',
	writer: 'writer',
	producer: 'producer',
	person: 'person',
	studio: 'studio',
	production: 'studio',
	distributor: 'distributor',
	dist: 'distributor',
	publisher: 'publisher',
	pub: 'publisher',
	company: 'company',
	genre: 'genre',
	title: 'title',
	movie: 'title',
	year: 'year',
	rating: 'rating',
	mpaa: 'rating',
	character: 'character',
	char: 'character',
	speaker: 'character',
	spoken_by: 'spoken_by',
	scene: 'scene',
	loc: 'scene',
	location: 'scene',
	type: 'type'
};

const STRUCTURAL_FIELDS = new Set<FieldName>(['character', 'spoken_by', 'scene', 'type']);

interface Token {
	kind: 'FIELD' | 'PHRASE' | 'WORD' | 'NEAR' | 'OP' | 'LPAREN' | 'RPAREN';
	value: string;
	fieldName?: FieldName;
	negated?: boolean;
}

export interface ParsedQuery {
	raw: string;
	hasStructuredSyntax: boolean;
	movieWhereSql: string[];
	movieWhereParams: (string | number)[];
	characters: Array<{ value: string; negated: boolean }>;
	spokenByActors: string[];
	scenes: Array<{ value: string; negated: boolean }>;
	blockType: '' | 'dialogue' | 'action';
	ftsExpr: string;
	highlightTerms: Array<{ text: string; isPhrase: boolean }>;
}

const TOKEN_RE =
	/(?<near>NEAR\s*\([^)]+\))|(?<neg_field>-(?<nf_name>[A-Za-z_]+):(?:"(?<nf_qval>[^"]*)"|(?<nf_val>[^\s()]+)))|(?<field>(?<f_name>[A-Za-z_]+):(?:"(?<f_qval>[^"]*)"|(?<f_val>[^\s()]+)))|(?<neg_phrase>-"(?<np_val>[^"]+)")|(?<phrase>"(?<p_val>[^"]+)")|(?<lparen>\()|(?<rparen>\))|(?<word>[^\s()]+)/gi;

export function tokenizeQuery(raw: string): Token[] {
	const tokens: Token[] = [];
	for (const m of raw.matchAll(TOKEN_RE)) {
		const g = m.groups ?? {};
		if (g.near) {
			tokens.push({ kind: 'NEAR', value: g.near });
		} else if (g.neg_field) {
			const fname = (g.nf_name ?? '').toLowerCase();
			const val = g.nf_qval !== undefined ? g.nf_qval : (g.nf_val ?? '');
			if (fname in FIELD_ALIASES) {
				tokens.push({ kind: 'FIELD', value: val, fieldName: FIELD_ALIASES[fname], negated: true });
			} else {
				tokens.push({ kind: 'WORD', value: m[0].slice(1), negated: true });
			}
		} else if (g.field) {
			const fname = (g.f_name ?? '').toLowerCase();
			const val = g.f_qval !== undefined ? g.f_qval : (g.f_val ?? '');
			if (fname in FIELD_ALIASES) {
				tokens.push({ kind: 'FIELD', value: val, fieldName: FIELD_ALIASES[fname], negated: false });
			} else {
				tokens.push({ kind: 'WORD', value: m[0] });
			}
		} else if (g.neg_phrase) {
			tokens.push({ kind: 'PHRASE', value: g.np_val ?? '', negated: true });
		} else if (g.phrase) {
			tokens.push({ kind: 'PHRASE', value: g.p_val ?? '', negated: false });
		} else if (g.lparen) {
			tokens.push({ kind: 'LPAREN', value: '(' });
		} else if (g.rparen) {
			tokens.push({ kind: 'RPAREN', value: ')' });
		} else if (g.word) {
			const w = g.word;
			const wu = w.toUpperCase();
			if (wu === 'AND' || wu === 'OR' || wu === 'NOT') {
				tokens.push({ kind: 'OP', value: wu });
			} else if (w.startsWith('-') && w.length > 1) {
				tokens.push({ kind: 'WORD', value: w.slice(1), negated: true });
			} else {
				tokens.push({ kind: 'WORD', value: w });
			}
		}
	}
	return tokens;
}

export function compileMovieFieldSql(
	fieldName: FieldName,
	value: string,
	negated: boolean
): { sql: string; params: (string | number)[] } {
	const prefix = negated ? 'NOT ' : '';
	const likeVal = `%${value.toLowerCase()}%`;

	if (fieldName === 'director' || fieldName === 'actor' || fieldName === 'writer' || fieldName === 'producer') {
		return {
			sql: `${prefix}EXISTS (SELECT 1 FROM movie_credits mc JOIN people p ON p.id = mc.person_id WHERE mc.script_id = s.id AND mc.role = ? AND LOWER(p.name) LIKE ?)`,
			params: [fieldName, likeVal]
		};
	}

	if (fieldName === 'person') {
		return {
			sql: `${prefix}EXISTS (SELECT 1 FROM movie_credits mc JOIN people p ON p.id = mc.person_id WHERE mc.script_id = s.id AND LOWER(p.name) LIKE ?)`,
			params: [likeVal]
		};
	}

	if (fieldName === 'studio' || fieldName === 'distributor' || fieldName === 'publisher') {
		return {
			sql: `${prefix}EXISTS (SELECT 1 FROM movie_companies mc JOIN companies c ON c.id = mc.company_id WHERE mc.script_id = s.id AND mc.role = ? AND LOWER(c.name) LIKE ?)`,
			params: [fieldName, likeVal]
		};
	}

	if (fieldName === 'company') {
		return {
			sql: `${prefix}EXISTS (SELECT 1 FROM movie_companies mc JOIN companies c ON c.id = mc.company_id WHERE mc.script_id = s.id AND LOWER(c.name) LIKE ?)`,
			params: [likeVal]
		};
	}

	if (fieldName === 'genre') {
		return {
			sql: `${prefix}(EXISTS (SELECT 1 FROM movie_genres mg JOIN genres g ON g.id = mg.genre_id WHERE mg.script_id = s.id AND LOWER(g.name) LIKE ?) OR LOWER(s.genres) LIKE ?)`,
			params: [likeVal, likeVal]
		};
	}

	if (fieldName === 'title') {
		return { sql: `${prefix}(LOWER(s.title) LIKE ?)`, params: [likeVal] };
	}

	if (fieldName === 'rating') {
		return { sql: `${prefix}(LOWER(s.mpaa_rating) LIKE ?)`, params: [likeVal] };
	}

	if (fieldName === 'year') {
		const val = value.trim();
		const mRange = /^(\d{4})\.\.(\d{4})$/.exec(val);
		if (mRange) {
			return {
				sql: `${prefix}(s.release_year BETWEEN ? AND ?)`,
				params: [Number(mRange[1]), Number(mRange[2])]
			};
		}
		const mCmp = /^(>=|<=|>|<)(\d{4})$/.exec(val);
		if (mCmp) {
			return { sql: `${prefix}(s.release_year ${mCmp[1]} ?)`, params: [Number(mCmp[2])] };
		}
		if (/^\d{4}$/.test(val)) {
			return { sql: `${prefix}(s.release_year = ?)`, params: [Number(val)] };
		}
		const mDec = /^(\d{3})0s$/i.exec(val);
		if (mDec) {
			const base = Number(`${mDec[1]}0`);
			return { sql: `${prefix}(s.release_year BETWEEN ? AND ?)`, params: [base, base + 9] };
		}
		throw new Error(`Invalid year filter "${value}". Use e.g. 1999, 1990..2005, >=2010, or 1990s.`);
	}

	throw new Error(`Unsupported filter field: ${fieldName}`);
}

function escapeFtsTerm(term: string, isPhrase: boolean): string {
	const cleaned = term.replace(/"/g, '""').trim();
	if (!cleaned) return '';
	if (isPhrase) return `"${cleaned}"`;
	if (cleaned.endsWith('*') && /^[A-Za-z0-9_]+\*$/.test(cleaned)) return cleaned;
	return `"${cleaned}"`;
}

function findMatchingRparen(tokens: Token[], start: number): number {
	let depth = 0;
	for (let i = start; i < tokens.length; i++) {
		if (tokens[i].kind === 'LPAREN') depth++;
		else if (tokens[i].kind === 'RPAREN') {
			depth--;
			if (depth === 0) return i;
		}
	}
	return -1;
}

function compileMovieGroup(groupTokens: Token[]): { sql: string; params: (string | number)[] } {
	const parts: string[] = [];
	const params: (string | number)[] = [];
	let prevWasExpr = false;
	for (const tok of groupTokens) {
		if (tok.kind === 'FIELD' && tok.fieldName) {
			if (prevWasExpr) parts.push('AND');
			const compiled = compileMovieFieldSql(tok.fieldName, tok.value, Boolean(tok.negated));
			parts.push(compiled.sql);
			params.push(...compiled.params);
			prevWasExpr = true;
		} else if (tok.kind === 'OP') {
			if (tok.value === 'NOT') {
				if (prevWasExpr) parts.push('AND');
				parts.push('NOT');
				prevWasExpr = false;
			} else if (prevWasExpr) {
				parts.push(tok.value);
				prevWasExpr = false;
			}
		} else if (tok.kind === 'LPAREN') {
			if (prevWasExpr) parts.push('AND');
			parts.push('(');
			prevWasExpr = false;
		} else if (tok.kind === 'RPAREN') {
			parts.push(')');
			prevWasExpr = true;
		}
	}
	return { sql: parts.join(' '), params };
}

function buildFtsFromTokens(tokens: Token[]): {
	ftsExpr: string;
	highlights: Array<{ text: string; isPhrase: boolean }>;
} {
	const cleaned: Token[] = [];
	for (const tok of tokens) {
		if (tok.kind === 'OP' && (tok.value === 'AND' || tok.value === 'OR')) {
			if (cleaned.length === 0 || cleaned[cleaned.length - 1].kind === 'OP' || cleaned[cleaned.length - 1].kind === 'LPAREN') {
				continue;
			}
		}
		cleaned.push(tok);
	}
	while (cleaned.length > 0 && cleaned[cleaned.length - 1].kind === 'OP') {
		cleaned.pop();
	}
	if (cleaned.length === 0) return { ftsExpr: '', highlights: [] };

	const ftsParts: string[] = [];
	const highlights: Array<{ text: string; isPhrase: boolean }> = [];
	let prevWasTerm = false;

	for (const tok of cleaned) {
		if (tok.kind === 'LPAREN') {
			if (prevWasTerm) ftsParts.push('AND');
			ftsParts.push('(');
			prevWasTerm = false;
		} else if (tok.kind === 'RPAREN') {
			ftsParts.push(')');
			prevWasTerm = true;
		} else if (tok.kind === 'OP') {
			if (tok.value === 'NOT') {
				if (prevWasTerm) ftsParts.push('NOT');
				else continue;
			} else {
				ftsParts.push(tok.value);
			}
			prevWasTerm = false;
		} else if (tok.kind === 'NEAR') {
			if (prevWasTerm) ftsParts.push('AND');
			ftsParts.push(tok.value);
			const inner = tok.value.replace(/^NEAR\s*\((.*)\)$/i, '$1').replace(/,\s*\d+\s*$/, '');
			for (const m of inner.matchAll(/"([^"]+)"/g)) {
				highlights.push({ text: m[1], isPhrase: true });
			}
			for (const m of inner.replace(/"[^"]+"/g, ' ').matchAll(/\b[A-Za-z0-9_]+\b/g)) {
				highlights.push({ text: m[0], isPhrase: false });
			}
			prevWasTerm = true;
		} else if (tok.kind === 'PHRASE' || tok.kind === 'WORD') {
			const isPhrase = tok.kind === 'PHRASE';
			const escaped = escapeFtsTerm(tok.value, isPhrase);
			if (!escaped) continue;
			if (tok.negated) {
				if (prevWasTerm) {
					ftsParts.push(`NOT ${escaped}`);
					prevWasTerm = true;
				}
			} else {
				if (prevWasTerm) ftsParts.push('AND');
				ftsParts.push(escaped);
				highlights.push({ text: tok.value, isPhrase });
				prevWasTerm = true;
			}
		}
	}

	return { ftsExpr: ftsParts.join(' '), highlights };
}

export function parseCompoundQuery(raw: string): ParsedQuery {
	const trimmed = raw.trim();
	const pq: ParsedQuery = {
		raw: trimmed,
		hasStructuredSyntax: false,
		movieWhereSql: [],
		movieWhereParams: [],
		characters: [],
		spokenByActors: [],
		scenes: [],
		blockType: '',
		ftsExpr: '',
		highlightTerms: []
	};

	if (!trimmed) return pq;

	const tokens = tokenizeQuery(trimmed);
	if (tokens.length === 0) return pq;

	const hasStructured = tokens.some(
		(t) =>
			t.kind === 'FIELD' ||
			t.kind === 'PHRASE' ||
			t.kind === 'NEAR' ||
			t.kind === 'OP' ||
			t.kind === 'LPAREN' ||
			t.kind === 'RPAREN' ||
			t.negated ||
			t.value.endsWith('*')
	);
	pq.hasStructuredSyntax = hasStructured;

	if (!hasStructured) {
		pq.ftsExpr = escapeFtsTerm(trimmed, true);
		pq.highlightTerms.push({ text: trimmed, isPhrase: true });
		return pq;
	}

	const textTokens: Token[] = [];
	let i = 0;
	while (i < tokens.length) {
		const tok = tokens[i];

		if (tok.kind === 'LPAREN') {
			const closeIdx = findMatchingRparen(tokens, i);
			if (closeIdx > i) {
				const inner = tokens.slice(i + 1, closeIdx);
				const isPureMovieGroup =
					inner.length > 0 &&
					inner.some((t) => t.kind === 'FIELD') &&
					inner.every(
						(t) =>
							(t.kind === 'FIELD' && t.fieldName && !STRUCTURAL_FIELDS.has(t.fieldName)) ||
							t.kind === 'OP' ||
							t.kind === 'LPAREN' ||
							t.kind === 'RPAREN'
					);
				if (isPureMovieGroup) {
					const compiled = compileMovieGroup(inner);
					if (compiled.sql) {
						pq.movieWhereSql.push(`(${compiled.sql})`);
						pq.movieWhereParams.push(...compiled.params);
					}
					i = closeIdx + 1;
					continue;
				}
			}
		}

		if (tok.kind === 'FIELD' && tok.fieldName && !STRUCTURAL_FIELDS.has(tok.fieldName)) {
			if (
				i + 2 < tokens.length &&
				tokens[i + 1].kind === 'OP' &&
				tokens[i + 1].value === 'OR' &&
				tokens[i + 2].kind === 'FIELD' &&
				tokens[i + 2].fieldName &&
				!STRUCTURAL_FIELDS.has(tokens[i + 2].fieldName!)
			) {
				const chain: Token[] = [tok];
				let j = i + 1;
				while (
					j + 1 < tokens.length &&
					tokens[j].kind === 'OP' &&
					tokens[j].value === 'OR' &&
					tokens[j + 1].kind === 'FIELD' &&
					tokens[j + 1].fieldName &&
					!STRUCTURAL_FIELDS.has(tokens[j + 1].fieldName!)
				) {
					chain.push(tokens[j], tokens[j + 1]);
					j += 2;
				}
				const compiled = compileMovieGroup(chain);
				pq.movieWhereSql.push(`(${compiled.sql})`);
				pq.movieWhereParams.push(...compiled.params);
				i = j;
				continue;
			}
			const compiled = compileMovieFieldSql(tok.fieldName, tok.value, Boolean(tok.negated));
			pq.movieWhereSql.push(compiled.sql);
			pq.movieWhereParams.push(...compiled.params);
			i++;
			continue;
		}

		if (tok.kind === 'FIELD' && tok.fieldName && STRUCTURAL_FIELDS.has(tok.fieldName)) {
			if (tok.fieldName === 'character') {
				pq.characters.push({ value: tok.value, negated: Boolean(tok.negated) });
			} else if (tok.fieldName === 'spoken_by') {
				pq.spokenByActors.push(tok.value);
			} else if (tok.fieldName === 'scene') {
				pq.scenes.push({ value: tok.value, negated: Boolean(tok.negated) });
			} else if (tok.fieldName === 'type') {
				const v = tok.value.toLowerCase();
				if (v !== 'dialogue' && v !== 'action') {
					throw new Error('type: must be "dialogue" or "action"');
				}
				pq.blockType = v;
			}
			i++;
			continue;
		}

		textTokens.push(tok);
		i++;
	}

	const built = buildFtsFromTokens(textTokens);
	pq.ftsExpr = built.ftsExpr;
	pq.highlightTerms = built.highlights;
	return pq;
}
