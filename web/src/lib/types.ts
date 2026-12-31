export interface FacetCount {
	name: string;
	count: number;
}

export interface CorpusStats {
	indexed_scripts: number;
	enriched_scripts: number;
	total_blocks: number;
	total_words: number;
	year_min: number | null;
	year_max: number | null;
	genres: FacetCount[];
	top_directors: FacetCount[];
	top_actors: FacetCount[];
	top_studios: FacetCount[];
	top_distributors: FacetCount[];
	top_publishers: FacetCount[];
}

export interface BlockOccurrence {
	block_id: number;
	line_start: number;
	line_end: number;
	scene: string;
	speaker: string;
	block_type: 'dialogue' | 'action' | string;
	excerpt: string;
	snippet_html: string;
}

export interface ScriptSearchResult {
	id: number;
	title: string;
	release_year: number | null;
	mpaa_rating: string;
	script_date: string;
	directors: string[];
	writers: string[];
	actors: string[];
	studios: string[];
	distributors: string[];
	publishers: string[];
	genres: string[];
	imdb_id: string;
	detail_url: string;
	script_url: string;
	word_count: number;
	match_count: number;
	occurrences: BlockOccurrence[];
}

export interface SearchResponse {
	query: string;
	mode: 'smart' | 'phrase' | 'fts';
	fts_expr: string;
	used_blocks: boolean;
	elapsed_ms: number;
	total_matching_scripts: number;
	total_occurrences: number;
	results: ScriptSearchResult[];
	error?: string;
}

export interface CastCredit {
	name: string;
	character: string;
}

export interface ScriptDetail {
	id: number;
	title: string;
	release_year: number | null;
	runtime_minutes: number | null;
	mpaa_rating: string;
	draft_info: string;
	script_date: string;
	directors: string[];
	writers: string[];
	producers: string[];
	cast: CastCredit[];
	studios: string[];
	distributors: string[];
	publishers: string[];
	genres: string[];
	imdb_id: string;
	detail_url: string;
	script_url: string;
	word_count: number;
	script_text: string;
}

export interface SearchFilters {
	q: string;
	mode: 'smart' | 'phrase' | 'fts';
	sort: 'matches' | 'relevance' | 'year' | 'title';
	director: string;
	actor: string;
	writer: string;
	producer: string;
	studio: string;
	distributor: string;
	publisher: string;
	company: string;
	genre: string;
	title: string;
	year: string;
	rating: string;
	character: string;
	spoken_by: string;
	scene: string;
	type: '' | 'dialogue' | 'action';
}
