package crawler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iheanyi/scriptgrep/internal/db"
	"github.com/iheanyi/scriptgrep/internal/parser"
	"golang.org/x/net/html"
	"golang.org/x/text/encoding/charmap"
)

const (
	BaseURL   = "https://imsdb.com"
	IndexURL  = BaseURL + "/all-scripts.html"
	UserAgent = "ScriptGrep/1.0 (+https://imsdb.com; open-source-research-crawler)"
)

type Options struct {
	Workers      int
	RatePerSec   float64
	Timeout      time.Duration
	Limit        int
	OnlyMatching string
	SkipIndex    bool
	RetryErrors  bool
	Refresh      bool
	ExtractPDF   bool
}

type IndexEntry struct {
	DetailURL string
	Title     string
	DraftInfo string
	Writers   string
}

type DetailMeta struct {
	ScriptURL        string
	Writers          []string
	Genres           []string
	ScriptDate       string
	MovieReleaseDate string
	IMSDbRating      *float64
	UserRating       *float64
}

var (
	indexEntryRe   = regexp.MustCompile(`(?is)<p><a\s+href="(/Movie Scripts/[^"]+)"[^>]*>([^<]+)</a>(.*?)</p>`)
	draftRe        = regexp.MustCompile(`\(([^)]+)\)`)
	writersIdxRe   = regexp.MustCompile(`(?is)<i>\s*Written by\s*(.*?)</i>`)
	detailTableRe  = regexp.MustCompile(`(?is)<table\s+class="script-details"[^>]*>(.*?)</table>`)
	readLinkRe     = regexp.MustCompile(`(?is)<a\s+href="([^"]+)"[^>]*>\s*Read\s+(?:&quot;|")?.*?Script\s*</a>`)
	anyScriptRe    = regexp.MustCompile(`(?i)href="(/scripts/[^"]+)"`)
	writerLinkRe   = regexp.MustCompile(`(?i)href="/writer\.php\?w=[^"]*"[^>]*>([^<]+)</a>`)
	genreLinkRe    = regexp.MustCompile(`(?i)href="/genre/[^"]*"[^>]*>([^<]+)</a>`)
	scriptDateRe   = regexp.MustCompile(`(?i)<b>\s*Script Date\s*</b>\s*:\s*([^<\r\n]+)`)
	releaseDateRe  = regexp.MustCompile(`(?i)<b>\s*Movie Release Date\s*</b>\s*:\s*([^<\r\n]+)`)
	imsdbRatingRe  = regexp.MustCompile(`(?is)<b>\s*IMSDb rating\s*</b>.*?\(([\d.]+)\s+out\s+of\s+10\)`)
	userRatingRe   = regexp.MustCompile(`(?is)<b>\s*Average user rating\s*</b>.*?\(([\d.]+)\s+out\s+of\s+10\)`)
	scrTextRe      = regexp.MustCompile(`(?is)<td\s+class="scrtext"[^>]*>(.*?)(?:<table\s+width="85%"|<table\s+[^>]*class="script-details"|</td>)`)
	preRe          = regexp.MustCompile(`(?is)<pre[^>]*>(.*)</pre>`)
	nestedHeadRe   = regexp.MustCompile(`(?is)<head\b[^>]*>.*?(?:</head>|<body\b[^>]*>)`)
	multiBlankRe   = regexp.MustCompile(`\n{4,}`)
)

type rateLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newRateLimiter(rps float64) *rateLimiter {
	if rps < 0.1 {
		rps = 0.1
	}
	return &rateLimiter{interval: time.Duration(float64(time.Second) / rps)}
}

