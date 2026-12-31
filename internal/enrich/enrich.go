package enrich

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iheanyi/scriptgrep/internal/db"
)

const (
	UserAgent      = "ScriptGrep/1.0 (+https://github.com/iheanyi/scriptgrep; open-source-enrichment)"
	WikidataAPI    = "https://www.wikidata.org/w/api.php"
	WikidataSPARQL = "https://query.wikidata.org/sparql"
)

type Options struct {
	TMDBKey      string
	Limit        int
	OnlyMatching string
	BatchSize    int
	Workers      int
	Delay        time.Duration
	Refresh      bool
}

var (
	invertedTitleRe = regexp.MustCompile(`(?i)^(.*),\s*(The|A|An)$`)
	yearRe          = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
)

func NormalizeTitle(title string) string {
	t := strings.TrimSpace(title)
	if m := invertedTitleRe.FindStringSubmatch(t); m != nil {
		return strings.TrimSpace(m[2] + " " + m[1])
	}
	return t
}

func extractHintYear(fields ...string) int {
	for _, f := range fields {
		if m := yearRe.FindStringSubmatch(f); m != nil {
			if y, err := strconv.Atoi(m[1]); err == nil {
				return y
			}
		}
	}
	return 0
}

type EnrichedMeta struct {
	WikidataQID    string
	IMDbID         string
	TMDBID         *int64
	ReleaseYear    *int
	RuntimeMinutes *int
	MPAARating     string
	PosterURL      string
	Directors      []string
	Producers      []string
	Studios        []string
	Distributors   []string
	Publishers     []string
	Cast           []CastMember
}

type CastMember struct {
	Actor     string
	Character string
}

type rateGate struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newRateGate(d time.Duration) *rateGate {
	if d <= 0 {
		d = 120 * time.Millisecond
	}
	return &rateGate{interval: d}
}

func (g *rateGate) wait(ctx context.Context) error {
	g.mu.Lock()
	now := time.Now()
	var sleep time.Duration
	if now.Before(g.next) {
		sleep = g.next.Sub(now)
		g.next = g.next.Add(g.interval)
	} else {
		g.next = now.Add(g.interval)
	}
	g.mu.Unlock()
	if sleep <= 0 {
		return nil
	}
	t := time.NewTimer(sleep)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func getJSON(ctx context.Context, client *http.Client, targetURL string, accept string, out any) error {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", UserAgent)
		if accept != "" {
			req.Header.Set("Accept", accept)
		} else {
			req.Header.Set("Accept", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(1<<attempt)*time.Second + time.Second)
			continue
		}
		body, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			time.Sleep(time.Duration(1<<attempt)*time.Second + 1500*time.Millisecond)
			continue
		}
		if resp.StatusCode >= 400 {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body[:min(len(body), 200)]))
		}
		return json.Unmarshal(body, out)
	}
	return lastErr
}

