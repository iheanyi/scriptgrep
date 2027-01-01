<script lang="ts">
	import { onMount, tick, untrack } from 'svelte';
	import { afterNavigate, goto } from '$app/navigation';
	import { navigating, page } from '$app/state';
	import type { FacetCount, ScriptSearchResult, SearchFilters } from '$lib/types';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	/* ---------- fields ---------- */

	type FilterField = Exclude<keyof SearchFilters, 'q' | 'mode' | 'sort'>;
	type FacetField = 'director' | 'actor' | 'writer' | 'studio' | 'distributor' | 'publisher';
	type Stock = 'people' | 'company' | 'film' | 'page';

	const FIELDS: Record<FilterField, { label: string; stock: Stock }> = {
		director: { label: 'Director', stock: 'people' },
		actor: { label: 'Actor', stock: 'people' },
		writer: { label: 'Writer', stock: 'people' },
		producer: { label: 'Producer', stock: 'people' },
		studio: { label: 'Studio', stock: 'company' },
		distributor: { label: 'Distributor', stock: 'company' },
		publisher: { label: 'Publisher', stock: 'company' },
		company: { label: 'Company', stock: 'company' },
		genre: { label: 'Genre', stock: 'film' },
		title: { label: 'Title', stock: 'film' },
		year: { label: 'Year', stock: 'film' },
		rating: { label: 'Rating', stock: 'film' },
		character: { label: 'Character', stock: 'page' },
		spoken_by: { label: 'Spoken by', stock: 'page' },
		scene: { label: 'Scene', stock: 'page' },
		type: { label: 'Text', stock: 'page' }
	};
	const FIELD_NAMES = Object.keys(FIELDS) as FilterField[];

	// No input in the panel, but still valid in the URL: keep them on native submits.
	const CARRIED: FilterField[] = ['producer', 'company', 'title', 'rating'];

	// Stock for each field name and alias the query parser accepts.
	const TOKEN_STOCK: Record<string, Stock> = {
		dir: 'people',
		cast: 'people',
		star: 'people',
		person: 'people',
		production: 'company',
		dist: 'company',
		pub: 'company',
		movie: 'film',
		mpaa: 'film',
		char: 'page',
		speaker: 'page',
		loc: 'page',
		location: 'page',
		...Object.fromEntries(FIELD_NAMES.map((f) => [f, FIELDS[f].stock]))
	};

	const EXAMPLES = [
		{
			q: 'director:"Christopher Nolan" "dream"',
			means: 'Every “dream” in a Christopher Nolan script'
		},
		{
			q: 'actor:"Keanu Reeves" character:"MORPHEUS" "red pill"',
			means: 'Morpheus saying “red pill” in a Keanu Reeves film'
		},
		{
			q: '(studio:"Warner Bros" OR distributor:"Miramax") year:1990..2005 "money"',
			means: '“Money” in Warner Bros or Miramax films from 1990 to 2005'
		},
		{
			q: 'NEAR("high" "school", 2) type:dialogue',
			means: '“High” within two words of “school”, in dialogue only'
		},
		{
			q: 'scene:"INT. BAR" "whiskey"',
			means: 'Whiskey, but only in scenes set inside a bar'
		}
	];

	const SYNTAX: Array<{ heading: string; rows: Array<[string, string]> }> = [
		{
			heading: 'People',
			rows: [
				['director:"Jane Campion"', 'Directed by'],
				['actor:"Keanu Reeves"', 'In the cast'],
				['writer:"Nora Ephron"', 'Written by'],
				['producer:"Debra Hill"', 'Produced by']
			]
		},
		{
			heading: 'Companies',
			rows: [
				['studio:"Touchstone"', 'Production company'],
				['distributor:"Miramax"', 'Who released it'],
				['publisher:"Marvel"', 'Publisher of the source material'],
				['company:"Warner Bros"', 'Any of the three above']
			]
		},
		{
			heading: 'The film',
			rows: [
				['genre:Sci-Fi', 'Genre'],
				['year:1990..2005', 'A range. Also 1999, >=2010 and 1990s'],
				['title:"Alien"', 'Words in the title'],
				['rating:R', 'MPAA rating']
			]
		},
		{
			heading: 'On the page',
			rows: [
				['character:"RIPLEY"', 'Lines under this character’s name'],
				['spoken_by:"Heath Ledger"', 'Lines by whoever this actor plays'],
				['scene:"INT. BAR"', 'Words in the scene heading'],
				['type:dialogue', 'Dialogue only. Use type:action for description']
			]
		},
		{
			heading: 'Combining',
			rows: [
				['"red pill"', 'An exact phrase'],
				['NEAR("a" "b", 5)', 'Both terms within five words'],
				['"gin" OR "whiskey"', 'Either one. Group with ( )'],
				['"war" -"star wars"', 'The first without the second'],
				['-genre:Horror', 'Leave out a filter’s matches'],
				['cyber*', 'Any word starting with cyber']
			]
		}
	];

	const MODES: Array<{ value: SearchFilters['mode']; label: string; hint: string }> = [
		{ value: 'smart', label: 'Smart', hint: 'Understands filters, phrases and operators' },
		{ value: 'phrase', label: 'Exact phrase', hint: 'Treats everything you type as one phrase' },
		{ value: 'fts', label: 'Raw FTS5', hint: 'Sends your text straight to SQLite FTS5' }
	];
	const TYPES: Array<{ value: SearchFilters['type']; label: string; hint: string }> = [
		{ value: '', label: 'All text', hint: 'Search spoken lines and scene descriptions' },
		{
			value: 'dialogue',
			label: 'Spoken lines',
			hint: 'Filter out scene descriptions and stage directions'
		},
		{ value: 'action', label: 'Action', hint: 'Scene descriptions and stage directions only' }
	];

	/* ---------- formatting ---------- */

	const fmt = (n: number) => n.toLocaleString('en-US');
	const plural = (n: number, one: string, many = one + 's') => `${fmt(n)} ${n === 1 ? one : many}`;

	// IMSDb files titles as "Matrix, The".
	const displayTitle = (t: string) => t.replace(/^(.*), (The|A|An)$/, '$2 $1');

	type Segment = { text: string; cls: string };

	// Mirrors the server tokenizer closely enough to colour what it will understand.
	function tokens(q: string): Segment[] {
		const re =
			/(NEAR\s*\([^)]*\)?)|(-?)([a-z_]+):(?:"[^"]*"?|[^\s()"]+)|(-?)"[^"]*"?|(?<![^\s()])(?:AND|OR|NOT)(?![^\s()])/gi;
		const out: Segment[] = [];
		let last = 0;
		for (const m of q.matchAll(re)) {
			let cls = '';
			if (m[1]) cls = 'phrase';
			else if (m[3]) {
				const stock = TOKEN_STOCK[m[3].toLowerCase()];
				if (!stock) continue;
				cls = `stock-${stock}${m[2] ? ' neg' : ''}`;
			} else if (m[0].includes('"')) cls = `phrase${m[4] ? ' neg' : ''}`;
			else cls = 'op';
			if (m.index > last) out.push({ text: q.slice(last, m.index), cls: '' });
			out.push({ text: m[0], cls });
			last = m.index + m[0].length;
		}
		if (last < q.length) out.push({ text: q.slice(last), cls: '' });
		return out;
	}

	/* ---------- URLs: every search is a link ---------- */

	function searchHref(f: Partial<SearchFilters>, offset = 0): string {
		const p = new URLSearchParams();
		if (f.q?.trim()) p.set('q', f.q.trim());
		for (const name of FIELD_NAMES) {
			const v = f[name]?.trim();
			if (v) p.set(name, v);
		}
		if (f.mode && f.mode !== 'smart') p.set('mode', f.mode);
		if (f.sort && f.sort !== 'matches') p.set('sort', f.sort);
		if (offset > 0) p.set('offset', String(offset));
		const s = p.toString();
		return s ? `/?${s}` : '/';
	}

	const without = (name: FilterField) => searchHref({ ...data.filters, [name]: '' });

	// A second value for a field that is already set joins the query, so both apply.
	function withFilter(name: FilterField, value: string): string {
		const f = data.filters;
		if (!f[name] || f[name] === value || f.mode !== 'smart') {
			return searchHref({ ...f, [name]: value });
		}
		const term = `${name}:"${value.replace(/"/g, '')}"`;
		if (f.q.includes(term)) return searchHref(f);
		// A bare multi-word query is an exact phrase until syntax is added; keep it one.
		const structured = /["():*]|(^|\s)-|(^|\s)(and|or|not)(\s|$)/i.test(f.q);
		const q = !f.q || structured ? f.q : `"${f.q}"`;
		return searchHref({ ...f, q: `${q} ${term}`.trim() });
	}

	const isActive = (name: FilterField, value: string) =>
		data.filters[name] === value || data.filters.q.includes(`${name}:"${value}"`);

	function readerHref(id: number, line?: number): string {
		const p = new URLSearchParams();
		let q = data.filters.q;
		// The reader parses compound syntax, so hand it an explicit phrase.
		if (q && data.filters.mode === 'phrase' && !q.includes('"')) q = `"${q}"`;
		if (q) p.set('q', q);
		if (line) p.set('line', String(line));
		const s = p.toString();
		return `/script/${id}${s ? `?${s}` : ''}`;
	}

	/* ---------- form state ---------- */

	let draft = $state<SearchFilters>(untrack(() => ({ ...data.filters })));
	let enhanced = $state(false);
	let queryBox: HTMLTextAreaElement | undefined = $state();

	onMount(() => {
		enhanced = true;
	});

	afterNavigate(() => {
		draft = { ...data.filters };
		closeSuggestions();
	});

	const search = $derived(data.search);
	const activeFilters = $derived(FIELD_NAMES.filter((f) => data.filters[f]));
	const landing = $derived(!search && !data.filters.q && !activeFilters.length);
	const loading = $derived(navigating.to?.url.pathname === '/');

	function run() {
		if (matchMedia('(max-width: 60rem)').matches) panel = null;
		return goto(searchHref(draft), { keepFocus: true });
	}

	function onsubmit(e: SubmitEvent) {
		e.preventDefault();
		run();
	}

	function onQueryKey(e: KeyboardEvent) {
		if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
			e.preventDefault();
			run();
		}
	}

	function onWindowKey(e: KeyboardEvent) {
		if (e.key !== '/' || e.metaKey || e.ctrlKey || e.altKey) return;
		const t = e.target as HTMLElement | null;
		if (t?.closest('input, textarea, select, [contenteditable]')) return;
		e.preventDefault();
		queryBox?.focus();
		queryBox?.select();
	}

	/* ---------- filter panel ---------- */

	// null follows the layout: open beside results on desktop, closed elsewhere.
	let panel = $state<boolean | null>(null);
	let panelEl: HTMLElement | undefined = $state();

	async function togglePanel() {
		const visible = panelEl ? getComputedStyle(panelEl).display !== 'none' : false;
		panel = !visible;
		// On touch, focusing would raise the keyboard over the panel.
		if (panel && matchMedia('(hover: hover)').matches) {
			await tick();
			panelEl?.querySelector<HTMLElement>('input:not([type=hidden])')?.focus({ preventScroll: true });
		}
	}

	/* ---------- autocomplete ---------- */

	let openField = $state<FacetField | null>(null);
	let suggestions = $state<FacetCount[]>([]);
	let cursor = $state(-1);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let request: AbortController | undefined;

	function closeSuggestions() {
		clearTimeout(timer);
		request?.abort();
		openField = null;
		suggestions = [];
		cursor = -1;
	}

	function suggest(field: FacetField, delay = 180) {
		clearTimeout(timer);
		request?.abort();
		if (openField !== field) {
			openField = field;
			suggestions = [];
		}
		cursor = -1;
		timer = setTimeout(async () => {
			const ctl = new AbortController();
			request = ctl;
			try {
				const p = new URLSearchParams({ type: field, q: draft[field], limit: '8' });
				const res = await fetch(`/api/facets?${p}`, { signal: ctl.signal });
				const body: { items?: FacetCount[] } = res.ok ? await res.json() : {};
				if (!ctl.signal.aborted && openField === field) suggestions = body.items ?? [];
			} catch {
				// Suggestions are optional: typing a name by hand still filters.
				if (!ctl.signal.aborted) suggestions = [];
			}
		}, delay);
	}

	function choose(field: FacetField, value: string) {
		draft[field] = value;
		closeSuggestions();
		run();
	}

	function onFacetKey(e: KeyboardEvent, field: FacetField) {
		if (e.key === 'Escape' && openField) {
			e.preventDefault();
			closeSuggestions();
		} else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
			e.preventDefault();
			if (openField !== field) return suggest(field, 0);
			const n = suggestions.length;
			if (n) cursor = e.key === 'ArrowDown' ? (cursor + 1) % n : (cursor <= 0 ? n : cursor) - 1;
		} else if (e.key === 'Enter' && openField === field && suggestions[cursor]) {
			e.preventDefault();
			choose(field, suggestions[cursor].name);
		}
	}

	/* ---------- results ---------- */

	// The server reads at most this many rows, so totals at the limit are minimums.
	const BLOCK_CAP = 1500;
	const FILM_CAP = 250;

	const capped = $derived(
		!!search &&
			(search.used_blocks
				? search.total_occurrences >= BLOCK_CAP
				: search.total_matching_scripts >= FILM_CAP)
	);
	const offset = $derived(Math.max(Number(page.url.searchParams.get('offset')) || 0, 0));
	const PAGE_SIZE = 50;

	const pageTitle = $derived.by(() => {
		if (landing) return 'ScriptGrep: search inside movie screenplays';
		const bits = [data.filters.q, ...activeFilters.map((f) => data.filters[f])].filter(Boolean);
		return `${bits.join(', ')} | ScriptGrep`;
	});

	const topGroups = $derived(
		(
			[
				['Directors', 'director', data.stats.top_directors],
				['Studios', 'studio', data.stats.top_studios],
				['Distributors', 'distributor', data.stats.top_distributors],
				['Genres', 'genre', data.stats.genres]
			] as Array<[string, FilterField, FacetCount[]]>
		).filter(([, , items]) => items.length > 0)
	);

	function creditRows(r: ScriptSearchResult): Array<[string, FilterField, string[]]> {
		const rows: Array<[string, FilterField, string[]]> = [
			['Director', 'director', r.directors],
			['Cast', 'actor', r.actors.slice(0, 6)],
			['Studio', 'studio', r.studios],
			['Distributor', 'distributor', r.distributors],
			['Publisher', 'publisher', r.publishers],
			['Genre', 'genre', r.genres]
		];
		return rows.filter(([, , values]) => values.length > 0);
	}