func (r *rateLimiter) wait(ctx context.Context) error {
	r.mu.Lock()
	now := time.Now()
	var sleep time.Duration
	if now.Before(r.next) {
		sleep = r.next.Sub(now)
		r.next = r.next.Add(r.interval)
	} else {
		r.next = now.Add(r.interval)
	}
	r.mu.Unlock()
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

func decodeHTML(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	decoded, err := charmap.Windows1252.NewDecoder().Bytes(raw)
	if err != nil {
		return string(raw)
	}
	return string(decoded)
}

func normalizeURL(pathOrURL string) string {
	if strings.HasPrefix(pathOrURL, "http://") || strings.HasPrefix(pathOrURL, "https://") {
		u, err := url.Parse(pathOrURL)
		if err != nil {
			return pathOrURL
		}
		return u.String()
	}
	if !strings.HasPrefix(pathOrURL, "/") {
		pathOrURL = "/" + pathOrURL
	}
	u := &url.URL{Scheme: "https", Host: "imsdb.com", Path: pathOrURL}
	return u.String()
}

func fetchBytes(ctx context.Context, client *http.Client, lim *rateLimiter, targetURL string) ([]byte, string, int, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if err := lim.wait(ctx); err != nil {
			return nil, "", 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, "", 0, err
		}
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("Accept", "text/html,application/pdf;q=0.9,*/*;q=0.8")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(1<<attempt)*time.Second + 500*time.Millisecond)
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		ct := resp.Header.Get("Content-Type")
		if readErr != nil {
			lastErr = readErr
			time.Sleep(time.Duration(1<<attempt) * time.Second)
			continue
		}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			time.Sleep(time.Duration(1<<attempt)*time.Second + 500*time.Millisecond)
			continue
		}
		if resp.StatusCode >= 400 {
			return nil, ct, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return body, ct, resp.StatusCode, nil
	}
	return nil, "", 0, lastErr
}

func ParseIndex(indexHTML string) []IndexEntry {
	matches := indexEntryRe.FindAllStringSubmatch(indexHTML, -1)
	seen := map[string]struct{}{}
	out := make([]IndexEntry, 0, len(matches))
	for _, m := range matches {
		detailURL := normalizeURL(m[1])
		if _, dup := seen[detailURL]; dup {
			continue
		}
		seen[detailURL] = struct{}{}
		title := strings.TrimSpace(stdhtml.UnescapeString(m[2]))
		metaHTML := m[3]
		draft := ""
		if dm := draftRe.FindStringSubmatch(metaHTML); dm != nil {
			draft = strings.TrimSpace(stdhtml.UnescapeString(dm[1]))
		}
		writers := ""
		if wm := writersIdxRe.FindStringSubmatch(metaHTML); wm != nil {
			rawW := strings.Split(stdhtml.UnescapeString(wm[1]), ",")
			var clean []string
			for _, w := range rawW {
				if tw := strings.TrimSpace(w); tw != "" {
					clean = append(clean, tw)
				}
			}
			writers = strings.Join(clean, ", ")
		}
		out = append(out, IndexEntry{
			DetailURL: detailURL,
			Title:     title,
			DraftInfo: draft,
			Writers:   writers,
		})
	}
	return out
}

func dedupStrings(in []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range in {
		t := strings.TrimSpace(stdhtml.UnescapeString(s))
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}
	return out
}

func ParseDetail(detailHTML string) DetailMeta {
	scope := detailHTML
	if tm := detailTableRe.FindStringSubmatch(detailHTML); tm != nil {
		scope = tm[1]
	}
	var meta DetailMeta
	if rm := readLinkRe.FindStringSubmatch(scope); rm != nil {
		meta.ScriptURL = normalizeURL(rm[1])
	} else if am := anyScriptRe.FindStringSubmatch(scope); am != nil {
		meta.ScriptURL = normalizeURL(am[1])
	}
	for _, wm := range writerLinkRe.FindAllStringSubmatch(scope, -1) {
		meta.Writers = append(meta.Writers, wm[1])
	}
	meta.Writers = dedupStrings(meta.Writers)
	for _, gm := range genreLinkRe.FindAllStringSubmatch(scope, -1) {
		meta.Genres = append(meta.Genres, gm[1])
	}
	meta.Genres = dedupStrings(meta.Genres)
	if m := scriptDateRe.FindStringSubmatch(scope); m != nil {
		meta.ScriptDate = strings.TrimSpace(stdhtml.UnescapeString(m[1]))
	}
	if m := releaseDateRe.FindStringSubmatch(scope); m != nil {
		meta.MovieReleaseDate = strings.TrimSpace(stdhtml.UnescapeString(m[1]))
	}
	if m := imsdbRatingRe.FindStringSubmatch(scope); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			meta.IMSDbRating = &v
		}
	}
	if m := userRatingRe.FindStringSubmatch(scope); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			meta.UserRating = &v
		}
	}
	return meta
}

