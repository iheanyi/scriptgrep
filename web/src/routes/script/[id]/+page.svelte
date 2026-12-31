<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { afterNavigate, goto } from '$app/navigation';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	const script = $derived(data.script);

	/* ---------- formatting ---------- */

	const fmt = (n: number) => n.toLocaleString('en-US');
	// IMSDb files titles as "Matrix, The".
	const title = $derived(script.title.replace(/^(.*), (The|A|An)$/, '$2 $1'));

	const escapeHtml = (s: string) =>
		s
			.replace(/&/g, '&amp;')
			.replace(/</g, '&lt;')
			.replace(/>/g, '&gt;')
			.replace(/"/g, '&quot;')
			.replace(/'/g, '&#39;');

	const crew = $derived(
		(
			[
				['Directed by', 'director', script.directors],
				['Written by', 'writer', script.writers],
				['Produced by', 'producer', script.producers],
				['Studio', 'studio', script.studios],
				['Distributed by', 'distributor', script.distributors],
				['Published by', 'publisher', script.publishers],
				['Genre', 'genre', script.genres]
			] as Array<[string, string, string[]]>
		).filter(([, , names]) => names.length > 0)
	);
	const CAST_SHOWN = 10;
	const filterHref = (field: string, value: string) => `/?${new URLSearchParams({ [field]: value })}`;

	/* ---------- matching ---------- */

	type Range = [start: number, end: number];

	const WORD = '[\\p{L}\\p{N}]';
	// Phrases cross punctuation and hard-wrapped lines, but not a blank line.
	const GAP = '(?:(?!\\n[ \\t]*\\n)[^\\p{L}\\p{N}])+';

	const matcher = $derived.by(() => {
		const alternatives = data.highlightTerms
			.map(({ text }) => {
				const words = text.match(/[\p{L}\p{N}]+/gu);
				if (!words) return '';
				return words.join(GAP) + (text.trim().endsWith('*') ? `${WORD}*` : '');
			})
			.filter(Boolean)
			.sort((a, b) => b.length - a.length);
		return alternatives.length
			? new RegExp(`(?<!${WORD})(?:${alternatives.join('|')})(?!${WORD})`, 'giu')
			: null;
	});

	const text = $derived(script.script_text.replace(/\r\n?/g, '\n'));
	const lines = $derived(text.split('\n'));

	// Highlight ranges per line, plus the line each match starts on.
	const found = $derived.by(() => {
		const ranges = new Map<number, Range[]>();
		const starts: number[] = [];
		if (matcher) {
			let line = 0;
			let lineStart = 0;
			for (const m of text.matchAll(matcher)) {
				const from = m.index;
				const to = from + m[0].length;
				while (lineStart + lines[line].length < from) lineStart += lines[line++].length + 1;
				if (starts.at(-1) !== line + 1) starts.push(line + 1);
				for (let l = line, s = lineStart; l < lines.length && s < to; s += lines[l++].length + 1) {
					const indent = lines[l].length - lines[l].trimStart().length;
					const a = Math.max(from - s, indent);
					const b = Math.min(to - s, lines[l].length);
					if (b > a) ranges.set(l + 1, [...(ranges.get(l + 1) ?? []), [a, b]]);
				}
			}
		}
		return { ranges, starts };
	});
	const stops = $derived(found.starts);

	/* ---------- rendering ---------- */

	const SLUG = /^\s*(?:\d+[A-Z]?\.?\s+)?(?:INT|EXT|I\/E)\b[.\s/]/;
	const CHUNK = 100;

	function lineHtml(raw: string, n: number, ranges: Range[] | undefined): string {
		const body = raw.trimEnd();
		const number = `<a href="#L${n}" tabindex="-1" aria-hidden="true">${n}</a>`;
		const cls =
			'ln' + (SLUG.test(body) ? ' slug' : '') + (n === data.targetLine ? ' target' : '');
		if (!body) return `<div class="${cls}" id="L${n}">${number}</div>`;

		const indent = body.length - body.trimStart().length;
		let html = '';
		let at = 0;
		for (const [a, b] of ranges ?? []) {
			html += `${escapeHtml(body.slice(at, a))}<mark>${escapeHtml(body.slice(a, b))}</mark>`;
			at = b;
		}
		html += escapeHtml(body.slice(at));
		return `<div class="${cls}" id="L${n}" style="--i:${indent}">${number}<span>${html}</span></div>`;
	}

	// Escaped strings in blocks of 100 lines: a script can run past 12,000 lines,
	// and one component node per line makes hydration crawl.
	const chunks = $derived.by(() => {
		const out: Array<{ count: number; html: string }> = [];
		for (let i = 0; i < lines.length; i += CHUNK) {
			const part = lines.slice(i, i + CHUNK);
			out.push({
				count: part.length,
				html: part.map((l, j) => lineHtml(l, i + j + 1, found.ranges.get(i + j + 1))).join('')
			});
		}
		return out;
	});

	/* ---------- moving between matches ---------- */

	let find = $state(untrack(() => data.q));
	let findBox: HTMLInputElement | undefined = $state();
	let current = $state(-1);
	let backHref = $state(untrack(() => searchHref(data.q)));

	function searchHref(q: string) {
		return q ? `/?${new URLSearchParams({ q })}` : '/';
	}

	async function showLine(n: number) {
		await tick();
		const el = document.getElementById(`L${n}`);
		el?.scrollIntoView({ block: 'center' });
		// Off-screen chunks have estimated heights; settle once the real ones are known.
		requestAnimationFrame(() => el?.scrollIntoView({ block: 'center' }));
	}

	function markCurrent(n: number | undefined) {
		document.querySelector('.ln.current')?.classList.remove('current');
		if (n) document.getElementById(`L${n}`)?.classList.add('current');
	}

	function step(by: 1 | -1) {
		if (!stops.length) return;
		current =
			current < 0 ? (by > 0 ? 0 : stops.length - 1) : (current + by + stops.length) % stops.length;
		showLine(stops[current]);
		markCurrent(stops[current]);
	}

	afterNavigate(({ from, to, type }) => {
		if (from?.url.pathname === '/') backHref = `/${from.url.search}`;
		if (to?.url.hash && from?.url.pathname === to.url.pathname) return;
		find = data.q;

		// Rebuilt text (no stored original) can be shorter than the requested line.
		const target = data.targetLine > 0 && data.targetLine <= lines.length ? data.targetLine : 0;
		// A passage starts at its character cue, so its match is at or just below it.
		const near = stops.findIndex((l) => l >= target);
		current = stops.length ? Math.max(near, 0) : -1;
		markCurrent(stops[current]);

		// Going back or forward, or landing on #L120, already restores a position.
		if (type === 'popstate' || to?.url.hash) return;
		const line = target || stops[current];
		if (line) showLine(line);
	});

	function onsubmit(e: SubmitEvent) {
		e.preventDefault();
		const q = find.trim();
		if (q === data.q) return step(1);
		const search = q ? `?${new URLSearchParams({ q })}` : '';
		goto(`/script/${script.id}${search}`, { keepFocus: true, noScroll: true, replaceState: true });
	}

	function onWindowKey(e: KeyboardEvent) {
		if (e.metaKey || e.ctrlKey || e.altKey) return;
		if ((e.target as HTMLElement | null)?.closest('input, textarea, select')) return;
		if (e.key === '/') {
			e.preventDefault();
			findBox?.focus();
			findBox?.select();
		} else if (e.key === 'n') step(1);
		else if (e.key === 'p') step(-1);
	}
</script>

<svelte:window onkeydown={onWindowKey} />

<svelte:head>
	<title>{title}{script.release_year ? ` (${script.release_year})` : ''} screenplay | ScriptGrep</title>
	<meta
		name="description"
		content="Read and search the full {title} screenplay, sourced from the Internet Movie Script Database (IMSDb)."
	/>
</svelte:head>

<div class="wrap">
	<a class="back no-print" href={backHref}>Back to search</a>

	<header class="dossier">
		<h1>{title}</h1>
		<ul class="facts num">
			{#if script.release_year}<li>{script.release_year}</li>{/if}
			{#if script.runtime_minutes}<li>{script.runtime_minutes} minutes</li>{/if}
			{#if script.mpaa_rating}<li>Rated {script.mpaa_rating}</li>{/if}
			<li>{fmt(script.word_count)} words</li>
			{#if script.draft_info}<li>{script.draft_info}</li>{/if}
			{#if script.script_date}<li>Script dated {script.script_date}</li>{/if}
		</ul>
		<nav class="sources no-print" aria-label="Sources">
			{#if script.script_url}
				<a class="btn solid" href={script.script_url} target="_blank" rel="noopener noreferrer"
					>Original script on IMSDb</a
				>
			{/if}
			<a class="btn" href={script.detail_url} target="_blank" rel="noopener noreferrer"
				>Movie page on IMSDb</a
			>
			{#if script.imdb_id}
				<a
					class="btn"
					href="https://www.imdb.com/title/{script.imdb_id}/"
					target="_blank"
					rel="noopener noreferrer">IMDb</a
				>
			{/if}
		</nav>

		{#if crew.length || script.cast.length}
			<div class="roll">
				{#if crew.length}
					<dl>
						{#each crew as [label, field, names] (field)}
							<div>
								<dt>{label}</dt>
								<dd>
									{#each names as name, i (i)}<a href={filterHref(field, name)}>{name}</a>{/each}
								</dd>
							</div>
						{/each}
					</dl>
				{/if}
				{#if script.cast.length}
					{#snippet castRows(cast: typeof script.cast)}
						<dl>
							{#each cast as c, i (i)}
								<div>
									<dt class="role">{c.character || 'Cast'}</dt>
									<dd><a href={filterHref('actor', c.name)}>{c.name}</a></dd>
								</div>
							{/each}
						</dl>
					{/snippet}
					<div>
						{@render castRows(script.cast.slice(0, CAST_SHOWN))}
						{#if script.cast.length > CAST_SHOWN}
							<details>
								<summary>{script.cast.length - CAST_SHOWN} more in the cast</summary>
								{@render castRows(script.cast.slice(CAST_SHOWN))}
							</details>
						{/if}
					</div>
				{/if}
			</div>
		{:else}
			<p class="uncredited">Credits for this film haven’t been added yet.</p>
		{/if}
	</header>

	<div class="finder no-print">
		<form method="GET" role="search" {onsubmit}>
			<input
				bind:this={findBox}
				bind:value={find}
				name="q"
				type="search"
				aria-label="Search in this script"
				aria-keyshortcuts="/"
				placeholder="Search in this script"
				autocomplete="off"
				autocapitalize="off"
				spellcheck="false"
				enterkeyhint="search"
			/>
			<button class="btn" type="submit">Find</button>
		</form>
		<p class="num" role="status">
			{#if stops.length}
				{#if current >= 0}{fmt(current + 1)} of{/if}
				{fmt(stops.length)} matched {stops.length === 1 ? 'line' : 'lines'}
			{:else if data.q && !matcher}
				This query only has filters, so there’s no text to highlight
			{:else if data.q}
				No matches in this script
			{/if}
		</p>
		<div class="steps">
			<button
				class="btn"
				type="button"
				disabled={!stops.length}
				aria-keyshortcuts="p"
				title="Previous match (p)"
				onclick={() => step(-1)}>Prev <span class="wide-only">match</span></button
			>
			<button
				class="btn"
				type="button"
				disabled={!stops.length}
				aria-keyshortcuts="n"
				title="Next match (n)"
				onclick={() => step(1)}>Next <span class="wide-only">match</span></button
			>
		</div>
	</div>

	<section class="screenplay sheet" aria-label="Screenplay text">
		{#each chunks as c, i (i)}
			<div class="chunk" style="--n:{c.count}">{@html c.html}</div>
		{/each}
	</section>

	<p class="source">
		This screenplay comes from
		<a href={script.script_url || script.detail_url} target="_blank" rel="noopener noreferrer"
			>its page on the Internet Movie Script Database</a
		>.
	</p>
</div>

<style>
	.back {
		display: inline-block;
		padding-block: 0.5rem;
		font-weight: 500;
	}

	/* ---------- dossier ---------- */

	.dossier {
		padding-block: 1rem 2.5rem;
	}
	h1 {
		font-size: clamp(3rem, 9vw, 7rem);
		line-height: 0.92;
		letter-spacing: -0.03em;
	}
	.facts {
		display: flex;
		flex-wrap: wrap;
		gap: 0.25rem 1.5rem;
		margin-top: 1.25rem;
		color: var(--ink-soft);
	}
	.sources {
		display: flex;
		flex-wrap: wrap;
		gap: 0.6rem;
		margin-top: 1.25rem;
	}
	.uncredited {
		margin-top: 2rem;
		color: var(--ink-soft);
	}

	/* Set like an end-credit roll: roles and names meet on a centre line. */
	.roll {
		display: grid;
		grid-template-columns: minmax(0, 26rem) minmax(0, 36rem);
		gap: 1.25rem 3rem;
		margin-top: 2.5rem;
	}
	.roll {
		--role: 6.5rem;
	}
	.roll > div {
		--role: 14rem;
	}
	.roll dl > div {
		display: grid;
		grid-template-columns: var(--role) minmax(0, 1fr);
		gap: 1.1rem;
		padding-block: 0.2rem;
	}
	.roll dt {
		color: var(--ink-soft);
		text-align: right;
	}
	.roll .role {
		font-family: var(--script);
	}
	.roll dd {
		display: grid;
		justify-items: start;
		font-weight: 500;
	}
	.roll dd a {
		text-decoration-color: transparent;
	}
	@media (hover: hover) {
		.roll dd a:hover {
			text-decoration-color: currentColor;
		}
	}
	.roll summary {
		width: fit-content;
		margin-left: calc(var(--role) + 1.1rem);
		padding-block: 0.5rem;
		cursor: pointer;
	}

	/* ---------- find bar ---------- */

	.finder {
		position: sticky;
		top: 0;
		z-index: 10;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 1rem;
		max-width: 62rem;
		margin-inline: auto;
		padding-block: 0.6rem;
		background: var(--desk);
	}
	.finder form {
		display: flex;
		flex: 1 1 20rem;
		gap: 0.5rem;
		min-width: 0;
	}
	.finder input {
		flex: 1;
		min-width: 0;
		min-height: 2.5rem;
		padding: 0.4rem 0.75rem;
		background: var(--sheet);
		border: 1px solid var(--edge);
		border-radius: 3px;
		font: 1rem/1.4 var(--script);
	}
	.finder input::placeholder {
		color: var(--ink-soft);
		opacity: 1;
	}
	.finder p {
		font-size: 0.875rem;
	}
	.steps {
		display: flex;
		gap: 0.5rem;
		margin-left: auto;
	}

	/* ---------- screenplay ---------- */

	.screenplay {
		--lh: 1.375rem;
		position: relative;
		max-width: 62rem;
		margin-inline: auto;
		padding: 3rem 1.5rem 4rem 5.5rem;
		font: 1rem / var(--lh) var(--script);
		/* Three punched holes for every eleven-inch page. */
		background-image: radial-gradient(circle, var(--desk) 0.62rem, transparent 0.66rem);
		background-size: 5rem 22rem;
		background-repeat: repeat-y;
		background-position: 0 0;
	}
	.chunk {
		content-visibility: auto;
		contain-intrinsic-size: auto calc(var(--n) * var(--lh));
	}
	.screenplay :global(.ln) {
		display: grid;
		grid-template-columns: 3.5rem minmax(0, 1fr);
		min-height: var(--lh);
		scroll-margin-top: 6rem;
	}
	.screenplay :global(.ln > a) {
		padding-right: 1.25rem;
		color: var(--ink-soft);
		font-size: 0.8125rem;
		font-variant-numeric: tabular-nums;
		text-align: right;
		text-decoration: none;
		opacity: 0.75;
		user-select: none;
		-webkit-user-select: none;
	}
	.screenplay :global(.ln > a:hover) {
		text-decoration: underline;
		opacity: 1;
	}
	.screenplay :global(.ln > span) {
		max-width: 80ch;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.screenplay :global(.slug > span) {
		font-weight: 700;
	}
	.screenplay :global(.target),
	.screenplay :global(.ln:target) {
		background: var(--page);
		color: var(--page-ink);
	}
	.screenplay :global(.target > a),
	.screenplay :global(.ln:target > a) {
		color: inherit;
		font-weight: 700;
		opacity: 1;
	}
	.screenplay :global(.current mark) {
		background: var(--marker-strong);
		outline: 2px solid var(--ink);
	}

	.source {
		padding-top: 1.5rem;
		text-align: center;
	}

	@media (max-width: 60rem) {
		.screenplay {
			padding-left: 0.5rem;
			background-image: none;
		}
	}
	@media (max-width: 44rem) {
		.wide-only {
			display: none;
		}
		.finder {
			margin-inline: calc(var(--gutter) * -1);
			padding-inline: var(--gutter);
		}
		.finder form {
			flex-basis: 100%;
		}
		.roll {
			grid-template-columns: minmax(0, 1fr);
		}
		.roll,
		.roll > div {
			--role: 7.5rem;
		}
		/* Halve the indents and hang wrapped lines, so pages reflow without side-scrolling. */
		.screenplay {
			--lh: 1.25rem;
			margin-inline: calc(var(--gutter) * -1);
			padding: 1.5rem 0.75rem 2.5rem 0;
			font-size: 0.875rem;
		}
		.screenplay :global(.ln) {
			grid-template-columns: 3rem minmax(0, 1fr);
		}
		.screenplay :global(.ln > a) {
			padding-right: 0.6rem;
			font-size: 0.6875rem;
		}
		.screenplay :global(.ln > span) {
			padding-left: calc(var(--i) * 0.4ch);
			text-indent: calc(var(--i) * -1ch);
		}
	}
</style>