</script>

<svelte:window onkeydown={onWindowKey} />

<svelte:head>
	<title>{pageTitle}</title>
	<meta
		name="description"
		content="Full-text search across movie screenplays from IMSDb. Combine phrases with director, actor, studio, year, character and scene filters."
	/>
	<noscript
		><style>
			.panel.panel {
				display: block;
			}
		</style></noscript
	>
</svelte:head>

{#snippet query(q: string)}{#each tokens(q) as s, i (i)}{#if s.cls}<span class="tok {s.cls}"
				>{s.text}</span
			>{:else}{s.text}{/if}{/each}{/snippet}

{#snippet chip(field: FilterField, value: string, count?: number)}
	<a
		class="chip stock-{FIELDS[field].stock}"
		href={withFilter(field, value)}
		aria-current={isActive(field, value) ? 'true' : undefined}
		title="Filter by {FIELDS[field].label.toLowerCase()}: {value}"
		>{value}{#if count !== undefined}<span class="num">{fmt(count)}</span>{/if}</a
	>
{/snippet}

{#snippet facetInput(field: FacetField, placeholder: string)}
	<div class="field">
		<label for="f-{field}">{FIELDS[field].label}</label>
		<div class="combo">
			<input
				id="f-{field}"
				name={field}
				form="search"
				type="text"
				autocomplete="off"
				spellcheck="false"
				{placeholder}
				role="combobox"
				aria-autocomplete="list"
				aria-expanded={openField === field && suggestions.length > 0}
				aria-controls="list-{field}"
				aria-activedescendant={openField === field && cursor >= 0
					? `opt-${field}-${cursor}`
					: undefined}
				bind:value={draft[field]}
				oninput={() => suggest(field)}
				onfocus={() => suggest(field, 60)}
				onblur={closeSuggestions}
				onkeydown={(e) => onFacetKey(e, field)}
			/>
			<ul
				id="list-{field}"
				role="listbox"
				aria-label="{FIELDS[field].label} suggestions"
				hidden={openField !== field || suggestions.length === 0}
			>
				{#if openField === field}
					{#each suggestions as s, i (s.name)}
						<li
							id="opt-{field}-{i}"
							role="option"
							aria-selected={i === cursor}
							onpointerdown={(e) => e.preventDefault()}
							onclick={() => choose(field, s.name)}
							onkeydown={null}
							tabindex="-1"
						>
							<span>{s.name}</span><span class="num">{fmt(s.count)}</span>
						</li>
					{/each}
				{/if}
			</ul>
		</div>
	</div>
{/snippet}

{#snippet textInput(field: 'year' | 'character' | 'spoken_by' | 'scene', placeholder: string)}
	<div class="field">
		<label for="f-{field}">{FIELDS[field].label}</label>
		<input
			id="f-{field}"
			name={field}
			form="search"
			type="text"
			autocomplete="off"
			spellcheck="false"
			{placeholder}
			bind:value={draft[field]}
		/>
	</div>
{/snippet}

{#snippet searchForm()}
	<form id="search" method="GET" action="/" role="search" {onsubmit}>
		<div class="bar">
			<div class={['editor script', { enhanced }]}>
				<!-- The coloured copy sits under a transparent textarea and sets its height. -->
				<div class="ghost" aria-hidden="true">
					{#if draft.mode === 'smart'}{@render query(draft.q)}{:else}{draft.q}{/if}&#8203;
				</div>
				<textarea
					bind:this={queryBox}
					bind:value={draft.q}
					name="q"
					rows="1"
					aria-label="Search screenplays"
					aria-keyshortcuts="/"
					placeholder={'scene:"INT. BAR" "whiskey"'}
					enterkeyhint="search"
					autocomplete="off"
					autocapitalize="off"
					spellcheck="false"
					onkeydown={onQueryKey}
				></textarea>
				<kbd aria-hidden="true" title="Press / to search">/</kbd>
			</div>
			<button class="btn solid" type="submit">{loading ? 'Searching' : 'Search'}</button>
		</div>
		{#each CARRIED as f (f)}
			{#if draft[f]}<input type="hidden" name={f} value={draft[f]} />{/if}
		{/each}
		<div class="tools">
			<fieldset class="segmented scope stock-page">
				<legend class="visually-hidden">Filter spoken lines or action</legend>
				{#each TYPES as t (t.value)}
					<label title={t.hint}>
						<input
							type="radio"
							name="type"
							value={t.value}
							bind:group={draft.type}
							onchange={() => (search || draft.q.trim()) && run()}
						/><span>{t.label}</span>
					</label>
				{/each}
			</fieldset>
			<fieldset class="segmented">
				<legend class="visually-hidden">Search mode</legend>
				{#each MODES as m (m.value)}
					<label title={m.hint}>
						<input
							type="radio"
							name="mode"
							value={m.value}
							bind:group={draft.mode}
							onchange={() => search && run()}
						/><span>{m.label}</span>
					</label>
				{/each}
			</fieldset>
			<button
				class="btn toggle"
				type="button"
				aria-controls="filters"
				aria-expanded={panel ?? undefined}
				onclick={togglePanel}
			>
				Filters{#if activeFilters.length}<span class="badge num">{activeFilters.length}</span>{/if}
			</button>
		</div>
	</form>
	<details class="syntax">
		<summary>Query syntax</summary>
		<div class="syntax-grid sheet">
			{#each SYNTAX as group (group.heading)}
				<section>
					<h3>{group.heading}</h3>
					<dl>
						{#each group.rows as [code, meaning] (code)}
							<dt class="script">{@render query(code)}</dt>
							<dd>{meaning}</dd>
						{/each}
					</dl>
				</section>
			{/each}
			<p>
				Without any syntax, your words are searched as one exact phrase. Put quotes around phrases
				that contain “and”, “or” or “not”.
			</p>
		</div>
	</details>
{/snippet}

{#snippet filterPanel()}
	<aside
		id="filters"
		class={['panel', { open: panel === true, closed: panel === false }]}
		aria-label="Filters"
		bind:this={panelEl}
	>
		<div class="groups">
			<fieldset class="stock-people">
				<legend>People</legend>
				{@render facetInput('director', 'Christopher Nolan')}
				{@render facetInput('actor', 'Keanu Reeves')}
				{@render facetInput('writer', 'Nora Ephron')}
			</fieldset>
			<fieldset class="stock-company">
				<legend>Companies</legend>
				{@render facetInput('studio', 'Warner Bros')}
				{@render facetInput('distributor', 'Miramax')}
				{@render facetInput('publisher', 'Marvel')}
			</fieldset>
			<fieldset class="stock-film">
				<legend>The film</legend>
				<div class="field">
					<label for="f-genre">Genre</label>
					<select
						id="f-genre"
						name="genre"
						form="search"
						bind:value={draft.genre}
						onchange={() => run()}
					>
						<option value="">Any genre</option>
						{#if data.filters.genre && !data.stats.genres.some((g) => g.name === data.filters.genre)}
							<option value={data.filters.genre}>{data.filters.genre}</option>
						{/if}
						{#each data.stats.genres as g (g.name)}
							<option value={g.name}>{g.name} ({fmt(g.count)})</option>
						{/each}
					</select>
				</div>
				{@render textInput('year', '1999 or 1990..2005')}
				<p class="hint">Also takes &gt;=2010 or 1990s</p>
			</fieldset>
			<fieldset class="stock-page">
				<legend>On the page</legend>
				{@render textInput('character', 'MORPHEUS')}
				{@render textInput('spoken_by', 'Heath Ledger')}
				{@render textInput('scene', 'INT. BAR')}
			</fieldset>
		</div>
		<div class="apply">
			<button class="btn solid" type="submit" form="search">Apply filters</button>
			{#if activeFilters.length}
				<a href={searchHref({ q: data.filters.q, mode: data.filters.mode, sort: data.filters.sort })}
					>Clear all</a
				>
			{/if}
		</div>
	</aside>
{/snippet}

{#snippet pills()}
	{#if activeFilters.length}
		<ul class="pills" aria-label="Active filters">
			{#each activeFilters as f (f)}
				<li>
					<a
						class="chip stock-{FIELDS[f].stock}"
						href={without(f)}
						aria-label="Remove filter {FIELDS[f].label}: {data.filters[f]}"
					>
						<span>{FIELDS[f].label}: {data.filters[f]}</span>
						<svg viewBox="0 0 10 10" width="9" height="9" aria-hidden="true"
							><path d="M1 1l8 8M9 1L1 9" stroke="currentColor" stroke-width="1.6" /></svg
						>
					</a>
				</li>
			{/each}
		</ul>
	{/if}
{/snippet}

{#snippet card(r: ScriptSearchResult, usedBlocks: boolean)}
	<article>
		<header>
			<h2><a href={readerHref(r.id)}>{displayTitle(r.title)}</a></h2>
			<p class="facts num">
				{#if r.release_year}<span>{r.release_year}</span>{/if}
				{#if r.mpaa_rating}<span class="mpaa">{r.mpaa_rating}</span>{/if}
				<span>{plural(r.word_count, 'word')}</span>
			</p>
			{#if usedBlocks}<p class="hits num">{plural(r.match_count, 'hit')}</p>{/if}
		</header>

		{#if creditRows(r).length}
			<dl class="credits">
				{#each creditRows(r) as [label, field, values] (field)}
					<div>
						<dt>{label}</dt>
						<dd>
							{#each values as v, i (i)}{@render chip(field, v)}{/each}
						</dd>
					</div>
				{/each}
			</dl>
		{/if}

		{#if r.occurrences.length}
			<ol class="occurrences">
				{#each r.occurrences as o (o.block_id)}
					<li>
						<a class="script" href={readerHref(r.id, o.line_start)}>
							<span class="line num">L{o.line_start}</span>
							<span class="body">
								{#if o.scene}<span class="scene">{o.scene}</span>{/if}
								{#if o.block_type === 'dialogue'}
									{#if o.speaker}<span class="speaker">{o.speaker}</span>{/if}
									<!-- snippet_html is escaped on the server; only <mark> survives. -->
									<span class="speech">{@html o.snippet_html}</span>
								{:else}
									<span class="action">{@html o.snippet_html}</span>
								{/if}
							</span>
						</a>
					</li>
				{/each}
			</ol>
			{#if r.match_count > r.occurrences.length}
				<p class="more num">
					<a href={readerHref(r.id)}>{plural(r.match_count - r.occurrences.length, 'more hit')} in this script</a>
				</p>
			{/if}
		{/if}

		<nav class="out-links" aria-label="Links for {displayTitle(r.title)}">
			<a href={readerHref(r.id, r.occurrences[0]?.line_start)}>Read in ScriptGrep</a>
			{#if r.script_url}
				<a href={r.script_url} target="_blank" rel="noopener noreferrer">Original script on IMSDb</a>
			{/if}
			<a href={r.detail_url} target="_blank" rel="noopener noreferrer">Movie page on IMSDb</a>
			{#if r.imdb_id}
				<a
					href="https://www.imdb.com/title/{r.imdb_id}/"
					target="_blank"
					rel="noopener noreferrer">IMDb</a
				>
			{/if}
		</nav>
	</article>
{/snippet}

{#if landing}
	<div class="wrap">
		<section class="cover sheet">
			<div class="binding" aria-hidden="true"><i class="brad"></i><i></i><i class="brad"></i></div>
			<h1>Find the line.</h1>
			<p class="lede">
				Search the dialogue, action and scene headings inside movie screenplays, then narrow by who
				made the film and who says the words.
			</p>
			{#if data.searchError}
				<div class="notice" role="alert">
					<p>The script index can’t be reached right now, so searches won’t return anything.</p>
					<p>{data.searchError}</p>
				</div>
			{/if}
			{@render searchForm()}
			{@render filterPanel()}

			<h2>Searches to try</h2>
			<ul class="examples">
				{#each EXAMPLES as ex (ex.q)}
					<li>
						<a href={searchHref({ q: ex.q })}>
							<span class="script">{@render query(ex.q)}</span>
							<span class="means">{ex.means}</span>
						</a>
					</li>
				{/each}
			</ul>
		</section>

		{#if data.stats.indexed_scripts > 0}
			<section class="corpus num" aria-label="What’s in the index">
				<p>
					<strong>{fmt(data.stats.indexed_scripts)}</strong>
					{data.stats.indexed_scripts === 1 ? 'screenplay' : 'screenplays'},
					<strong>{fmt(data.stats.enriched_scripts)}</strong> enriched from Wikidata and TMDB.
					<strong>{fmt(data.stats.total_blocks)}</strong> passages of dialogue and action.
					<strong>{fmt(data.stats.total_words)}</strong> words.
				</p>
			</section>
		{/if}

		{#if topGroups.length}
			<div class="index">
				{#each topGroups as [heading, field, items] (field)}
					<section>
						<h2>{heading}</h2>
						<ul>
							{#each items.slice(0, 14) as it (it.name)}
								<li>{@render chip(field, it.name, it.count)}</li>
							{/each}
						</ul>
					</section>
				{/each}
			</div>
		{/if}
	</div>
{:else}
	<div class="wrap">
		<h1 class="visually-hidden">Search results</h1>
		{@render searchForm()}
		<div class={['layout', { wide: panel === false }]}>
			{@render filterPanel()}
			<div class="results" aria-busy={loading}>
				{@render pills()}
				{#if !search || search.error}
					<div class="notice" role="alert">
						<h2>That search didn’t run</h2>
						<p>{data.searchError || search?.error}</p>
						<p>
							Check for unclosed quotes or brackets, or look at the query syntax above. If you want to
							search your text exactly as typed, switch to Exact phrase.
						</p>
					</div>
				{:else}
					<div class="summary">
						<p class="num" role="status">
							{#if search.used_blocks}
								<strong
									>{fmt(search.total_occurrences)}{capped ? '+' : ''}
									{search.total_occurrences === 1 ? 'hit' : 'hits'}</strong
								>
								in {plural(search.total_matching_scripts, 'screenplay')}
							{:else}
								<strong
									>{fmt(search.total_matching_scripts)}{capped ? '+' : ''}
									{search.total_matching_scripts === 1 ? 'screenplay' : 'screenplays'}</strong
								>
							{/if}
							<span class="latency">{search.elapsed_ms.toFixed(1)} ms</span>
						</p>
						<label>
							Sort by
							<select name="sort" form="search" bind:value={draft.sort} onchange={() => run()}>
								<option value="matches">Most hits</option>
								<option value="relevance">Relevance</option>
								<option value="year">Newest film</option>
								<option value="title">Title</option>
							</select>
						</label>
					</div>

					{#if search.results.length}
						<div class="stack sheet">
							{#each search.results as r (r.id)}
								{@render card(r, search.used_blocks)}
							{/each}
						</div>
						{#if search.total_matching_scripts > search.results.length}
							<nav class="pager num" aria-label="Result pages">
								{#if offset > 0}
									<a class="btn" href={searchHref(data.filters, offset - PAGE_SIZE)}>Previous</a>
								{/if}
								<span
									>{fmt(offset + 1)} to {fmt(offset + search.results.length)} of {fmt(
										search.total_matching_scripts
									)}</span
								>
								{#if offset + search.results.length < search.total_matching_scripts}
									<a class="btn" href={searchHref(data.filters, offset + PAGE_SIZE)}>Next</a>
								{/if}
							</nav>
						{/if}
					{:else}
						<div class="empty sheet">
							<h2>No screenplay matches that</h2>
							<p>
								{#if activeFilters.length}
									Remove a filter above to widen the search, or try one of these.
								{:else}
									Try fewer words, or swap an exact phrase for NEAR. These searches show how.
								{/if}
							</p>
							<ul class="examples">
								{#each EXAMPLES.slice(0, 3) as ex (ex.q)}
									<li>
										<a href={searchHref({ q: ex.q })}>
											<span class="script">{@render query(ex.q)}</span>
											<span class="means">{ex.means}</span>
										</a>
									</li>
								{/each}
							</ul>
						</div>
					{/if}
				{/if}
			</div>
		</div>
	</div>
{/if}

<style>
	.script {
		font-family: var(--script);
	}

	/* ---------- search form ---------- */

	form {
		display: grid;
		gap: 0.75rem;
	}
	.bar {
		display: flex;
		background: var(--sheet);
		border: 2px solid var(--ink);
		border-radius: 4px;
	}
	.bar:focus-within {
		outline: 2px solid var(--signal);
		outline-offset: 2px;
	}
	.editor {
		position: relative;
		display: grid;
		flex: 1;
		min-width: 0;
		font-size: 1.125rem;
		line-height: 1.6;
	}
	.editor > .ghost,
	.editor > textarea {
		grid-area: 1 / 1;
		width: 100%;
		margin: 0;
		padding: 0.8rem 2.75rem 0.7rem 1rem;
		border: 0;
		font: inherit;
		letter-spacing: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		word-break: normal;
	}
	.ghost {
		visibility: hidden;
		pointer-events: none;
	}
	.editor > textarea {
		position: relative;
		height: 100%;
		background: none;
		outline: none;
		resize: none;
		overflow: hidden;
	}
	textarea::placeholder {
		color: var(--ink-soft);
		opacity: 1;
	}
	.enhanced .ghost {
		visibility: visible;
	}
	.enhanced textarea {
		color: transparent;
		caret-color: var(--ink);
	}
	.enhanced textarea::selection {
		background: color-mix(in srgb, var(--signal) 35%, transparent);
	}
	@media (forced-colors: active) {
		.enhanced .ghost {
			visibility: hidden;
		}
		.enhanced textarea {
			color: CanvasText;
		}
	}
	kbd {
		position: absolute;
		right: 0.85rem;
		top: 0.95rem;
		width: 1.5rem;
		border: 1px solid var(--edge);
		border-radius: 3px;
		color: var(--ink-soft);
		font: 0.875rem/1.45 var(--script);
		text-align: center;
		pointer-events: none;
	}
	.editor:focus-within kbd {
		display: none;
	}
	.bar .btn {
		border-radius: 0;
		border: 0;
		min-width: 7.5rem;
		font-size: 1rem;
	}

	.tools {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.6rem 0.75rem;
	}
	.tools .toggle {
		margin-left: auto;
	}
	.segmented.scope {
		border-color: var(--stock-line);
	}
	.segmented.scope input:checked + span {
		background: var(--stock);
		color: var(--stock-ink);
	}
	.badge {
		min-width: 1.35rem;
		padding: 0 0.3rem;
		background: var(--ink);
		color: var(--sheet);
		border-radius: 2px;
		font-size: 0.8125rem;
		text-align: center;
	}

	.segmented {
		display: inline-flex;
		margin: 0;
		padding: 0;
		border: 1px solid var(--edge);
		border-radius: 3px;
		background: var(--sheet);
	}
	.segmented label {
		position: relative;
		flex: 1;
		cursor: pointer;
	}
	.segmented input {
		position: absolute;
		inset: 0;
		margin: 0;
		opacity: 0;
		cursor: pointer;
	}
	.segmented span {
		display: block;
		padding: 0.5rem 0.8rem;
		border-radius: 2px;
		font-size: 0.875rem;
		font-weight: 500;
		line-height: 1.5;
		text-align: center;
		white-space: nowrap;
	}
	.segmented input:checked + span {
		background: var(--ink);
		color: var(--sheet);
	}
	.segmented input:focus-visible + span {
		outline: 2px solid var(--signal);
		outline-offset: 2px;
	}

	/* ---------- cheat-sheet ---------- */

	.syntax {
		margin-top: 0.25rem;
	}
	.syntax summary {
		width: fit-content;
		padding-block: 0.5rem;
		font-weight: 500;
		cursor: pointer;
	}
	.syntax-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 19rem), 1fr));
		gap: 1.75rem 2.5rem;
		padding: 1.5rem;
	}
	.syntax-grid h3 {
		margin-bottom: 0.75rem;
		font-size: 1.375rem;
	}
	.syntax-grid dt {
		font-size: 0.9375rem;
	}
	.syntax-grid dd {
		margin-bottom: 0.6rem;
		color: var(--ink-soft);
		font-size: 0.875rem;
	}
	.syntax-grid p {
		align-self: end;
		max-width: 44ch;
		font-size: 0.875rem;
	}

	/* ---------- filter panel ---------- */

	.panel {
		display: none;
		transition:
			opacity 160ms,
			translate 200ms var(--ease);
	}
	.panel.open {
		display: block;
	}
	@starting-style {
		.panel.open {
			opacity: 0;
			translate: 0 -0.5rem;
		}
	}
	.groups {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 13rem), 1fr));
		gap: 1.5rem;
	}
	.panel fieldset:not(.segmented) {
		display: grid;
		align-content: start;
		gap: 0.7rem;
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}
	.panel fieldset:not(.segmented) > legend {
		width: 100%;
		margin-bottom: 0.7rem;
		padding: 0.25rem 0.6rem;
		background: var(--stock);
		color: var(--stock-ink);
		border-radius: 2px;
		font-weight: 600;
	}
	.field label {
		display: block;
		margin-bottom: 0.2rem;
		color: var(--ink-soft);
		font-size: 0.8125rem;
	}
	.field input,
	.field select,
	.summary select {
		width: 100%;
		min-height: 2.375rem;
		padding: 0.35rem 0.6rem;
		background: var(--sheet);
		border: 1px solid var(--edge);
		border-radius: 3px;
	}
	.field input::placeholder {
		color: var(--ink-soft);
		opacity: 0.75;
	}
	.field input:focus-visible,
	.field select:focus-visible {
		outline-offset: 0;
	}
	.hint {
		margin-top: -0.35rem;
		color: var(--ink-soft);
		font-size: 0.8125rem;
	}
	.combo {
		position: relative;
	}
	.combo ul {
		position: absolute;
		z-index: 20;
		inset: calc(100% + 4px) 0 auto;
		max-height: 18rem;
		overflow-y: auto;
		overscroll-behavior: contain;
		background: var(--sheet);
		border: 1px solid var(--ink);
		border-radius: 3px;
	}
	.combo li {
		display: flex;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 0.45rem 0.6rem;
		font-size: 0.875rem;
		cursor: pointer;
	}
	.combo li .num {
		color: var(--ink-soft);
	}
	.combo li[aria-selected='true'] {
		background: var(--stock);
		color: var(--stock-ink);
	}
	@media (hover: hover) {
		.combo li:hover {
			background: var(--stock);
			color: var(--stock-ink);
		}
	}
	.combo li[aria-selected='true'] .num,
	.combo li:hover .num {
		color: inherit;
	}
	.apply {
		display: flex;
		align-items: center;
		gap: 1.25rem;
		margin-top: 1.25rem;
	}

	/* ---------- landing ---------- */

	.cover {
		position: relative;
		padding: clamp(1.75rem, 5vw, 4rem) clamp(1.1rem, 5vw, 4.5rem) clamp(1.75rem, 4vw, 3.5rem);
		padding-left: clamp(1.1rem, 11vw, 9rem);
	}
	.cover h1 {
		font-size: clamp(4rem, 13vw, 10.5rem);
		line-height: 0.88;
		letter-spacing: -0.035em;
		margin-left: -0.04em;
	}
	.lede {
		max-width: 54ch;
		margin-block: clamp(1.25rem, 2.5vw, 2rem);
		font-size: 1.0625rem;
	}
	.cover > .notice {
		margin-bottom: 1.25rem;
		background: var(--sheet-sunk);
	}
	.cover > .panel {
		margin-top: 1rem;
	}
	.cover > h2 {
		margin: 2.25rem 0 0.5rem;
		font-size: 1.75rem;
	}

	/* Three punched holes, brads in the top and bottom: how scripts are bound. */
	.binding {
		position: absolute;
		inset: 0 auto 0 0;
		width: clamp(0rem, 9vw, 7.5rem);
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: space-between;
		padding-block: 4.5rem;
	}
	.binding i {
		width: 1.5rem;
		aspect-ratio: 1;
		border-radius: 50%;
		background: var(--desk);
		box-shadow: inset 0 1px 2px light-dark(rgb(28 27 24 / 0.4), rgb(0 0 0 / 0.7));
	}
	.binding .brad {
		width: 1.9rem;
		background: linear-gradient(
			135deg,
			light-dark(#dcb868, #dfa658),
			var(--brass) 45%,
			light-dark(#94701f, #95612a)
		);
		box-shadow:
			inset 0 0 0 1.5px light-dark(rgb(90 62 10 / 0.35), rgb(60 30 5 / 0.45)),
			0 1px 2px rgb(0 0 0 / 0.4);
	}

	.examples a {
		display: grid;
		grid-template-columns: minmax(0, 1.35fr) minmax(0, 1fr);
		align-items: baseline;
		gap: 0.25rem 2rem;
		padding-block: 0.8rem;
		border-top: 1px solid var(--rule);
		text-decoration: none;
	}
	.examples .script {
		font-size: 1rem;
		line-height: 1.55;
	}
	.examples .means {
		color: var(--ink-soft);
	}
	@media (hover: hover) {
		.examples a:hover .means {
			color: var(--ink);
			text-decoration: underline;
			text-decoration-color: var(--edge);
		}
	}

	.corpus {
		padding-block: clamp(2.5rem, 6vw, 4.5rem);
	}
	.corpus p {
		max-width: 34ch;
		color: var(--ink-soft);
		text-wrap: balance;
		font: 400 clamp(1.75rem, 4vw, 3rem) / 1.15 var(--serif);
		letter-spacing: -0.015em;
	}
	.corpus strong {
		color: var(--ink);
		font-weight: 400;
	}

	.index {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 24rem), 1fr));
		gap: 2.25rem 3rem;
	}
	.index h2 {
		margin-bottom: 0.75rem;
		font-size: 1.75rem;
	}
	.index ul,
	.pills {
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
	}

	/* ---------- results ---------- */

	.layout {
		display: grid;
		gap: 1.25rem;
		margin-top: 0.75rem;
	}
	.results {
		min-width: 0;
		transition: opacity 150ms;
	}
	.results[aria-busy='true'] {
		opacity: 0.55;
	}
	.pills {
		margin-bottom: 0.9rem;
	}
	.pills .chip {
		align-items: center;
	}
	.summary {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1.5rem;
		margin-bottom: 0.75rem;
	}
	.summary strong {
		font-weight: 600;
	}
	.latency {
		margin-left: 0.6rem;
		padding: 0.1rem 0.4rem;
		border: 1px solid var(--edge);
		border-radius: 2px;
		color: var(--ink-soft);
		font-size: 0.8125rem;
	}
	.summary label {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		color: var(--ink-soft);
		font-size: 0.875rem;
		white-space: nowrap;
	}
	.summary select {
		color: var(--ink);
	}

	article {
		display: grid;
		gap: 1rem;
		padding: clamp(1.25rem, 3vw, 2rem);
	}
	article + article {
		border-top: 1px solid var(--rule);
	}
	article header {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.25rem 1rem;
	}
	article h2 {
		font-size: clamp(1.75rem, 3.2vw, 2.375rem);
	}
	article h2 a {
		text-decoration: none;
	}
	@media (hover: hover) {
		article h2 a:hover {
			text-decoration: underline;
			text-decoration-thickness: 1px;
		}
	}
	.facts {
		display: flex;
		align-items: baseline;
		gap: 0.9rem;
		color: var(--ink-soft);
		font-size: 0.875rem;
	}
	.mpaa {
		padding: 0 0.35rem;
		border: 1px solid currentColor;
		border-radius: 1px;
		font-size: 0.75rem;
		font-weight: 600;
	}
	.hits {
		margin-left: auto;
		padding: 0.15rem 0.5rem;
		background: var(--marker);
		color: var(--marker-ink);
		border-radius: 2px;
		font-size: 0.875rem;
		font-weight: 600;
	}

	.credits {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem 1.5rem;
	}
	.credits div {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.35rem;
		min-width: 0;
	}
	.credits dt {
		margin-right: 0.15rem;
		color: var(--ink-soft);
		font-size: 0.8125rem;
	}
	.credits dd {
		display: flex;
		flex-wrap: wrap;
		gap: 0.35rem;
		min-width: 0;
	}

	.occurrences {
		background: var(--sheet-sunk);
	}
	.occurrences li + li {
		border-top: 1px solid var(--rule);
	}
	.occurrences a {
		display: grid;
		grid-template-columns: 4.5rem minmax(0, 1fr);
		padding: 0.8rem 1rem 0.75rem 0;
		line-height: 1.4;
		text-decoration: none;
	}
	.occurrences a:focus-visible {
		outline-offset: -2px;
	}
	@media (hover: hover) {
		.occurrences a:hover {
			box-shadow: inset 3px 0 0 var(--ink);
		}
		.occurrences a:hover .line {
			color: var(--ink);
		}
	}
	.line {
		padding-right: 1rem;
		color: var(--ink-soft);
		font-size: 0.875rem;
		line-height: 1.6;
		text-align: right;
	}
	.body > span {
		display: block;
	}
	.body > .scene {
		width: fit-content;
		margin-bottom: 0.4rem;
		padding: 0.1rem 0.4rem 0;
		background: var(--page);
		color: var(--page-ink);
		font-size: 0.875rem;
		font-weight: 700;
	}
	/* Standard screenplay columns: cue at 20 characters, dialogue at 10. */
	.speaker {
		padding-left: 20ch;
		font-weight: 700;
	}
	.speech {
		max-width: 50ch;
		padding-left: 10ch;
	}
	.action {
		max-width: 62ch;
	}
	.more {
		font-size: 0.875rem;
	}

	.pager {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 1.25rem;
		padding-block: 1.75rem 0;
	}
	.notice {
		display: grid;
		gap: 0.6rem;
	}
	.notice p {
		max-width: 65ch;
	}
	.empty {
		padding: clamp(1.25rem, 4vw, 2.5rem);
	}
	.empty p {
		margin-block: 0.75rem 1.5rem;
	}

	@media (min-width: 60.01rem) {
		.layout {
			grid-template-columns: 16rem minmax(0, 1fr);
			gap: 2rem;
			margin-top: 1rem;
		}
		.layout.wide {
			grid-template-columns: minmax(0, 1fr);
		}
		.layout > .panel:not(.closed) {
			display: block;
		}
		.layout > .panel .groups {
			grid-template-columns: minmax(0, 1fr);
		}
	}

	@media (max-width: 44rem) {
		.cover {
			margin-inline: calc(var(--gutter) * -1);
			padding-inline: var(--gutter);
		}
		.binding {
			display: none;
		}
		.bar {
			flex-direction: column;
		}
		.bar .btn {
			min-height: 3rem;
		}
		.editor > .ghost,
		.editor > textarea {
			padding-inline: 0.8rem;
		}
		kbd {
			display: none;
		}
		.tools {
			gap: 0.5rem;
		}
		.tools .segmented span {
			padding-inline: 0.5rem;
		}
		.tools .btn {
			padding-inline: 0.7rem;
		}
		.field input,
		.field select,
		.summary select {
			min-height: 2.75rem;
			font-size: 1rem;
		}
		.examples a {
			grid-template-columns: minmax(0, 1fr);
		}
		.occurrences {
			margin-inline: calc(clamp(1.25rem, 3vw, 2rem) * -1);
		}
		.occurrences a {
			grid-template-columns: 3.9rem minmax(0, 1fr);
		}
		.line {
			padding-right: 0.7rem;
		}
		.speaker {
			padding-left: 8ch;
		}
		.speech {
			padding-left: 3ch;
		}
		.stack {
			margin-inline: calc(var(--gutter) * -1);
		}
	}
</style>