func ExtractScriptText(scriptHTML string) string {
	fragment := scriptHTML
	if m := scrTextRe.FindStringSubmatch(scriptHTML); m != nil {
		fragment = m[1]
	} else if m := preRe.FindStringSubmatch(scriptHTML); m != nil {
		fragment = m[1]
	}
	fragment = nestedHeadRe.ReplaceAllString(fragment, "")

	z := html.NewTokenizer(strings.NewReader(fragment))
	var buf strings.Builder
	skipDepth := 0
	isSkip := func(tag string) bool {
		switch tag {
		case "script", "style", "noscript", "ins", "iframe", "title":
			return true
		}
		return false
	}
	isBlock := func(tag string) bool {
		switch tag {
		case "p", "div", "tr", "h1", "h2", "h3", "h4", "hr", "li":
			return true
		}
		return false
	}

	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			tn, _ := z.TagName()
			tag := strings.ToLower(string(tn))
			if isSkip(tag) {
				if tt == html.StartTagToken {
					skipDepth++
				}
			} else if skipDepth == 0 && tag == "br" {
				buf.WriteByte('\n')
			}
		case html.EndTagToken:
			tn, _ := z.TagName()
			tag := strings.ToLower(string(tn))
			if isSkip(tag) {
				if skipDepth > 0 {
					skipDepth--
				}
			} else if skipDepth == 0 && isBlock(tag) {
				buf.WriteByte('\n')
			}
		case html.TextToken:
			if skipDepth == 0 {
				buf.Write(z.Text())
			}
		}
	}

	raw := strings.ReplaceAll(buf.String(), "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	lines := strings.Split(raw, "\n")
	for i, l := range lines {
		l = strings.ReplaceAll(l, "\u00a0", " ")
		lines[i] = strings.TrimRight(l, " \t")
	}
	cleaned := multiBlankRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n\n")
	return strings.TrimSpace(cleaned)
}

func extractPDFText(pdfBytes []byte) (string, error) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		return "", err
	}
	cmd := exec.Command("pdftotext", "-layout", "-", "-")
	cmd.Stdin = bytes.NewReader(pdfBytes)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	raw := strings.ReplaceAll(string(out), "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(multiBlankRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n\n")), nil
}

type todoRow struct {
	ID        int64
	DetailURL string
	Title     string
	Writers   string
}

type crawlResult struct {
	ID               int64
	Title            string
	ScriptURL        string
	Writers          []string
	Genres           []string
	ScriptDate       string
	MovieReleaseDate string
	IMSDbRating      *float64
	UserRating       *float64
	Status           string
	ErrMsg           string
	WordCount        int
	CharCount        int
	SHA256           string
	ScriptText       string
	Blocks           []db.Block
	CrawledAt        string
}

