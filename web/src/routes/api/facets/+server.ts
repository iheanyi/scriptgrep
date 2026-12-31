import { json } from '@sveltejs/kit';
import type { RequestHandler } from './$types';
import { getFacetSuggestions } from '$lib/server/search';

export const GET: RequestHandler = async ({ url, platform }) => {
	const db = platform?.env?.DB;
	if (!db) return json({ error: 'D1 binding unavailable' }, { status: 503 });

	const type = (url.searchParams.get('type') ?? 'director').toLowerCase();
	const q = url.searchParams.get('q') ?? '';
	const limit = Number(url.searchParams.get('limit') ?? '15') || 15;

	const items = await getFacetSuggestions(db, type, q, limit);
	return json(
		{ type, items },
		{ headers: { 'cache-control': 'public, max-age=60, s-maxage=300' } }
	);
};