type wdSearchResp struct {
	Search []struct {
		ID          string `json:"id"`
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"search"`
}

func scoreCandidate(qid, label, desc, naturalTitle string, hintYear int) float64 {
	l := strings.ToLower(strings.TrimSpace(label))
	d := strings.ToLower(strings.TrimSpace(desc))
	target := strings.ToLower(strings.TrimSpace(naturalTitle))

	score := 0.0
	if l == target {
		score += 50
	} else if strings.Contains(l, target) || strings.Contains(target, l) {
		score += 20
	}

	if qnum, err := strconv.Atoi(strings.TrimPrefix(qid, "Q")); err == nil {
		if qnum < 500_000 {
			score += 25
		} else if qnum < 5_000_000 {
			score += 12
		} else if qnum > 50_000_000 {
			score -= 25
		}
	}

	for _, good := range []string{"film", "movie", "motion picture", "animated feature"} {
		if strings.Contains(d, good) {
			score += 65
			break
		}
	}
	for _, bad := range []string{
		"television", "tv series", "sitcom", "miniseries", "episode",
		"novel", "book", "play", "soundtrack", "album", "song", "single",
		"video game", "franchise", "comic", "character", "short film",
	} {
		if strings.Contains(d, bad) {
			score -= 75
			break
		}
	}

	if m := yearRe.FindStringSubmatch(d); m != nil && hintYear > 0 {
		if y, err := strconv.Atoi(m[1]); err == nil {
			diff := y - hintYear
			if diff < 0 {
				diff = -diff
			}
			if diff <= 2 {
				score += 25
			} else if diff <= 6 {
				score += 12
			}
		}
	}
	return score
}

func resolveWikidataQID(ctx context.Context, client *http.Client, gate *rateGate, naturalTitle string, hintYear int) string {
	queries := []string{naturalTitle, naturalTitle + " film"}
	if idx := strings.Index(naturalTitle, ":"); idx > 0 {
		queries = append(queries, strings.TrimSpace(naturalTitle[:idx]))
	}
	bestQID := ""
	bestScore := -1e9
	for _, q := range queries {
		if err := gate.wait(ctx); err != nil {
			return ""
		}
		params := url.Values{
			"action":   {"wbsearchentities"},
			"search":   {q},
			"language": {"en"},
			"format":   {"json"},
			"limit":    {"10"},
		}
		var resp wdSearchResp
		if err := getJSON(ctx, client, WikidataAPI+"?"+params.Encode(), "application/json", &resp); err != nil {
			continue
		}
		for _, c := range resp.Search {
			sc := scoreCandidate(c.ID, c.Label, c.Description, naturalTitle, hintYear)
			if sc > bestScore {
				bestScore = sc
				bestQID = c.ID
			}
		}
		if bestScore >= 115 {
			break
		}
	}
	if bestScore >= 40 {
		return bestQID
	}
	return ""
}

type sparqlResp struct {
	Results struct {
		Bindings []map[string]struct {
			Value string `json:"value"`
		} `json:"bindings"`
	} `json:"results"`
}

func splitPipe(s string) []string {
	if s == "" {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, part := range strings.Split(s, "|") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		k := strings.ToLower(p)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, p)
	}
	return out
}

func fetchWikidataBatch(ctx context.Context, client *http.Client, qids []string) (map[string]EnrichedMeta, error) {
	if len(qids) == 0 {
		return map[string]EnrichedMeta{}, nil
	}
	vals := make([]string, len(qids))
	for i, q := range qids {
		vals[i] = "wd:" + q
	}
	query := fmt.Sprintf(`
SELECT ?film
  (SAMPLE(?imdb) AS ?imdbId)
  (SAMPLE(?tmdb) AS ?tmdbId)
  (MIN(?yr) AS ?releaseYear)
  (SAMPLE(?dur) AS ?runtime)
  (SAMPLE(?mpaaLabel) AS ?mpaaRating)
  (GROUP_CONCAT(DISTINCT ?dirLabel; separator="|") AS ?directors)
  (GROUP_CONCAT(DISTINCT ?prodLabel; separator="|") AS ?producers)
  (GROUP_CONCAT(DISTINCT ?studioLabel; separator="|") AS ?studios)
  (GROUP_CONCAT(DISTINCT ?distLabel; separator="|") AS ?distributors)
  (GROUP_CONCAT(DISTINCT ?pubLabel; separator="|") AS ?publishers)
  (GROUP_CONCAT(DISTINCT ?castPair; separator="|") AS ?castList)
WHERE {
  VALUES ?film { %s }
  OPTIONAL { ?film wdt:P345 ?imdb . }
  OPTIONAL { ?film wdt:P4947 ?tmdb . }
  OPTIONAL { ?film wdt:P577 ?date . BIND(YEAR(?date) AS ?yr) }
  OPTIONAL { ?film wdt:P2047 ?dur . }
  OPTIONAL { ?film wdt:P1657 ?mpaa . ?mpaa rdfs:label ?mpaaLabel . FILTER(LANG(?mpaaLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P57 ?dir . ?dir rdfs:label ?dirLabel . FILTER(LANG(?dirLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P162 ?prod . ?prod rdfs:label ?prodLabel . FILTER(LANG(?prodLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P272 ?studio . ?studio rdfs:label ?studioLabel . FILTER(LANG(?studioLabel) IN ("en","mul")) }
  OPTIONAL { ?film wdt:P750 ?dist . ?dist rdfs:label ?distLabel . FILTER(LANG(?distLabel) IN ("en","mul")) }
  OPTIONAL {
    { ?film wdt:P123 ?pub . } UNION { ?film wdt:P144/wdt:P123 ?pub . }
    ?pub rdfs:label ?pubLabel . FILTER(LANG(?pubLabel) IN ("en","mul"))
  }
  OPTIONAL {
    ?film p:P161 ?castStmt .
    ?castStmt ps:P161 ?actor .
    ?actor rdfs:label ?actorLabel . FILTER(LANG(?actorLabel) IN ("en","mul"))
    OPTIONAL {
      ?castStmt pq:P453 ?role .
      ?role rdfs:label ?roleLabel . FILTER(LANG(?roleLabel) IN ("en","mul"))
    }
    BIND(CONCAT(?actorLabel, "::", COALESCE(?roleLabel, "")) AS ?castPair)
  }
}
GROUP BY ?film
`, strings.Join(vals, " "))

	params := url.Values{"query": {query}, "format": {"json"}}
	var resp sparqlResp
	err := getJSON(ctx, client, WikidataSPARQL+"?"+params.Encode(), "application/sparql-results+json", &resp)
	if err != nil {
		// If a batch timed out, split it in half and retry cleanly
		if len(qids) > 4 {
			mid := len(qids) / 2
			left, lerr := fetchWikidataBatch(ctx, client, qids[:mid])
			if lerr != nil {
				return nil, lerr
			}
			time.Sleep(500 * time.Millisecond)
			right, rerr := fetchWikidataBatch(ctx, client, qids[mid:])
			if rerr != nil {
				return nil, rerr
			}
			for k, v := range right {
				left[k] = v
			}
			return left, nil
		}
		return nil, err
	}

	out := map[string]EnrichedMeta{}
	for _, row := range resp.Results.Bindings {
		get := func(k string) string {
			if v, ok := row[k]; ok {
				return strings.TrimSpace(v.Value)
			}
			return ""
		}
		uri := get("film")
		qid := uri[strings.LastIndex(uri, "/")+1:]
		meta := EnrichedMeta{
			WikidataQID:  qid,
			IMDbID:       get("imdbId"),
			MPAARating:   get("mpaaRating"),
			Directors:    splitPipe(get("directors")),
			Producers:    splitPipe(get("producers")),
			Studios:      splitPipe(get("studios")),
			Distributors: splitPipe(get("distributors")),
			Publishers:   splitPipe(get("publishers")),
		}
		if y, err := strconv.Atoi(get("releaseYear")); err == nil && y > 1880 && y < 2100 {
			meta.ReleaseYear = &y
		}
		if tid, err := strconv.ParseInt(get("tmdbId"), 10, 64); err == nil && tid > 0 {
			meta.TMDBID = &tid
		}
		if dur, err := strconv.ParseFloat(get("runtime"), 64); err == nil && dur > 0 {
			rt := int(dur)
			meta.RuntimeMinutes = &rt
		}
		seenActor := map[string]struct{}{}
		for _, pair := range splitPipe(get("castList")) {
			actor, charName, _ := strings.Cut(pair, "::")
			actor = strings.TrimSpace(actor)
			if actor == "" {
				continue
			}
			k := strings.ToLower(actor)
			if _, ok := seenActor[k]; ok {
				continue
			}
			seenActor[k] = struct{}{}
			meta.Cast = append(meta.Cast, CastMember{Actor: actor, Character: strings.TrimSpace(charName)})
		}
		out[qid] = meta
	}
	return out, nil
}

func saveEnrichment(conn *sql.DB, scriptID int64, meta EnrichedMeta) error {
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339)
	actorNames := make([]string, 0, min(len(meta.Cast), 25))
	for i, c := range meta.Cast {
		if i >= 25 {
			break
		}
		actorNames = append(actorNames, c.Actor)
	}
	prods := meta.Producers
	if len(prods) > 15 {
		prods = prods[:15]
	}

	_, err = tx.Exec(`
		UPDATE scripts SET
			imdb_id = CASE WHEN ? != '' THEN ? ELSE imdb_id END,
			tmdb_id = COALESCE(?, tmdb_id),
			wikidata_qid = CASE WHEN ? != '' THEN ? ELSE wikidata_qid END,
			release_year = COALESCE(?, release_year),
			runtime_minutes = COALESCE(?, runtime_minutes),
			mpaa_rating = CASE WHEN ? != '' THEN ? ELSE mpaa_rating END,
			poster_url = CASE WHEN ? != '' THEN ? ELSE poster_url END,
			directors = ?, actors = ?, producers = ?,
			studios = ?, distributors = ?, publishers = ?,
			enriched_at = ?
		WHERE id = ?
	`,
		meta.IMDbID, meta.IMDbID, meta.TMDBID,
		meta.WikidataQID, meta.WikidataQID,
		meta.ReleaseYear, meta.RuntimeMinutes,
		meta.MPAARating, meta.MPAARating,
		meta.PosterURL, meta.PosterURL,
		strings.Join(meta.Directors, ", "),
		strings.Join(actorNames, ", "),
		strings.Join(prods, ", "),
		strings.Join(meta.Studios, ", "),
		strings.Join(meta.Distributors, ", "),
		strings.Join(meta.Publishers, ", "),
		now, scriptID,
	)
	if err != nil {
		return err
	}

	var credits []db.Credit
	for i, d := range meta.Directors {
		credits = append(credits, db.Credit{Name: d, Role: "director", BillingOrder: i})
	}
	for i, p := range meta.Producers {
		credits = append(credits, db.Credit{Name: p, Role: "producer", BillingOrder: i})
	}
	for i, c := range meta.Cast {
		credits = append(credits, db.Credit{Name: c.Actor, Role: "actor", CharacterName: c.Character, BillingOrder: i})
	}
	if len(credits) > 0 {
		if err := db.UpsertCredits(tx, scriptID, credits); err != nil {
			return err
		}
	}

	var companies []db.Company
	for _, s := range meta.Studios {
		companies = append(companies, db.Company{Name: s, Role: "studio"})
	}
	for _, d := range meta.Distributors {
		companies = append(companies, db.Company{Name: d, Role: "distributor"})
	}
	for _, p := range meta.Publishers {
		companies = append(companies, db.Company{Name: p, Role: "publisher"})
	}
	if len(companies) > 0 {
		if err := db.UpsertCompanies(tx, scriptID, companies); err != nil {
			return err
		}
	}

	return tx.Commit()
}

type enrichTodo struct {
	ID          int64
	Title       string
	DraftInfo   string
	ScriptDate  string
	ReleaseDate string
}

func Run(ctx context.Context, conn *sql.DB, opts Options) error {
	if opts.BatchSize <= 0 {
		opts.BatchSize = 30
	}
	if opts.Workers <= 0 {
		opts.Workers = 4
	}
	if opts.Delay <= 0 {
		opts.Delay = 120 * time.Millisecond
	}

	where := []string{"status = 'ok'"}
	var params []any
	if !opts.Refresh {
		where = append(where, "enriched_at = ''")
	}
	if opts.OnlyMatching != "" {
		where = append(where, "title LIKE ?")
		params = append(params, "%"+opts.OnlyMatching+"%")
	}
	q := "SELECT id, title, draft_info, script_date, movie_release_date FROM scripts WHERE " + strings.Join(where, " AND ") + " ORDER BY id ASC"
	if opts.Limit > 0 {
		q += " LIMIT ?"
		params = append(params, opts.Limit)
	}

	rows, err := conn.Query(q, params...)
	if err != nil {
		return err
	}
	var todos []enrichTodo
	for rows.Next() {
		var r enrichTodo
		if err := rows.Scan(&r.ID, &r.Title, &r.DraftInfo, &r.ScriptDate, &r.ReleaseDate); err != nil {
			rows.Close()
			return err
		}
		todos = append(todos, r)
	}
	rows.Close()

	if len(todos) == 0 {
		fmt.Println("No scripts need enrichment.")
		return nil
	}
	fmt.Printf("Enriching %d scripts via Wikidata (%d workers, batch=%d)...\n", len(todos), opts.Workers, opts.BatchSize)

	client := &http.Client{Timeout: 50 * time.Second}
	gate := newRateGate(opts.Delay)

	type resolvedItem struct {
		row enrichTodo
		qid string
	}

	jobs := make(chan enrichTodo, len(todos))
	resolvedCh := make(chan resolvedItem, opts.Workers*4)
	for _, r := range todos {
		jobs <- r
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for row := range jobs {
				if ctx.Err() != nil {
					return
				}
				nat := NormalizeTitle(row.Title)
				hint := extractHintYear(row.ReleaseDate, row.ScriptDate, row.DraftInfo)
				qid := resolveWikidataQID(ctx, client, gate, nat, hint)
				resolvedCh <- resolvedItem{row: row, qid: qid}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(resolvedCh)
	}()

	matched := 0
	processed := 0
	started := time.Now()
	var batch []resolvedItem

	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		qids := make([]string, len(batch))
		for i, item := range batch {
			qids[i] = item.qid
		}
		data, err := fetchWikidataBatch(ctx, client, qids)
		if err != nil {
			fmt.Printf("  WARN: SPARQL batch failed (%v), skipping batch to continue\n", err)
			batch = nil
			return nil
		}
		for _, item := range batch {
			meta, ok := data[item.qid]
			if !ok {
				_, _ = conn.Exec(`UPDATE scripts SET enriched_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), item.row.ID)
				continue
			}
			if err := saveEnrichment(conn, item.row.ID, meta); err != nil {
				return err
			}
			matched++
		}
		elapsed := time.Since(started).Seconds()
		rate := float64(processed) / max(elapsed, 0.01)
		eta := float64(len(todos)-processed) / max(rate, 0.01)
		fmt.Printf("[%4d/%4d] Enriched %d films so far (%.1f/s, ETA %.0fs)\n", processed, len(todos), matched, rate, eta)
		batch = nil
		time.Sleep(350 * time.Millisecond)
		return nil
	}

	for item := range resolvedCh {
		processed++
		if item.qid == "" {
			_, _ = conn.Exec(`UPDATE scripts SET enriched_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), item.row.ID)
			continue
		}
		batch = append(batch, item)
		if len(batch) >= opts.BatchSize {
			if err := flushBatch(); err != nil {
				return err
			}
		}
	}
	if err := flushBatch(); err != nil {
		return err
	}

	fmt.Printf("\nEnriched %d/%d scripts in %.1fs.\n", matched, len(todos), time.Since(started).Seconds())
	return nil
}
