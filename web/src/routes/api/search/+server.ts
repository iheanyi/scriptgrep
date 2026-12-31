import { json } from '@sveltejs/kit';
import type { RequestHandler } from './$types';
import { extractFiltersFromUrl, hasAnySearchCriteria, searchScripts } from '$lib/server/search';

export const GET: RequestHandler = async ({ url, platform }) => {
	const db = platform?.env?.DB;
	if (!db) return json({ error: 'D1 binding unavailable' }, { status: 503 });

	const filters = extractFiltersFromUrl(url);
	if (!hasAnySearchCriteria(filters)) {
		return json({ error: 'Provide a query (q) or at least one facet filter.' }, { status: 400 });
	}

	const limit = Number(url.searchParams.get('limit') ?? '50') || 50;
	const offset = Number(url.searchParams.get('offset') ?? '0') || 0;

	try {
		const payload = await searchScripts(db, filters, limit, offset);
		return json(payload, {
			headers: { 'cache-control': 'public, max-age=30, s-maxage=120' }
		});
	} catch (err) {
		return json(
			{ error: err instanceof Error ? err.message : 'Invalid query syntax' },
			{ status: 400 }
		);
	}
};
