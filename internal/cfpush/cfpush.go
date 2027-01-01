package cfpush

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type ExportOptions struct {
	OutDir    string
	ChunkKB   int
	Limit     int
	ScriptIDs []int64
	WriteRaw  bool
}

type PushOptions struct {
	D1Database  string
	R2Bucket    string
	WorkerDir   string
	WorkerURL   string
	IngestToken string
	ChunkKB     int
	Limit       int
	ScriptIDs   []int64
	SkipD1      bool
	SkipR2      bool
	StartBatch  int
	R2Workers   int
}

func sqlStr(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func sqlNullInt(v sql.NullInt64) string {
	if !v.Valid {
		return "NULL"
	}
	return fmt.Sprintf("%d", v.Int64)
}

func sqlNullFloat(v sql.NullFloat64) string {
	if !v.Valid {
		return "NULL"
	}
	return fmt.Sprintf("%g", v.Float64)
}

// ExportD1 writes D1-compatible SQL chunk files (no explicit BEGIN TRANSACTION, every statement <100KB)
// and optional raw .txt scripts for R2 upload.
func ExportD1(conn *sql.DB, opts ExportOptions) ([]string, []int64, error) {
	if opts.ChunkKB <= 0 {
		opts.ChunkKB = 1500 // 1.5 MB per SQL file (ingested swiftly via D1 import API)
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, nil, err
	}
	rawDir := filepath.Join(opts.OutDir, "r2-scripts")
	if opts.WriteRaw {
		if err := os.MkdirAll(rawDir, 0o755); err != nil {
			return nil, nil, err
		}
	}

	q := `
		SELECT id, detail_url, script_url, title, draft_info, script_date, movie_release_date,
		       imsdb_rating, user_rating, status, error_message, word_count, char_count,
		       content_sha256, crawled_at, imdb_id, tmdb_id, wikidata_qid, release_year,
		       runtime_minutes, mpaa_rating, poster_url, directors, writers, actors, producers,
		       studios, distributors, publishers, genres, enriched_at
		FROM scripts WHERE status = 'ok'
	`
	var args []any
	if len(opts.ScriptIDs) > 0 {
		holders := make([]string, len(opts.ScriptIDs))
		for i, id := range opts.ScriptIDs {
			holders[i] = "?"
			args = append(args, id)
		}
		q += " AND id IN (" + strings.Join(holders, ",") + ")"
	}
	q += " ORDER BY id ASC"
	if opts.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, opts.Limit)
	}

	rows, err := conn.Query(q, args...)
	if err != nil {
		return nil, nil, err
	}

	var scriptIDs []int64
	var files []string
	chunkIdx := 1
	var buf strings.Builder
	maxBytes := opts.ChunkKB * 1024

	flushChunk := func() error {
		if buf.Len() == 0 {
			return nil
		}
		fname := filepath.Join(opts.OutDir, fmt.Sprintf("batch_%04d.sql", chunkIdx))
		if err := os.WriteFile(fname, []byte(buf.String()), 0o644); err != nil {
			return err
		}
		files = append(files, fname)
		chunkIdx++
		buf.Reset()
		return nil
	}

	appendStmt := func(stmt string) error {
		if buf.Len() > 0 && buf.Len()+len(stmt) > maxBytes {
			if err := flushChunk(); err != nil {
				return err
			}
		}
		buf.WriteString(stmt)
		buf.WriteByte('\n')
		return nil
	}

	type scriptMeta struct {
		id               int64
		detailURL        string
		scriptURL        string
		title            string
		draftInfo        string
		scriptDate       string
		movieReleaseDate string
		imsdbRating      sql.NullFloat64
		userRating       sql.NullFloat64
		status           string
		errMsg           string
		wordCount        int
		charCount        int
		sha256           string
		crawledAt        string
		imdbID           string
		tmdbID           sql.NullInt64
		wikidataQID      string
		releaseYear      sql.NullInt64
		runtimeMinutes   sql.NullInt64
		mpaaRating       string
		posterURL        string
		directors        string
		writers          string
		actors           string
		producers        string
		studios          string
		distributors     string
		publishers       string
		genres           string
		enrichedAt       string
	}

	var metas []scriptMeta
	for rows.Next() {
		var m scriptMeta
		if err := rows.Scan(
			&m.id, &m.detailURL, &m.scriptURL, &m.title, &m.draftInfo, &m.scriptDate, &m.movieReleaseDate,
			&m.imsdbRating, &m.userRating, &m.status, &m.errMsg, &m.wordCount, &m.charCount,
			&m.sha256, &m.crawledAt, &m.imdbID, &m.tmdbID, &m.wikidataQID, &m.releaseYear,
			&m.runtimeMinutes, &m.mpaaRating, &m.posterURL, &m.directors, &m.writers, &m.actors,
			&m.producers, &m.studios, &m.distributors, &m.publishers, &m.genres, &m.enrichedAt,
		); err != nil {
			rows.Close()
			return nil, nil, err
		}
		metas = append(metas, m)
		scriptIDs = append(scriptIDs, m.id)
	}
	rows.Close()

	// 1. Emit scripts metadata + facets
	for _, m := range metas {
		stmt := fmt.Sprintf(
			`INSERT OR REPLACE INTO scripts(id,detail_url,script_url,title,draft_info,script_date,movie_release_date,imsdb_rating,user_rating,status,error_message,word_count,char_count,content_sha256,crawled_at,imdb_id,tmdb_id,wikidata_qid,release_year,runtime_minutes,mpaa_rating,poster_url,directors,writers,actors,producers,studios,distributors,publishers,genres,enriched_at) VALUES (%d,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%d,%d,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s);`,
			m.id, sqlStr(m.detailURL), sqlStr(m.scriptURL), sqlStr(m.title), sqlStr(m.draftInfo),
			sqlStr(m.scriptDate), sqlStr(m.movieReleaseDate), sqlNullFloat(m.imsdbRating), sqlNullFloat(m.userRating),
			sqlStr(m.status), sqlStr(m.errMsg), m.wordCount, m.charCount, sqlStr(m.sha256), sqlStr(m.crawledAt),
			sqlStr(m.imdbID), sqlNullInt(m.tmdbID), sqlStr(m.wikidataQID), sqlNullInt(m.releaseYear),
			sqlNullInt(m.runtimeMinutes), sqlStr(m.mpaaRating), sqlStr(m.posterURL), sqlStr(m.directors),
			sqlStr(m.writers), sqlStr(m.actors), sqlStr(m.producers), sqlStr(m.studios),
			sqlStr(m.distributors), sqlStr(m.publishers), sqlStr(m.genres), sqlStr(m.enrichedAt),
		)
		if err := appendStmt(stmt); err != nil {
			return nil, nil, err
		}

		// Credits
		crows, err := conn.Query(`
			SELECT p.name, mc.role, mc.character_name, mc.billing_order
			FROM movie_credits mc JOIN people p ON p.id = mc.person_id
			WHERE mc.script_id = ?
		`, m.id)
		if err != nil {
			return nil, nil, err
		}
		if err := appendStmt(fmt.Sprintf("DELETE FROM movie_credits WHERE script_id = %d;", m.id)); err != nil {
			crows.Close()
			return nil, nil, err
		}
		for crows.Next() {
			var name, role, charName string
			var order int
			if err := crows.Scan(&name, &role, &charName, &order); err != nil {
				crows.Close()
				return nil, nil, err
			}
			_ = appendStmt(fmt.Sprintf("INSERT OR IGNORE INTO people(name) VALUES (%s);", sqlStr(name)))
			_ = appendStmt(fmt.Sprintf(
				"INSERT OR REPLACE INTO movie_credits(script_id,person_id,role,character_name,billing_order) SELECT %d,id,%s,%s,%d FROM people WHERE name=%s COLLATE NOCASE;",
				m.id, sqlStr(role), sqlStr(charName), order, sqlStr(name),
			))
		}
		crows.Close()

		// Companies
		corows, err := conn.Query(`
			SELECT c.name, mc.role
			FROM movie_companies mc JOIN companies c ON c.id = mc.company_id
			WHERE mc.script_id = ?
		`, m.id)
		if err != nil {
			return nil, nil, err
		}
		_ = appendStmt(fmt.Sprintf("DELETE FROM movie_companies WHERE script_id = %d;", m.id))
		for corows.Next() {
			var name, role string
			if err := corows.Scan(&name, &role); err != nil {
				corows.Close()
				return nil, nil, err
			}
			_ = appendStmt(fmt.Sprintf("INSERT OR IGNORE INTO companies(name) VALUES (%s);", sqlStr(name)))
			_ = appendStmt(fmt.Sprintf(
				"INSERT OR IGNORE INTO movie_companies(script_id,company_id,role) SELECT %d,id,%s FROM companies WHERE name=%s COLLATE NOCASE;",
				m.id, sqlStr(role), sqlStr(name),
			))
		}
		corows.Close()

		// Genres
		grows, err := conn.Query(`
			SELECT g.name FROM movie_genres mg JOIN genres g ON g.id = mg.genre_id WHERE mg.script_id = ?
		`, m.id)
		if err != nil {
			return nil, nil, err
		}
		_ = appendStmt(fmt.Sprintf("DELETE FROM movie_genres WHERE script_id = %d;", m.id))
		for grows.Next() {
			var name string
			if err := grows.Scan(&name); err != nil {
				grows.Close()
				return nil, nil, err
			}
			_ = appendStmt(fmt.Sprintf("INSERT OR IGNORE INTO genres(name) VALUES (%s);", sqlStr(name)))
			_ = appendStmt(fmt.Sprintf(
				"INSERT OR IGNORE INTO movie_genres(script_id,genre_id) SELECT %d,id FROM genres WHERE name=%s COLLATE NOCASE;",
				m.id, sqlStr(name),
			))
		}
		grows.Close()

		// Blocks (grouped in multi-row INSERTs capped well below D1's 100 KB statement limit)
		_ = appendStmt(fmt.Sprintf("DELETE FROM script_blocks WHERE script_id = %d;", m.id))
		brows, err := conn.Query(`
			SELECT block_index, line_start, line_end, scene_heading, block_type, character_name, text
			FROM script_blocks WHERE script_id = ? ORDER BY block_index ASC
		`, m.id)
		if err != nil {
			return nil, nil, err
		}
		const maxSingleStmt = 48 * 1024
		const maxBlockText = 12 * 1024
		var multi strings.Builder
		multiCount := 0
		outBlockIdx := 0
		flushMulti := func() error {
			if multiCount == 0 {
				return nil
			}
			multi.WriteByte(';')
			err := appendStmt(multi.String())
			multi.Reset()
			multiCount = 0
			return err
		}
		emitBlock := func(ls, le int, sh, bt, cn, txt string) error {
			tuple := fmt.Sprintf("(%d,%d,%d,%d,%s,%s,%s,%s)", m.id, outBlockIdx, ls, le, sqlStr(sh), sqlStr(bt), sqlStr(cn), sqlStr(txt))
			outBlockIdx++
			if multiCount > 0 && multi.Len()+len(tuple)+2 > maxSingleStmt {
				if err := flushMulti(); err != nil {
					return err
				}
			}
			if multiCount == 0 {
				multi.WriteString("INSERT INTO script_blocks(script_id,block_index,line_start,line_end,scene_heading,block_type,character_name,text) VALUES ")
			} else {
				multi.WriteByte(',')
			}
			multi.WriteString(tuple)
			multiCount++
			return nil
		}
		for brows.Next() {
			var bidx, ls, le int
			var sh, bt, cn, txt string
			if err := brows.Scan(&bidx, &ls, &le, &sh, &bt, &cn, &txt); err != nil {
				brows.Close()
				return nil, nil, err
			}
			if len(txt) <= maxBlockText {
				if err := emitBlock(ls, le, sh, bt, cn, txt); err != nil {
					brows.Close()
					return nil, nil, err
				}
				continue
			}
			// Split oversized unbroken blocks cleanly on newline boundaries so no SQL statement exceeds D1's 100 KB limit.
			lines := strings.Split(txt, "\n")
			var part strings.Builder
			partStart := ls
			for li, line := range lines {
				if part.Len() > 0 && part.Len()+len(line)+1 > maxBlockText {
					if err := emitBlock(partStart, ls+li-1, sh, bt, cn, part.String()); err != nil {
						brows.Close()
						return nil, nil, err
					}
					part.Reset()
					partStart = ls + li
				}
				if part.Len() > 0 {
					part.WriteByte('\n')
				}
				// Guard against a single >maxBlockText line with no newlines
				for len(line) > maxBlockText {
					cut := maxBlockText
					if sp := strings.LastIndexByte(line[:cut], ' '); sp > maxBlockText/2 {
						cut = sp
					}
					if part.Len() > 0 {
						if err := emitBlock(partStart, ls+li, sh, bt, cn, part.String()); err != nil {
							brows.Close()
							return nil, nil, err
						}
						part.Reset()
					}
					if err := emitBlock(ls+li, ls+li, sh, bt, cn, strings.TrimSpace(line[:cut])); err != nil {
						brows.Close()
						return nil, nil, err
					}
					line = strings.TrimSpace(line[cut:])
				}
				part.WriteString(line)
			}
			if part.Len() > 0 {
				if err := emitBlock(partStart, le, sh, bt, cn, part.String()); err != nil {
					brows.Close()
					return nil, nil, err
				}
			}
		}
		brows.Close()
		if err := flushMulti(); err != nil {
			return nil, nil, err
		}

		// Optionally write raw script .txt file for R2 upload
		if opts.WriteRaw {
			var rawText string
			if err := conn.QueryRow(`SELECT script_text FROM script_raw WHERE script_id = ?`, m.id).Scan(&rawText); err == nil && rawText != "" {
				p := filepath.Join(rawDir, fmt.Sprintf("%d.txt", m.id))
				if err := os.WriteFile(p, []byte(rawText), 0o644); err != nil {
					return nil, nil, err
				}
			}
		}
	}

	_ = appendStmt("INSERT INTO blocks_fts(blocks_fts) VALUES('optimize');")
	if err := flushChunk(); err != nil {
		return nil, nil, err
	}
	return files, scriptIDs, nil
}

