/**
 * Daily incremental IMSDb sync for Cloudflare Workers Cron Triggers (0 6 * * *).
 *
 * Uses Cloudflare's native Rust-backed HTMLRewriter (zero HTML regexes!) to:
 *  1. Check https://imsdb.com/all-scripts.html against existing scripts in D1.
 *  2. Crawl only newly added scripts (up to maxNew per run).
 *  3. Parse screenplay text into <=12 KB dialogue/action/scene blocks.
 *  4. Enrich each new film via Wikidata (directors, cast + characters, studios,
 *     distributors, publishers, release year, IMDb ID, MPAA rating).
 *  5. Upload raw .txt screenplay to R2 (`scripts/{id}.txt`) and upsert into D1.
 */

import type {
	D1Database,
	R2Bucket,
	Element as CFElement,
	Text as CFText,
	HTMLRewriter as CFHTMLRewriter,
	Response as CFResponse
} from '@cloudflare/workers-types';

declare const HTMLRewriter: new () => CFHTMLRewriter;

const BASE_URL = 'https://imsdb.com';
const INDEX_URL = `${BASE_URL}/all-scripts.html`;
const USER_AGENT = 'ScriptGrep/1.0 (+https://github.com/iheanyi/scriptgrep; daily-cron-sync)';
const WIKIDATA_API = 'https://www.wikidata.org/w/api.php';
const WIKIDATA_SPARQL = 'https://query.wikidata.org/sparql';

export interface SyncEnv {
	DB: D1Database;
	SCRIPTS_BUCKET: R2Bucket;
}

export interface SyncOptions {
	maxNew?: number;
	dryRun?: boolean;
}

export interface SyncReport {
	discovered: number;
	already_indexed: number;
	new_found: number;
	attempted: number;
	synced: number;
	no_script: number;
	errors: string[];
	synced_titles: string[];
	elapsed_ms: number;
}

interface IndexEntry {
	detailUrl: string;
	title: string;
	draftInfo: string;
	writers: string;
}

interface DetailMeta {
	scriptUrl: string;
	writers: string[];
	genres: string[];
	scriptDate: string;
	movieReleaseDate: string;
	imsdbRating: number | null;
	userRating: number | null;
}

interface ParsedBlock {
	lineStart: number;
	lineEnd: number;
	sceneHeading: string;
	blockType: 'dialogue' | 'action';
	characterName: string;
	text: string;
}

interface EnrichedMeta {
	wikidataQid: string;
	imdbId: string;
	tmdbId: number | null;
	releaseYear: number | null;
	runtimeMinutes: number | null;
	mpaaRating: string;
	directors: string[];
	producers: string[];
	studios: string[];
	distributors: string[];
	publishers: string[];
	cast: Array<{ actor: string; character: string }>;
}

function normalizeUrl(pathOrUrl: string): string {
	if (pathOrUrl.startsWith('http://') || pathOrUrl.startsWith('https://')) {
		return new URL(pathOrUrl).toString();
	}
	const p = pathOrUrl.startsWith('/') ? pathOrUrl : `/${pathOrUrl}`;
	return new URL(p, BASE_URL).toString();
}

function canonicalDetailKey(u: string): string {
	try {
		return decodeURIComponent(new URL(u).pathname).toLowerCase();
	} catch {
		return u.toLowerCase();
	}
}

function decodeHtmlBytes(buf: ArrayBuffer): string {
	try {
		return new TextDecoder('utf-8', { fatal: true }).decode(buf);
	} catch {
		return new TextDecoder('windows-1252').decode(buf);
	}
}

