import type { D1Database, R2Bucket, Fetcher } from '@cloudflare/workers-types';

declare global {
	namespace App {
		interface Platform {
			env: {
				DB: D1Database;
				SCRIPTS_BUCKET: R2Bucket;
				ASSETS?: Fetcher;
				INGEST_TOKEN?: string;
			};
			ctx: ExecutionContext;
		}
	}
}

export {};