func Run(ctx context.Context, conn *sql.DB, opts Options) error {
	if opts.Workers <= 0 {
		opts.Workers = 6
	}
	if opts.RatePerSec <= 0 {
		opts.RatePerSec = 4.0
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 20 * time.Second
	}

	client := &http.Client{
		Timeout: opts.Timeout,
		Transport: &http.Transport{
			MaxIdleConns:        opts.Workers * 2,
			MaxIdleConnsPerHost: opts.Workers * 2,
			IdleConnTimeout:     60 * time.Second,
		},
	}
	lim := newRateLimiter(opts.RatePerSec)

	if !opts.SkipIndex {
		fmt.Printf("Fetching master index: %s ...\n", IndexURL)
		raw, _, _, err := fetchBytes(ctx, client, lim, IndexURL)
		if err != nil {
			return fmt.Errorf("fetch index: %w", err)
		}
		entries := ParseIndex(decodeHTML(raw))
		fmt.Printf("Discovered %d unique movie entries.\n", len(entries))
		tx, err := conn.Begin()
		if err != nil {
			return err
		}
		stmt, err := tx.Prepare(`INSERT OR IGNORE INTO scripts(detail_url, title, draft_info, writers, status) VALUES (?, ?, ?, ?, 'pending')`)
		if err != nil {
			tx.Rollback()
			return err
		}
		for _, e := range entries {
			if _, err := stmt.Exec(e.DetailURL, e.Title, e.DraftInfo, e.Writers); err != nil {
				stmt.Close()
				tx.Rollback()
				return err
			}
		}
		stmt.Close()
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	var where []string
	var params []any
	if !opts.Refresh {
		if opts.RetryErrors {
			where = append(where, "status IN ('pending', 'error')")
		} else {
			where = append(where, "status = 'pending'")
		}
	}
	if opts.OnlyMatching != "" {
		where = append(where, "title LIKE ?")
		params = append(params, "%"+opts.OnlyMatching+"%")
	}
	q := "SELECT id, detail_url, title, writers FROM scripts"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY id ASC"
	if opts.Limit > 0 {
		q += " LIMIT ?"
		params = append(params, opts.Limit)
	}

	rows, err := conn.Query(q, params...)
	if err != nil {
		return err
	}
	var todos []todoRow
	for rows.Next() {
		var r todoRow
		if err := rows.Scan(&r.ID, &r.DetailURL, &r.Title, &r.Writers); err != nil {
			rows.Close()
			return err
		}
		todos = append(todos, r)
	}
	rows.Close()

	total := len(todos)
	if total == 0 {
		fmt.Println("Nothing to crawl (all matching scripts already processed).")
		return nil
	}
	fmt.Printf("Crawling %d scripts with %d goroutines (rate: %.1f req/s)...\n", total, opts.Workers, opts.RatePerSec)

	jobs := make(chan todoRow, total)
	results := make(chan crawlResult, opts.Workers*2)
	for _, t := range todos {
		jobs <- t
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				if ctx.Err() != nil {
					return
				}
				results <- crawlOne(ctx, client, lim, item, opts.ExtractPDF)
			}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	started := time.Now()
	counts := map[string]int{}
	done := 0

	for res := range results {
		if err := saveCrawlResult(conn, res); err != nil {
			return fmt.Errorf("save %s: %w", res.Title, err)
		}
		done++
		counts[res.Status]++
		elapsed := time.Since(started).Seconds()
		rate := float64(done) / max(elapsed, 0.01)
		eta := float64(total-done) / max(rate, 0.01)
		extra := res.ErrMsg
		if res.Status == "ok" {
			extra = fmt.Sprintf("%d words, %d blocks", res.WordCount, len(res.Blocks))
		}
		titleShort := res.Title
		if len(titleShort) > 36 {
			titleShort = titleShort[:36]
		}
		fmt.Printf("[%4d/%4d] %-11s | %-36s | %-30s | ETA %4.0fs\n",
			done, total, strings.ToUpper(res.Status), titleShort, extra, eta)
	}

	fmt.Printf("\nFinished %d/%d in %.1fs (ok=%d, no_script=%d, pdf_skipped=%d, error=%d)\n",
		done, total, time.Since(started).Seconds(), counts["ok"], counts["no_script"], counts["pdf_skipped"], counts["error"])
	return db.OptimizeFTS(conn)
}

func crawlOne(ctx context.Context, client *http.Client, lim *rateLimiter, row todoRow, extractPDF bool) crawlResult {
	res := crawlResult{
		ID:        row.ID,
		Title:     row.Title,
		Status:    "error",
		CrawledAt: time.Now().UTC().Format(time.RFC3339),
	}
	if row.Writers != "" {
		res.Writers = dedupStrings(strings.Split(row.Writers, ","))
	}

	detailBytes, _, statusCode, err := fetchBytes(ctx, client, lim, row.DetailURL)
	if err != nil {
		if statusCode == 404 {
			res.Status = "no_script"
		}
		res.ErrMsg = err.Error()
		return res
	}

	meta := ParseDetail(decodeHTML(detailBytes))
	res.ScriptURL = meta.ScriptURL
	if len(meta.Writers) > 0 {
		res.Writers = meta.Writers
	}
	res.Genres = meta.Genres
	res.ScriptDate = meta.ScriptDate
	res.MovieReleaseDate = meta.MovieReleaseDate
	res.IMSDbRating = meta.IMSDbRating
	res.UserRating = meta.UserRating

	if meta.ScriptURL == "" {
		res.Status = "no_script"
		res.ErrMsg = "no script link"
		return res
	}

	scriptBytes, ct, sc, err := fetchBytes(ctx, client, lim, meta.ScriptURL)
	if err != nil {
		if sc == 404 {
			res.Status = "no_script"
		}
		res.ErrMsg = err.Error()
		return res
	}

	isPDF := strings.HasSuffix(strings.ToLower(meta.ScriptURL), ".pdf") ||
		strings.Contains(strings.ToLower(ct), "application/pdf") ||
		bytes.HasPrefix(scriptBytes, []byte("%PDF"))

	var text string
	if isPDF {
		if !extractPDF {
			res.Status = "pdf_skipped"
			res.ErrMsg = "pdf extraction disabled"
			return res
		}
		pdfText, pdfErr := extractPDFText(scriptBytes)
		if pdfErr != nil || len(pdfText) < 200 {
			res.Status = "pdf_skipped"
			res.ErrMsg = "pdftotext unavailable/empty"
			return res
		}
		text = pdfText
	} else {
		text = ExtractScriptText(decodeHTML(scriptBytes))
		if len(text) < 200 {
			res.Status = "no_script"
			res.ErrMsg = fmt.Sprintf("text too short (%d chars)", len(text))
			return res
		}
	}

	sum := sha256.Sum256([]byte(text))
	res.ScriptText = text
	res.CharCount = len(text)
	res.WordCount = len(strings.Fields(text))
	res.SHA256 = hex.EncodeToString(sum[:])
	res.Blocks = parser.ParseBlocks(text, 1600)
	res.Status = "ok"
	return res
}

func saveCrawlResult(conn *sql.DB, res crawlResult) error {
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.Exec(`
		UPDATE scripts SET
			script_url = ?, writers = ?, genres = ?, script_date = ?, movie_release_date = ?,
			imsdb_rating = ?, user_rating = ?, status = ?, error_message = ?,
			word_count = ?, char_count = ?, content_sha256 = ?, crawled_at = ?
		WHERE id = ?
	`,
		res.ScriptURL, strings.Join(res.Writers, ", "), strings.Join(res.Genres, ", "),
		res.ScriptDate, res.MovieReleaseDate, res.IMSDbRating, res.UserRating,
		res.Status, res.ErrMsg, res.WordCount, res.CharCount, res.SHA256, res.CrawledAt, res.ID,
	)
	if err != nil {
		return err
	}
	if err := db.UpsertGenres(tx, res.ID, res.Genres); err != nil {
		return err
	}
	if len(res.Writers) > 0 {
		creds := make([]db.Credit, 0, len(res.Writers))
		for i, w := range res.Writers {
			creds = append(creds, db.Credit{Name: w, Role: "writer", BillingOrder: i})
		}
		if err := db.UpsertCredits(tx, res.ID, creds); err != nil {
			return err
		}
	}
	if res.Status == "ok" && res.ScriptText != "" {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO script_raw(script_id, script_text) VALUES (?, ?)`, res.ID, res.ScriptText); err != nil {
			return err
		}
		if err := db.ReplaceBlocks(tx, res.ID, res.Blocks); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func IsContextCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}
