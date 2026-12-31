import { json } from '@sveltejs/kit';
import type { RequestHandler } from './$types';
import { getScriptDetail } from '$lib/server/search';

export const GET: RequestHandler = async ({ params, platform }) => {
	const db = platform?.env?.DB;
	const bucket = platform?.env?.SCRIPTS_BUCKET;
	if (!db) return json({ error: 'D1 binding unavailable' }, { status: 503 });

	const id = Number(params.id);
	if (!Number.isInteger(id) || id <= 0) {
		return json({ error: 'Invalid script ID' }, { status: 400 });
	}

	const detail = await getScriptDetail(db, bucket, id);
	if (!detail) return json({ error: 'Script not found' }, { status: 404 });

	return json(detail, {
		headers: { 'cache-control': 'public, max-age=120, s-maxage=600' }
	});
};