// PushToCloudflare exports SQL batches and pushes them to D1 via wrangler, and uploads raw scripts to R2.
func PushToCloudflare(ctx context.Context, conn *sql.DB, opts PushOptions) error {
	tmpDir, err := os.MkdirTemp("", "scriptgrep-cfpush-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	fmt.Printf("Exporting SQL batches for D1 (%s)...\n", opts.D1Database)
	sqlFiles, scriptIDs, err := ExportD1(conn, ExportOptions{
		OutDir:    tmpDir,
		ChunkKB:   opts.ChunkKB,
		Limit:     opts.Limit,
		ScriptIDs: opts.ScriptIDs,
		WriteRaw:  !opts.SkipR2,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Generated %d SQL batch file(s) covering %d scripts.\n", len(sqlFiles), len(scriptIDs))

	if !opts.SkipD1 {
		for i, f := range sqlFiles {
			if i+1 < opts.StartBatch {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			info, _ := os.Stat(f)
			fmt.Printf("[%d/%d] Importing %s (%.1f KB) into D1 %s...\n", i+1, len(sqlFiles), filepath.Base(f), float64(info.Size())/1024.0, opts.D1Database)
			var lastErr error
			for attempt := 0; attempt < 3; attempt++ {
				cmd := exec.CommandContext(ctx, "bunx", "wrangler", "d1", "execute", opts.D1Database, "--remote", "--yes", "--file", f)
				if opts.WorkerDir != "" {
					cmd.Dir = opts.WorkerDir
				}
				cmd.Env = append(os.Environ(), "WRANGLER_HIDE_BANNER=true")
				out, err := cmd.CombinedOutput()
				if err == nil {
					lastErr = nil
					break
				}
				lastErr = fmt.Errorf("d1 execute %s failed: %w\n%s", filepath.Base(f), err, string(out))
				if attempt < 2 {
					fmt.Printf("  Retry %d/2 for %s after error...\n", attempt+1, filepath.Base(f))
					time.Sleep(time.Duration(attempt+1) * 3 * time.Second)
				}
			}
			if lastErr != nil {
				return lastErr
			}
		}
	}

	if opts.SkipR2 || len(scriptIDs) == 0 {
		return nil
	}

	rawDir := filepath.Join(tmpDir, "r2-scripts")
	workers := opts.R2Workers
	if workers <= 0 {
		workers = 8
	}

	if opts.WorkerURL != "" && opts.IngestToken != "" {
		fmt.Printf("Uploading %d raw scripts to R2 via Worker ingest endpoint (%d workers)...\n", len(scriptIDs), workers)
		return uploadViaWorker(ctx, rawDir, scriptIDs, strings.TrimRight(opts.WorkerURL, "/"), opts.IngestToken, workers)
	}

	if opts.R2Bucket == "" {
		fmt.Println("No R2 bucket or Worker ingest URL specified; skipping R2 raw script upload.")
		return nil
	}
	fmt.Printf("Uploading %d raw scripts to R2 bucket %s via wrangler (%d workers)...\n", len(scriptIDs), opts.R2Bucket, workers)
	return uploadViaWranglerR2(ctx, rawDir, scriptIDs, opts.R2Bucket, opts.WorkerDir, workers)
}

func uploadViaWorker(ctx context.Context, rawDir string, ids []int64, baseURL, token string, workers int) error {
	client := &http.Client{Timeout: 30 * time.Second}
	jobs := make(chan int64, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	done := 0

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if ctx.Err() != nil {
					return
				}
				p := filepath.Join(rawDir, fmt.Sprintf("%d.txt", id))
				data, err := os.ReadFile(p)
				if err != nil {
					continue
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodPut, fmt.Sprintf("%s/api/admin/script/%d", baseURL, id), bytes.NewReader(data))
				if err != nil {
					continue
				}
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/octet-stream")
				resp, err := client.Do(req)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					continue
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode >= 400 {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("PUT script %d: HTTP %d %s", id, resp.StatusCode, string(body))
					}
					mu.Unlock()
					continue
				}
				mu.Lock()
				done++
				if done%25 == 0 || done == len(ids) {
					fmt.Printf("  R2 uploaded %d/%d scripts\n", done, len(ids))
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return firstErr
}

func uploadViaWranglerR2(ctx context.Context, rawDir string, ids []int64, bucket, workerDir string, workers int) error {
	jobs := make(chan int64, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	done := 0

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if ctx.Err() != nil {
					return
				}
				p := filepath.Join(rawDir, fmt.Sprintf("%d.txt", id))
				if _, err := os.Stat(p); err != nil {
					continue
				}
				key := fmt.Sprintf("%s/scripts/%d.txt", bucket, id)
				cmd := exec.CommandContext(ctx, "bunx", "wrangler", "r2", "object", "put", key, "--file", p, "--content-type", "text/plain; charset=utf-8", "--remote")
				if workerDir != "" {
					cmd.Dir = workerDir
				}
				cmd.Env = append(os.Environ(), "WRANGLER_HIDE_BANNER=true")
				out, err := cmd.CombinedOutput()
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("r2 put %s: %w\n%s", key, err, string(out))
					}
					mu.Unlock()
					continue
				}
				mu.Lock()
				done++
				if done%10 == 0 || done == len(ids) {
					fmt.Printf("  R2 uploaded %d/%d scripts\n", done, len(ids))
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return firstErr
}
