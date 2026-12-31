import { error } from '@sveltejs/kit';
import type { PageServerLoad } from './$types';
import { getScriptDetail } from '$lib/server/search';
import { parseCompoundQuery } from '$lib/server/query';

export const load: PageServerLoad = async ({ params, url, platform, setHeaders }) => {
	const db = platform?.env?.DB;
	const bucket = platform?.env?.SCRIPTS_BUCKET;
	if (!db) throw error(503, 'D1 database binding unavailable');

	const id = Number(params.id);
	if (!Number.isInteger(id) || id <= 0) {
		throw error(400, 'Invalid script ID');
	}

	const detail = await getScriptDetail(db, bucket, id);
	if (!detail) {
		throw error(404, 'Script not found');
	}

	const q = (url.searchParams.get('q') ?? '').trim();
	const lineParam = Number(url.searchParams.get('line') ?? '0') || 0;
	let highlightTerms: Array<{ text: string; isPhrase: boolean }> = [];
	if (q) {
		try {
			highlightTerms = parseCompoundQuery(q).highlightTerms;
		} catch {
			highlightTerms = [{ text: q, isPhrase: true }];
		}
	}

	setHeaders({ 'cache-control': 'public, max-age=120, s-maxage=600' });

	return {
		script: detail,
		q,
		targetLine: lineParam,
		highlightTerms
	};
};