function decodeEntities(s: string): string {
	return s
		.replace(/&nbsp;/gi, ' ')
		.replace(/&amp;/gi, '&')
		.replace(/&quot;/gi, '"')
		.replace(/&#39;|&apos;/gi, "'")
		.replace(/&lt;/gi, '<')
		.replace(/&gt;/gi, '>')
		.replace(/&#(\d+);/g, (_, n) => String.fromCharCode(Number(n)));
}

function dedupStrings(items: string[]): string[] {
	const seen = new Set<string>();
	const out: string[] = [];
	for (const raw of items) {
		const t = raw.trim();
		if (!t) continue;
		const k = t.toLowerCase();
		if (seen.has(k)) continue;
		seen.add(k);
		out.push(t);
	}
	return out;
}

async function fetchHtmlResponse(url: string): Promise<{ html: string; status: number; contentType: string }> {
	const res = await fetch(url, {
		headers: {
			'User-Agent': USER_AGENT,
			Accept: 'text/html,*/*;q=0.8'
		}
	});
	const buf = await res.arrayBuffer();
	return {
		html: decodeHtmlBytes(buf),
		status: res.status,
		contentType: res.headers.get('content-type') ?? ''
	};
}

/** Parse https://imsdb.com/all-scripts.html using Cloudflare's native HTMLRewriter. */
async function parseIndexWithRewriter(htmlStr: string): Promise<IndexEntry[]> {
	const entries: IndexEntry[] = [];
	const seen = new Set<string>();

	let curHref = '';
	let curTitle = '';
	let curMeta = '';
	let curWriters = '';
	let inAnchor = false;
	let inItalic = false;

	const flush = () => {
		if (curHref) {
			const detailUrl = normalizeUrl(curHref);
			if (!seen.has(detailUrl)) {
				seen.add(detailUrl);
				const mDraft = /\(([^)]+)\)/.exec(curMeta);
				const draftInfo = mDraft ? decodeEntities(mDraft[1]).trim() : '';
				const wRaw = decodeEntities(curWriters).replace(/^written by\s*/i, '');
				const writers = dedupStrings(wRaw.split(',')).join(', ');
				entries.push({
					detailUrl,
					title: decodeEntities(curTitle).trim(),
					draftInfo,
					writers
				});
			}
		}
		curHref = '';
		curTitle = '';
		curMeta = '';
		curWriters = '';
		inAnchor = false;
		inItalic = false;
	};

	const rewriter = new HTMLRewriter()
		.on('p', {
			element(el: CFElement) {
				flush();
				el.onEndTag(() => flush());
			},
			text(t: CFText) {
				if (curHref && !inAnchor && !inItalic) {
					curMeta += t.text;
				}
			}
		})
		.on('p > a', {
			element(el: CFElement) {
				const href = el.getAttribute('href') ?? '';
				if (href.startsWith('/Movie Scripts/')) {
					curHref = href;
					inAnchor = true;
					el.onEndTag(() => {
						inAnchor = false;
					});
				}
			},
			text(t: CFText) {
				if (inAnchor) curTitle += t.text;
			}
		})
		.on('p > i', {
			element(el: CFElement) {
				if (curHref) {
					inItalic = true;
					el.onEndTag(() => {
						inItalic = false;
					});
				}
			},
			text(t: CFText) {
				if (inItalic) curWriters += t.text;
			}
		});

	await rewriter
		.transform(new Response(htmlStr, { headers: { 'content-type': 'text/html' } }) as unknown as CFResponse)
		.text();
	flush();
	return entries;
}

/** Parse movie detail page <table class="script-details"> using HTMLRewriter. */
async function parseDetailWithRewriter(htmlStr: string): Promise<DetailMeta> {
	let scriptUrl = '';
	let fallbackScriptUrl = '';
	const writers: string[] = [];
	const genres: string[] = [];
	let detailText = '';

	let curAnchorHref = '';
	let curAnchorText = '';
	let inLink = false;

	const rewriter = new HTMLRewriter()
		.on('table.script-details td', {
			text(t: CFText) {
				detailText += t.text;
			}
		})
		.on('table.script-details br', {
			element() {
				detailText += '\n';
			}
		})
		.on('table.script-details a', {
			element(el: CFElement) {
				curAnchorHref = el.getAttribute('href') ?? '';
				curAnchorText = '';
				inLink = true;
				el.onEndTag(() => {
					inLink = false;
					const href = curAnchorHref;
					const lowerHref = href.toLowerCase();
					const text = decodeEntities(curAnchorText).trim();
					if (lowerHref.startsWith('/writer.php?w=')) {
						writers.push(text);
					} else if (lowerHref.startsWith('/genre/')) {
						genres.push(text);
					} else if (lowerHref.startsWith('/scripts/')) {
						const lt = text.toLowerCase();
						if (lt.startsWith('read ') && lt.endsWith('script')) {
							scriptUrl = normalizeUrl(href);
						} else if (!fallbackScriptUrl) {
							fallbackScriptUrl = normalizeUrl(href);
						}
					}
				});
			},
			text(t: CFText) {
				if (inLink) curAnchorText += t.text;
			}
		});

	await rewriter
		.transform(new Response(htmlStr, { headers: { 'content-type': 'text/html' } }) as unknown as CFResponse)
		.text();

	const cleanText = decodeEntities(detailText);
	const scriptDate = /Script Date\s*:\s*([^\n]+)/i.exec(cleanText)?.[1]?.trim() ?? '';
	const movieReleaseDate = /Movie Release Date\s*:\s*([^\n]+)/i.exec(cleanText)?.[1]?.trim() ?? '';
	const imsdbRatingM = /IMSDb rating\s*\n?\s*\(([\d.]+)\s+out\s+of\s+10\)/i.exec(cleanText);
	const userRatingM = /Average user rating\s*\n?\s*\(([\d.]+)\s+out\s+of\s+10\)/i.exec(cleanText);

	return {
		scriptUrl: scriptUrl || fallbackScriptUrl,
		writers: dedupStrings(writers),
		genres: dedupStrings(genres),
		scriptDate,
		movieReleaseDate,
		imsdbRating: imsdbRatingM ? Number(imsdbRatingM[1]) : null,
		userRating: userRatingM ? Number(userRatingM[1]) : null
	};
}

/** Extract clean plain-text screenplay from <td class="scrtext"> using HTMLRewriter. */
async function extractScriptTextWithRewriter(htmlStr: string): Promise<string> {
	const chunks: string[] = [];
	let skipDepth = 0;

	const skipHandler = {
		element(el: CFElement) {
			skipDepth++;
			el.onEndTag(() => {
				if (skipDepth > 0) skipDepth--;
			});
		}
	};

	const rewriter = new HTMLRewriter()
		.on('td.scrtext', {
			text(t: CFText) {
				if (skipDepth === 0) chunks.push(t.text);
			}
		})
		.on('td.scrtext script, td.scrtext style, td.scrtext title, td.scrtext noscript, td.scrtext ins, td.scrtext iframe, td.scrtext table', skipHandler)
		.on('td.scrtext br', {
			element() {
				if (skipDepth === 0) chunks.push('\n');
			}
		})
		.on('td.scrtext p, td.scrtext div', {
			element(el: CFElement) {
				el.onEndTag(() => {
					if (skipDepth === 0) chunks.push('\n');
				});
			}
		});

	await rewriter
		.transform(new Response(htmlStr, { headers: { 'content-type': 'text/html' } }) as unknown as CFResponse)
		.text();

	const raw = decodeEntities(chunks.join('')).replace(/\r\n/g, '\n').replace(/\r/g, '\n');
	const lines = raw.split('\n').map((l) => l.replace(/\u00a0/g, ' ').replace(/[ \t]+$/, ''));
	return lines.join('\n').replace(/\n{4,}/g, '\n\n\n').trim();
}

// --- Screenplay block parser (matches Go internal/parser/parser.go) ---

const SCENE_HEADING_RE = /^\s*(?:\d+[A-Z]?\s+)?((?:INT\.|EXT\.|INT\.\/EXT\.|EXT\.\/INT\.|I\/E\.)[^\n]{0,110})$/i;
const TRANSITION_SUFFIX_RE = /\b(?:TO:|IN:|OUT:|ON:|UP:|SHOT:?|CUT:?)$/i;
const CHAR_QUALIFIER_RE = /\s*\((?:V\.?O\.?|O\.?S\.?|O\.?C\.?|CONT'?D|FILTERED|ON PHONE|ON TV|ON RADIO|SUBTITLED|WHISPERING|SHOUTING|PRE-LAP|OVER)[^)]*\)\s*/gi;
const INLINE_DIALOGUE_RE = /^\s*([A-Z][A-Z0-9 '\-.#]{0,28}(?:\s*\([^)]{1,18}\))?):\s+(\S.*)$/;
const NON_CHAR_CUES = new Set([
	'FADE IN', 'FADE OUT', 'FADE TO', 'FADE TO BLACK', 'CUT TO', 'SMASH CUT TO',
	'MATCH CUT TO', 'DISSOLVE TO', 'WIPE TO', 'IRIS IN', 'IRIS OUT', 'BLACK',
	'BLACK SCREEN', 'TITLE CARD', 'TITLE', 'SUPER', 'SUPERIMPOSE', 'CONTINUED', 'MORE',
	'THE END', 'END', 'INTERCUT', 'MONTAGE', 'END MONTAGE', 'FLASHBACK',
	'END FLASHBACK', 'BACK TO SCENE', 'LATER', 'CONTINUOUS', 'ANGLE ON',
	'CLOSE ON', 'CLOSE UP', 'WIDE SHOT', 'POV', 'INSERT', 'RESUME', 'OMITTED', 'CREDITS',
	'OPENING CREDITS', 'END CREDITS', 'MAIN TITLES', 'MEANWHILE', 'NOTE', 'SFX', 'SOUND',
	'MUSIC', 'CARD', 'CHYRON', 'SUBTITLE', 'EXT', 'INT', 'SCENE', 'ACT', 'PROLOGUE', 'EPILOGUE',
	'THE NEXT DAY', 'THE NEXT MORNING', 'LATER THAT NIGHT', 'MOMENTS LATER', 'SECONDS LATER'
]);
const NON_CHAR_STOP_WORDS = new Set([
	'MORNING', 'NIGHT', 'EVENING', 'AFTERNOON', 'LATER', 'CONTINUOUS', 'FLASHBACK',
	'MONTAGE', 'CREDITS', 'TITLES', 'CHAPTER', 'MEANWHILE', 'SUPERIMPOSE', 'INTERCUT',
	'OMITTED', 'FADE', 'DISSOLVE', 'CUT', 'EXT', 'INT'
]);

function normalizeCharName(raw: string): string {
	return raw
		.trim()
		.replace(/:$/, '')
		.replace(CHAR_QUALIFIER_RE, ' ')
		.replace(/\s*\([^)]*\)\s*$/, '')
		.replace(/\s+/g, ' ')
		.trim();
}

function leadingSpaces(s: string): number {
	let n = 0;
	for (let i = 0; i < s.length; i++) {
		if (s[i] === ' ') n++;
		else if (s[i] === '\t') n += 4;
		else break;
	}
	return n;
}

function isValidCueCore(core: string): boolean {
	if (core.length < 2 || core.length > 32) return false;
	const upper = core.toUpperCase();
	if (NON_CHAR_CUES.has(upper) || core !== upper) return false;
	if (/[^A-Z0-9 '\-.#/]/.test(core) || /^\d+[A-Z]?$/.test(core) || !/[A-Z]/.test(core)) return false;
	const words = upper.split(/\s+/);
	if (words.length > 4) return false;
	if (words.length >= 2 && words.some((w) => NON_CHAR_STOP_WORDS.has(w))) return false;
	return true;
}

function nextNonEmpty(lines: string[], start: number, maxBlankGap: number): [number, string] {
	let blanks = 0;
	for (let idx = start; idx < lines.length; idx++) {
		if (!lines[idx].trim()) {
			blanks++;
			if (blanks > maxBlankGap) return [-1, ''];
			continue;
		}
		return [idx, lines[idx]];
	}
	return [-1, ''];
}

function isCharacterCueAt(lines: string[], idx: number): [boolean, number] {
	const line = lines[idx];
	const stripped = line.trim();
	if (stripped.length < 2 || stripped.length > 44) return [false, -1];
	if (SCENE_HEADING_RE.test(line)) return [false, -1];
	const hasColon = stripped.endsWith(':');
	if (TRANSITION_SUFFIX_RE.test(stripped)) return [false, -1];
	if (!hasColon) {
		const last = stripped[stripped.length - 1];
		if ('.!?,;-'.includes(last) && !/(?:JR\.|SR\.|II\.|III\.)$/.test(stripped)) return [false, -1];
	}

	const core = normalizeCharName(stripped);
	if (!isValidCueCore(core)) return [false, -1];

	const indent = leadingSpaces(line);
	const maxGap = indent >= 8 ? 2 : 1;
	const [nextIdx, nextLine] = nextNonEmpty(lines, idx + 1, maxGap);
	if (nextIdx < 0 || SCENE_HEADING_RE.test(nextLine)) return [false, -1];

	const nextStripped = nextLine.trim();
	const nextIndent = leadingSpaces(nextLine);
	if (nextIdx > idx + 1 && nextStripped === nextStripped.toUpperCase() && !nextStripped.startsWith('(')) {
		if (isValidCueCore(normalizeCharName(nextStripped))) return [false, -1];
	}
	if (indent >= 8) {
		if (nextIdx > idx + 1 && nextIndent < 4 && !nextStripped.startsWith('(')) return [false, -1];
		return [true, nextIdx];
	}
	if (nextStripped.startsWith('(') && nextStripped.endsWith(')')) return [true, nextIdx];
	if (nextIndent >= 4 && nextStripped !== nextStripped.toUpperCase()) return [true, nextIdx];
	const prevBlank = idx === 0 || !lines[idx - 1].trim();
	if (prevBlank && core.split(/\s+/).length <= 3 && nextStripped !== nextStripped.toUpperCase()) {
		return [true, nextIdx];
	}
	return [false, -1];
}

function parseInlineDialogue(line: string): [string, string] | null {
	const m = INLINE_DIALOGUE_RE.exec(line);
	if (!m) return null;
	const rawCue = m[1].trim();
	if (TRANSITION_SUFFIX_RE.test(`${rawCue}:`)) return null;
	const core = normalizeCharName(rawCue);
	if (!isValidCueCore(core)) return null;
	return [core, m[2].trim()];
}

export function parseScriptBlocks(scriptText: string, maxActionChars = 1600): ParsedBlock[] {
	if (!scriptText.trim()) return [];
	const lines = scriptText.split('\n');
	const n = lines.length;
	const blocks: ParsedBlock[] = [];
	const maxBlockText = 12 * 1024;

	let currentScene = '';
	let actionBuf: string[] = [];
	let actionStart = 1;
	let actionChars = 0;

	const pushBlock = (b: ParsedBlock) => {
		if (b.text.length <= maxBlockText) {
			blocks.push(b);
			return;
		}
		for (let off = 0; off < b.text.length; off += maxBlockText) {
			blocks.push({ ...b, text: b.text.slice(off, off + maxBlockText) });
		}
	};

	const flushAction = (endLine: number) => {
		const txt = actionBuf.join('\n').trim();
		if (txt) {
			pushBlock({
				lineStart: actionStart,
				lineEnd: endLine,
				sceneHeading: currentScene,
				blockType: 'action',
				characterName: '',
				text: txt
			});
		}
		actionBuf = [];
		actionChars = 0;
	};

	let i = 0;
	while (i < n) {
		const line = lines[i];
		const stripped = line.trim();
		const lineNo = i + 1;

		if (!stripped) {
			if (actionBuf.length > 0 && actionChars >= maxActionChars) {
				flushAction(lineNo - 1);
			} else if (actionBuf.length > 0) {
				actionBuf.push('');
			}
			i++;
			continue;
		}

		const sm = SCENE_HEADING_RE.exec(line);
		if (sm) {
			if (actionBuf.length > 0) flushAction(lineNo - 1);
			currentScene = sm[1].replace(/\s+/g, ' ').trim();
			actionStart = lineNo;
			actionBuf = [stripped];
			actionChars = stripped.length;
			i++;
			continue;
		}

		const inline = parseInlineDialogue(line);
		if (inline) {
			if (actionBuf.length > 0) flushAction(lineNo - 1);
			const [charName, firstText] = inline;
			const dlgLines = [firstText];
			let j = i + 1;
			while (j < n) {
				const dl = lines[j];
				const dStrip = dl.trim();
				if (!dStrip || SCENE_HEADING_RE.test(dl) || parseInlineDialogue(dl) || leadingSpaces(dl) < 4) break;
				dlgLines.push(dStrip);
				j++;
			}
			pushBlock({
				lineStart: lineNo,
				lineEnd: j,
				sceneHeading: currentScene,
				blockType: 'dialogue',
				characterName: charName,
				text: dlgLines.join('\n').trim()
			});
			i = j;
			continue;
		}

		const [isCue, dlgBegin] = isCharacterCueAt(lines, i);
		if (isCue) {
			if (actionBuf.length > 0) flushAction(lineNo - 1);
			const charName = normalizeCharName(stripped);
			const cueIndent = leadingSpaces(line);
			const firstDlgIndent = leadingSpaces(lines[dlgBegin]);
			const hadGapAfterCue = dlgBegin > i + 1;
			const dlgStart = lineNo;
			const dlgLines: string[] = [];
			let j = dlgBegin;
			let lastNonBlankEnd = dlgBegin;
			while (j < n) {
				const dl = lines[j];
				const dStrip = dl.trim();
				if (!dStrip) {
					if (hadGapAfterCue && j + 1 < n && lines[j + 1].trim()) {
						const nxt = lines[j + 1];
						const nxtIndent = leadingSpaces(nxt);
						if (!SCENE_HEADING_RE.test(nxt) && nxtIndent >= Math.max(6, firstDlgIndent - 4)) {
							if (!isCharacterCueAt(lines, j + 1)[0]) {
								j++;
								continue;
							}
						}
					}
					break;
				}
				if (SCENE_HEADING_RE.test(dl)) break;
				if (j > dlgBegin && (isCharacterCueAt(lines, j)[0] || parseInlineDialogue(dl))) break;
				if (cueIndent >= 12 && leadingSpaces(dl) <= 2 && !dStrip.startsWith('(')) break;
				dlgLines.push(dStrip);
				lastNonBlankEnd = j + 1;
				j++;
			}
			const dlgText = dlgLines.join('\n').trim();
			if (dlgText) {
				pushBlock({
					lineStart: dlgStart,
					lineEnd: lastNonBlankEnd,
					sceneHeading: currentScene,
					blockType: 'dialogue',
					characterName: charName,
					text: dlgText
				});
				i = j;
				continue;
			}
		}

		if (actionBuf.length === 0) actionStart = lineNo;
		actionBuf.push(stripped);
		actionChars += stripped.length + 1;
		if (actionChars >= maxActionChars * 2) flushAction(lineNo);
		i++;
	}

	if (actionBuf.length > 0) flushAction(n);
	return blocks;
}

// --- Wikidata enrichment (zero API key, supports en + mul labels) ---

function normalizeNaturalTitle(title: string): string {
	const m = /^(.*),\s*(The|A|An)$/i.exec(title.trim());
	return m ? `${m[2]} ${m[1]}`.trim() : title.trim();
}

function scoreWdCandidate(qid: string, label: string, desc: string, target: string, hintYear: number): number {
	const l = label.trim().toLowerCase();
	const d = desc.trim().toLowerCase();
	const t = target.trim().toLowerCase();
	let score = 0;
	if (l === t) score += 50;
	else if (l.includes(t) || t.includes(l)) score += 20;

	const qnum = Number(qid.replace(/^Q/i, ''));
	if (!Number.isNaN(qnum)) {
		if (qnum < 500_000) score += 25;
		else if (qnum < 5_000_000) score += 12;
		else if (qnum > 50_000_000) score -= 25;
	}
	if (/(?:film|movie|motion picture|animated feature)/.test(d)) score += 65;
	if (/(?:television|tv series|sitcom|miniseries|episode|novel|book|play|soundtrack|album|song|single|video game|franchise|comic|character|short film)/.test(d)) {
		score -= 75;
	}
	const ym = /\b(19\d{2}|20\d{2})\b/.exec(d);
	if (ym && hintYear > 0) {
		const diff = Math.abs(Number(ym[1]) - hintYear);
		if (diff <= 2) score += 25;
		else if (diff <= 6) score += 12;
	}
	return score;
}

async function enrichFromWikidata(title: string, hintYear: number): Promise<EnrichedMeta | null> {
	const natural = normalizeNaturalTitle(title);
	const queries = [natural, `${natural} film`];
	let bestQid = '';
	let bestScore = -1e9;

	for (const q of queries) {
		const u = new URL(WIKIDATA_API);
		u.searchParams.set('action', 'wbsearchentities');
		u.searchParams.set('search', q);
		u.searchParams.set('language', 'en');
		u.searchParams.set('format', 'json');
		u.searchParams.set('limit', '8');
		const res = await fetch(u.toString(), { headers: { 'User-Agent': USER_AGENT } });
		if (!res.ok) continue;
		const data = (await res.json()) as { search?: Array<{ id: string; label?: string; description?: string }> };
		for (const c of data.search ?? []) {
			const sc = scoreWdCandidate(c.id, c.label ?? '', c.description ?? '', natural, hintYear);
			if (sc > bestScore) {
				bestScore = sc;
				bestQid = c.id;
			}
		}
		if (bestScore >= 115) break;
	}
	if (!bestQid || bestScore < 40) return null;

	const sparql = `
SELECT ?film
  (SAMPLE(?imdb) AS ?imdbId)
  (SAMPLE(?tmdb) AS ?tmdbId)
  (MIN(?yr) AS ?releaseYear)
  (SAMPLE(?dur) AS ?runtime)
  (SAMPLE(?mpaaLabel) AS ?mpaaRating)
  (GROUP_CONCAT(DISTINCT ?dirLabel; separator="|") AS ?directors)
  (GROUP_CONCAT(DISTINCT ?prodLabel; separator="|") AS ?producers)
  (GROUP_CONCAT(DISTINCT ?studioLabel; separator="|") AS ?studios)
  (GROUP_CONCAT(DISTINCT ?distLabel; separator="|") AS ?distributors)
  (GROUP_CONCAT(DISTINCT ?pubLabel; separator="|") AS ?publishers)
  (GROUP_CONCAT(DISTINCT ?castPair; separator="|") AS ?castList)
WHERE {
  VALUES ?film { wd:${bestQid} }
  OPTIONAL { ?film wdt:P345 ?imdb . }
  OPTIONAL { ?film wdt:P4947 ?tmdb . }
  OPTIONAL { ?film wdt:P577 ?date . BIND(YEAR(?date) AS ?yr) }
  OPTIONAL { ?film wdt:P2047 ?dur . }
  OPTIONAL { ?film wdt:P1657 ?mpaa . ?mpaa rdfs:label ?mpaaLabel . FILTER(LANG(?mpaaLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P57 ?dir . ?dir rdfs:label ?dirLabel . FILTER(LANG(?dirLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P162 ?prod . ?prod rdfs:label ?prodLabel . FILTER(LANG(?prodLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P272 ?studio . ?studio rdfs:label ?studioLabel . FILTER(LANG(?studioLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P750 ?dist . ?dist rdfs:label ?distLabel . FILTER(LANG(?distLabel) IN ("en","mul")) }
  OPTIONAL {
    { ?film wdt:P123 ?pub . } UNION { ?film wdt:P144/wdt:P123 ?pub . }
    ?pub rdfs:label ?pubLabel . FILTER(LANG(?pubLabel) IN ("en","mul"))
  }
  OPTIONAL {
    ?film p:P161 ?castStmt .
    ?castStmt ps:P161 ?actor .
    ?actor rdfs:label ?actorLabel . FILTER(LANG(?actorLabel) IN ("en","mul"))
    OPTIONAL {
      ?castStmt pq:P453 ?role .
      ?role rdfs:label ?roleLabel . FILTER(LANG(?roleLabel) IN ("en","mul"))
    }
    BIND(CONCAT(?actorLabel, "::", COALESCE(?roleLabel, "")) AS ?castPair)
  }
}
GROUP BY ?film`;

	const su = new URL(WIKIDATA_SPARQL);
	su.searchParams.set('query', sparql);
	su.searchParams.set('format', 'json');
	const sres = await fetch(su.toString(), {
		headers: { 'User-Agent': USER_AGENT, Accept: 'application/sparql-results+json' }
	});
	if (!sres.ok) return null;
	const sdata = (await sres.json()) as { results?: { bindings?: Array<Record<string, { value: string }>> } };
	const row = sdata.results?.bindings?.[0];
	if (!row) return null;

	const val = (k: string) => row[k]?.value?.trim() ?? '';
	const splitPipe = (k: string) => dedupStrings(val(k).split('|'));
	const cast: Array<{ actor: string; character: string }> = [];
	const seenActors = new Set<string>();
	for (const pair of val('castList').split('|')) {
		const [a, ch = ''] = pair.split('::');
		const actor = a.trim();
		if (!actor || seenActors.has(actor.toLowerCase())) continue;
		seenActors.add(actor.toLowerCase());
		cast.push({ actor, character: ch.trim() });
	}

	const yr = Number(val('releaseYear'));
	const tmdb = Number(val('tmdbId'));
	const dur = Number(val('runtime'));

	return {
		wikidataQid: bestQid,
		imdbId: val('imdbId'),
		tmdbId: Number.isInteger(tmdb) && tmdb > 0 ? tmdb : null,
		releaseYear: Number.isInteger(yr) && yr > 1880 && yr < 2100 ? yr : null,
		runtimeMinutes: !Number.isNaN(dur) && dur > 0 ? Math.round(dur) : null,
		mpaaRating: val('mpaaRating'),
		directors: splitPipe('directors'),
		producers: splitPipe('producers'),
		studios: splitPipe('studios'),
		distributors: splitPipe('distributors'),
		publishers: splitPipe('publishers'),
		cast
	};
}

async function sha256Hex(text: string): Promise<string> {
	const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(text));
	return Array.from(new Uint8Array(digest))
		.map((b) => b.toString(16).padStart(2, '0'))
		.join('');
}

export async function runDailySync(env: SyncEnv, opts: SyncOptions = {}): Promise<SyncReport> {
	const t0 = performance.now();
	const maxNew = opts.maxNew ?? 8;
	const dryRun = Boolean(opts.dryRun);

	const report: SyncReport = {
		discovered: 0,
		already_indexed: 0,
		new_found: 0,
		attempted: 0,
		synced: 0,
		no_script: 0,
		errors: [],
		synced_titles: [],
		elapsed_ms: 0
	};

	// 1. Fetch IMSDb master index & parse with HTMLRewriter
	const idxRes = await fetchHtmlResponse(INDEX_URL);
	if (idxRes.status >= 400) {
		throw new Error(`IMSDb index fetch failed: HTTP ${idxRes.status}`);
	}
	const entries = await parseIndexWithRewriter(idxRes.html);
	report.discovered = entries.length;

	// 2. Compare against existing detail_urls in D1 using decoded pathname keys
	const existingRes = await env.DB.prepare(`SELECT detail_url FROM scripts`).all<{ detail_url: string }>();
	const known = new Set((existingRes.results ?? []).map((r) => canonicalDetailKey(r.detail_url)));
	report.already_indexed = known.size;

	const newEntries = entries.filter((e) => !known.has(canonicalDetailKey(e.detailUrl)));
	report.new_found = newEntries.length;

	if (dryRun || newEntries.length === 0) {
		report.elapsed_ms = Math.round(performance.now() - t0);
		return report;
	}

	const maxIdRow = await env.DB.prepare(`SELECT COALESCE(MAX(id), 0) AS max_id FROM scripts`).first<{ max_id: number }>();
	let nextId = (maxIdRow?.max_id ?? 0) + 1;

	const todo = newEntries.slice(0, maxNew);
	report.attempted = todo.length;

	for (const entry of todo) {
		const scriptId = nextId++;
		const nowIso = new Date().toISOString();
		try {
			const detRes = await fetchHtmlResponse(entry.detailUrl);
			if (detRes.status >= 400) {
				await env.DB.prepare(
					`INSERT OR IGNORE INTO scripts(id, detail_url, title, draft_info, writers, status, error_message, crawled_at)
					 VALUES (?, ?, ?, ?, ?, 'no_script', ?, ?)`
				)
					.bind(scriptId, entry.detailUrl, entry.title, entry.draftInfo, entry.writers, `HTTP ${detRes.status}`, nowIso)
					.run();
				report.no_script++;
				continue;
			}

			const meta = await parseDetailWithRewriter(detRes.html);
			const writers = meta.writers.length > 0 ? meta.writers : dedupStrings(entry.writers.split(','));

			if (!meta.scriptUrl || meta.scriptUrl.toLowerCase().endsWith('.pdf')) {
				await env.DB.prepare(
					`INSERT OR IGNORE INTO scripts(id, detail_url, script_url, title, draft_info, script_date, movie_release_date, writers, genres, status, error_message, crawled_at)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'no_script', ?, ?)`
				)
					.bind(
						scriptId, entry.detailUrl, meta.scriptUrl, entry.title, entry.draftInfo,
						meta.scriptDate, meta.movieReleaseDate, writers.join(', '), meta.genres.join(', '),
						meta.scriptUrl ? 'pdf_skipped' : 'no script link', nowIso
					)
					.run();
				report.no_script++;
				continue;
			}

			const scrRes = await fetchHtmlResponse(meta.scriptUrl);
			const scriptText = scrRes.status < 400 ? await extractScriptTextWithRewriter(scrRes.html) : '';
			if (scriptText.length < 200) {
				await env.DB.prepare(
					`INSERT OR IGNORE INTO scripts(id, detail_url, script_url, title, draft_info, script_date, movie_release_date, writers, genres, status, error_message, crawled_at)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'no_script', ?, ?)`
				)
					.bind(
						scriptId, entry.detailUrl, meta.scriptUrl, entry.title, entry.draftInfo,
						meta.scriptDate, meta.movieReleaseDate, writers.join(', '), meta.genres.join(', '),
						scrRes.status >= 400 ? `HTTP ${scrRes.status}` : `text too short (${scriptText.length})`, nowIso
					)
					.run();
				report.no_script++;
				continue;
			}

			const blocks = parseScriptBlocks(scriptText);
			const wordCount = scriptText.split(/\s+/).filter(Boolean).length;
			const sha = await sha256Hex(scriptText);

			// Enrich metadata via Wikidata
			const hintYearMatch = /\b(19\d{2}|20\d{2})\b/.exec(`${meta.movieReleaseDate} ${meta.scriptDate} ${entry.draftInfo}`);
			const wd = await enrichFromWikidata(entry.title, hintYearMatch ? Number(hintYearMatch[1]) : 0).catch(() => null);

			// 1. Upload full raw script text to R2 ($0 egress)
			await env.SCRIPTS_BUCKET.put(`scripts/${scriptId}.txt`, scriptText, {
				httpMetadata: { contentType: 'text/plain; charset=utf-8' }
			});

			// 2. Write script metadata + facets to D1
			const stmts = [
				env.DB.prepare(
					`INSERT OR REPLACE INTO scripts(
						id, detail_url, script_url, title, draft_info, script_date, movie_release_date,
						imsdb_rating, user_rating, status, error_message, word_count, char_count,
						content_sha256, crawled_at, imdb_id, tmdb_id, wikidata_qid, release_year,
						runtime_minutes, mpaa_rating, directors, writers, actors, producers,
						studios, distributors, publishers, genres, enriched_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'ok', '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
				).bind(
					scriptId, entry.detailUrl, meta.scriptUrl, entry.title, entry.draftInfo,
					meta.scriptDate, meta.movieReleaseDate, meta.imsdbRating, meta.userRating,
					wordCount, scriptText.length, sha, nowIso,
					wd?.imdbId ?? '', wd?.tmdbId ?? null, wd?.wikidataQid ?? '', wd?.releaseYear ?? null,
					wd?.runtimeMinutes ?? null, wd?.mpaaRating ?? '',
					(wd?.directors ?? []).join(', '), writers.join(', '),
					(wd?.cast ?? []).slice(0, 25).map((c) => c.actor).join(', '),
					(wd?.producers ?? []).slice(0, 15).join(', '),
					(wd?.studios ?? []).join(', '), (wd?.distributors ?? []).join(', '),
					(wd?.publishers ?? []).join(', '), meta.genres.join(', '), nowIso
				)
			];

			for (const g of meta.genres) {
				stmts.push(env.DB.prepare(`INSERT OR IGNORE INTO genres(name) VALUES (?)`).bind(g));
				stmts.push(
					env.DB.prepare(
						`INSERT OR IGNORE INTO movie_genres(script_id, genre_id) SELECT ?, id FROM genres WHERE name = ? COLLATE NOCASE`
					).bind(scriptId, g)
				);
			}

			const credits: Array<[string, string, string, number]> = [];
			writers.forEach((w, i) => credits.push([w, 'writer', '', i]));
			(wd?.directors ?? []).forEach((d, i) => credits.push([d, 'director', '', i]));
			(wd?.producers ?? []).forEach((p, i) => credits.push([p, 'producer', '', i]));
			(wd?.cast ?? []).forEach((c, i) => credits.push([c.actor, 'actor', c.character, i]));

			for (const [name, role, charName, order] of credits) {
				stmts.push(env.DB.prepare(`INSERT OR IGNORE INTO people(name) VALUES (?)`).bind(name));
				stmts.push(
					env.DB.prepare(
						`INSERT OR REPLACE INTO movie_credits(script_id, person_id, role, character_name, billing_order)
						 SELECT ?, id, ?, ?, ? FROM people WHERE name = ? COLLATE NOCASE`
					).bind(scriptId, role, charName, order, name)
				);
			}

			const companies: Array<[string, string]> = [];
			(wd?.studios ?? []).forEach((s) => companies.push([s, 'studio']));
			(wd?.distributors ?? []).forEach((d) => companies.push([d, 'distributor']));
			(wd?.publishers ?? []).forEach((p) => companies.push([p, 'publisher']));

			for (const [name, role] of companies) {
				stmts.push(env.DB.prepare(`INSERT OR IGNORE INTO companies(name) VALUES (?)`).bind(name));
				stmts.push(
					env.DB.prepare(
						`INSERT OR IGNORE INTO movie_companies(script_id, company_id, role)
						 SELECT ?, id, ? FROM companies WHERE name = ? COLLATE NOCASE`
					).bind(scriptId, role, name)
				);
			}

			// Execute metadata + facets in chunks of 80 statements
			for (let s = 0; s < stmts.length; s += 80) {
				await env.DB.batch(stmts.slice(s, s + 80));
			}

			// 3. Insert script_blocks in batches of 50 (triggers auto-populate blocks_fts!)
			for (let b = 0; b < blocks.length; b += 50) {
				const slice = blocks.slice(b, b + 50);
				await env.DB.batch(
					slice.map((blk, idx) =>
						env.DB.prepare(
							`INSERT INTO script_blocks(script_id, block_index, line_start, line_end, scene_heading, block_type, character_name, text)
							 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
						).bind(
							scriptId, b + idx, blk.lineStart, blk.lineEnd,
							blk.sceneHeading, blk.blockType, blk.characterName, blk.text
						)
					)
				);
			}

			report.synced++;
			report.synced_titles.push(entry.title);
		} catch (err) {
			report.errors.push(`${entry.title}: ${err instanceof Error ? err.message : String(err)}`);
		}
	}

	if (report.synced > 0) {
		await env.DB.prepare(`INSERT INTO blocks_fts(blocks_fts) VALUES('optimize')`).run().catch(() => {});
	}

	report.elapsed_ms = Math.round(performance.now() - t0);
	return report;
}
