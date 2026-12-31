import { json } from '@sveltejs/kit';
import type { RequestHandler } from './$types';
import { runDailySync } from '$lib/server/sync';

export const POST: RequestHandler = async ({ request, url, platform }) => {
	const db = platform?.env?.DB;
	const bucket = platform?.env?.SCRIPTS_BUCKET;
	const expectedToken = platform?.env?.INGEST_TOKEN;

	if (!db || !bucket || !expectedToken) {
		return json({ error: 'Sync bindings or INGEST_TOKEN not configured' }, { status: 503 });
	}

	const auth = request.headers.get('authorization') ?? '';
	if (auth !== `Bearer ${expectedToken}`) {
		return json({ error: 'Unauthorized' }, { status: 401 });
	}

	const dryRun = url.searchParams.get('dry_run') === '1' || url.searchParams.get('dry_run') === 'true';
	const maxNew = Math.min(Math.max(Number(url.searchParams.get('max') ?? '8') || 8, 1), 15);

	const report = await runDailySync({ DB: db, SCRIPTS_BUCKET: bucket }, { dryRun, maxNew });
	return json(report);
};
