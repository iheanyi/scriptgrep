<script lang="ts">
	import '../app.css';
	import { onMount, type Snippet } from 'svelte';

	let { children }: { children: Snippet } = $props();

	type Theme = 'paper' | 'darkroom';
	const THEMES: Array<{ id: Theme; label: string }> = [
		{ id: 'paper', label: 'Paper' },
		{ id: 'darkroom', label: 'Darkroom' }
	];

	// Runs from <head> before first paint, so the stored theme never flashes.
	const themeScript =
		'<script>(function(){var t;try{t=localStorage.getItem("scriptgrep-theme")}catch(e){}' +
		'if(t!=="paper"&&t!=="darkroom")t=matchMedia("(prefers-color-scheme: dark)").matches?"darkroom":"paper";' +
		'document.documentElement.dataset.theme=t})()</' +
		'script>';

	const favicon =
		'data:image/svg+xml,' +
		encodeURIComponent(
			'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><path fill="#ecd28e" d="M5 1h22v30H5z"/><circle cx="11" cy="7" r="2.6" fill="#7d5a16"/><circle cx="11" cy="25" r="2.6" fill="#7d5a16"/><path stroke="#443200" stroke-width="2" d="M16 13h7M16 17h7"/></svg>'
		);

	// Pressed styling comes from CSS on [data-theme]; this only feeds aria-pressed.
	let theme = $state<Theme | null>(null);

	onMount(() => {
		theme = document.documentElement.dataset.theme === 'darkroom' ? 'darkroom' : 'paper';
	});

	function setTheme(next: Theme) {
		theme = next;
		document.documentElement.dataset.theme = next;
		try {
			localStorage.setItem('scriptgrep-theme', next);
		} catch {
			// Storage can be blocked; the choice still applies to this page.
		}
	}
</script>

<svelte:head>
	{@html themeScript}
	<link rel="icon" href={favicon} />
</svelte:head>

<a class="skip" href="#main">Skip to content</a>

<header class="masthead wrap no-print">
	<a class="brand" href="/">ScriptGrep</a>
	<p class="source">
		Every screenplay comes from
		<a href="https://imsdb.com" target="_blank" rel="noopener noreferrer"
			>The Internet Movie Script Database (IMSDb)</a
		>
	</p>
	<div class="theme" role="group" aria-label="Theme">
		{#each THEMES as t (t.id)}
			<button
				type="button"
				data-set={t.id}
				aria-pressed={theme === null ? undefined : theme === t.id}
				onclick={() => setTheme(t.id)}>{t.label}</button
			>
		{/each}
	</div>
</header>

<!-- Searches and full scripts are heavy, so preload on press rather than hover. -->
<main id="main" tabindex="-1" data-sveltekit-preload-data="tap">
	{@render children()}
</main>

<footer class="colophon wrap no-print">
	<div>
		<h2>Scripts from IMSDb</h2>
		<p>
			All screenplays are sourced from
			<a href="https://imsdb.com" target="_blank" rel="noopener noreferrer"
				>The Internet Movie Script Database</a
			>. ScriptGrep makes them searchable and links every result back to its original page. To
			browse the whole collection, see
			<a href="https://imsdb.com/all-scripts.html" target="_blank" rel="noopener noreferrer"
				>all scripts on IMSDb</a
			>.
		</p>
	</div>
	<div>
		<h2>Credits data</h2>
		<p>
			Cast, crew, company and release details are enriched from
			<a href="https://www.wikidata.org" target="_blank" rel="noopener noreferrer">Wikidata</a>
			and
			<a href="https://www.themoviedb.org" target="_blank" rel="noopener noreferrer">TMDB</a>. This
			product uses the TMDB API but is not endorsed or certified by TMDB.
		</p>
	</div>
	<div>
		<h2>Open source &amp; rights</h2>
		<p>
			Screenplays belong to their writers and rights holders. ScriptGrep is
			<a href="https://github.com/iheanyi/scriptgrep" target="_blank" rel="noopener noreferrer"
				>open source on GitHub</a
			>
			and isn’t affiliated with IMSDb or IMDb.
		</p>
	</div>
</footer>

<style>
	.skip {
		position: absolute;
		left: 1rem;
		top: -4rem;
		z-index: 50;
		padding: 0.6rem 1rem;
		background: var(--ink);
		color: var(--sheet);
	}
	.skip:focus {
		top: 0.5rem;
	}

	.masthead {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 1.5rem;
		padding-block: 0.9rem;
	}
	.brand {
		font: 400 1.75rem/1 var(--serif);
		letter-spacing: -0.015em;
		text-decoration: none;
	}
	.source {
		color: var(--ink-soft);
		font-size: 0.875rem;
	}
	.source a {
		color: var(--ink);
	}

	.theme {
		display: flex;
		margin-left: auto;
		border: 1px solid var(--edge);
		border-radius: 3px;
	}
	.theme button {
		min-height: 2.125rem;
		padding: 0.25rem 0.75rem;
		background: none;
		border: 0;
		border-radius: 2px;
		color: var(--ink-soft);
		font-size: 0.8125rem;
		font-weight: 500;
	}
	:global([data-theme='paper']) .theme [data-set='paper'],
	:global([data-theme='darkroom']) .theme [data-set='darkroom'] {
		background: var(--ink);
		color: var(--sheet);
	}

	main {
		min-height: 60vh;
		outline: none;
	}

	.colophon {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 17rem), 1fr));
		gap: 2rem 3rem;
		padding-block: 4rem 3rem;
		color: var(--ink-soft);
		font-size: 0.875rem;
	}
	.colophon h2 {
		margin-bottom: 0.5rem;
		color: var(--ink);
		font-size: 1.375rem;
	}
	.colophon p {
		max-width: 48ch;
	}
	.colophon a {
		color: var(--ink);
	}

	@media (max-width: 44rem) {
		.source {
			order: 3;
			flex-basis: 100%;
		}
		.theme button {
			min-height: 2.5rem;
		}
	}
</style>
