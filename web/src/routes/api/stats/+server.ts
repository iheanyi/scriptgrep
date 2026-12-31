import { json } from '@sveltejs/kit';
import type { RequestHandler } from './$types';
import { getCorpusStats } from '$lib/server/search';

export const GET: RequestHandler = async ({ platform }) => {
	const db = platform?.env?.DB;
	if (!db) return json({ error: 'D1 binding unavailable' }, { status: 503 });

	const stats = await getCorpusStats(db);
	return json(stats, {
		headers: { 'cache-control': 'public, max-age=60, s-maxage=300' }
	});
};
