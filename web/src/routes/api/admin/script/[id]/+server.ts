import { json } from '@sveltejs/kit';
import type { RequestHandler } from './$types';

export const PUT: RequestHandler = async ({ params, request, platform }) => {
	const bucket = platform?.env?.SCRIPTS_BUCKET;
	const expectedToken = platform?.env?.INGEST_TOKEN;

	if (!bucket || !expectedToken) {
		return json({ error: 'Ingest not configured' }, { status: 503 });
	}

	const auth = request.headers.get('authorization') ?? '';
	if (auth !== `Bearer ${expectedToken}`) {
		return json({ error: 'Unauthorized' }, { status: 401 });
	}

	const id = Number(params.id);
	if (!Number.isInteger(id) || id <= 0) {
		return json({ error: 'Invalid script ID' }, { status: 400 });
	}

	const text = await request.text();
	if (!text) return json({ error: 'Empty body' }, { status: 400 });

	await bucket.put(`scripts/${id}.txt`, text, {
		httpMetadata: { contentType: 'text/plain; charset=utf-8' }
	});

	return json({ ok: true, key: `scripts/${id}.txt`, bytes: text.length });
};
