import type { PageServerLoad } from './$types';
import {
	extractFiltersFromUrl,
	getCorpusStats,
	hasAnySearchCriteria,
	searchScripts
} from '$lib/server/search';
import type { SearchResponse } from '$lib/types';

export const load: PageServerLoad = async ({ url, platform, setHeaders }) => {
	const db = platform?.env?.DB;
	const filters = extractFiltersFromUrl(url);

	if (!db) {
		return {
			stats: {
				indexed_scripts: 0,
				enriched_scripts: 0,
				total_blocks: 0,
				total_words: 0,
				year_min: null,
				year_max: null,
				genres: [],
				top_directors: [],
				top_actors: [],
				top_studios: [],
				top_distributors: [],
				top_publishers: []
			},
			filters,
			search: null as SearchResponse | null,
			searchError: 'D1 database binding unavailable.'
		};
	}

	setHeaders({ 'cache-control': 'public, max-age=30, s-maxage=120' });

	const statsPromise = getCorpusStats(db);
	let search: SearchResponse | null = null;
	let searchError = '';

	if (hasAnySearchCriteria(filters)) {
		const limit = Number(url.searchParams.get('limit') ?? '50') || 50;
		const offset = Number(url.searchParams.get('offset') ?? '0') || 0;
		try {
			search = await searchScripts(db, filters, limit, offset);
		} catch (err) {
			searchError = err instanceof Error ? err.message : 'Search query syntax error.';
		}
	}

	const stats = await statsPromise;
	return {
		stats,
		filters,
		search,
		searchError
	};
};
