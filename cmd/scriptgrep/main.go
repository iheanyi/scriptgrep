package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/iheanyi/scriptgrep/internal/cfpush"
	"github.com/iheanyi/scriptgrep/internal/crawler"
	"github.com/iheanyi/scriptgrep/internal/db"
	"github.com/iheanyi/scriptgrep/internal/enrich"
	"github.com/iheanyi/scriptgrep/internal/parser"
)

func usage() {
	fmt.Fprintf(os.Stderr, `scriptgrep — High-speed IMSDb crawler, screenplay parser, Wikidata enricher & Cloudflare D1/R2 uploader

Usage:
  scriptgrep <command> [flags]

Commands:
  crawl      Crawl https://imsdb.com/all-scripts.html, parse dialogue/action blocks into SQLite
  enrich     Enrich movies with director, actors, studios, distributors, publishers, year (Wikidata)
  stats      Show local SQLite corpus statistics
  export-d1  Export D1-safe SQL batch files and raw .txt scripts
  push-cf    Push SQL batches to Cloudflare D1 and raw scripts to Cloudflare R2
`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "crawl":
		fs := flag.NewFlagSet("crawl", flag.ExitOnError)
		dbPath := fs.String("db", "imsdb.db", "SQLite DB path")
		workers := fs.Int("workers", 6, "Concurrent HTTP goroutines")
		rate := fs.Float64("rate", 4.0, "Max HTTP requests/sec")
		limit := fs.Int("limit", 0, "Crawl at most N scripts (0 = all)")
		only := fs.String("only", "", "Only crawl titles containing substring")
		skipIndex := fs.Bool("skip-index", false, "Skip fetching /all-scripts.html")
		retryErr := fs.Bool("retry-errors", false, "Retry scripts previously marked error")
		refresh := fs.Bool("refresh", false, "Re-crawl already completed scripts")
		noPDF := fs.Bool("no-pdf", false, "Skip PDF extraction via pdftotext")
		_ = fs.Parse(args)

		conn, err := db.Open(*dbPath)
		must(err)
		defer conn.Close()

		err = crawler.Run(ctx, conn, crawler.Options{
			Workers:      *workers,
			RatePerSec:   *rate,
			Timeout:      20 * time.Second,
			Limit:        *limit,
			OnlyMatching: *only,
			SkipIndex:    *skipIndex,
			RetryErrors:  *retryErr,
			Refresh:      *refresh,
			ExtractPDF:   !*noPDF,
		})
		must(err)

	case "enrich":
		fs := flag.NewFlagSet("enrich", flag.ExitOnError)
		dbPath := fs.String("db", "imsdb.db", "SQLite DB path")
		tmdbKey := fs.String("tmdb-key", os.Getenv("TMDB_API_KEY"), "Optional TMDB v3 API key")
		limit := fs.Int("limit", 0, "Enrich at most N scripts (0 = all)")
		only := fs.String("only", "", "Only enrich titles containing substring")
		batchSize := fs.Int("batch-size", 30, "Wikidata SPARQL batch size")
		workers := fs.Int("workers", 4, "Concurrent Wikidata entity search workers")
		delayMs := fs.Int("delay-ms", 110, "Min interval between Wikidata search requests in ms")
		refresh := fs.Bool("refresh", false, "Re-enrich already enriched scripts")
		_ = fs.Parse(args)

		conn, err := db.Open(*dbPath)
		must(err)
		defer conn.Close()

		err = enrich.Run(ctx, conn, enrich.Options{
			TMDBKey:      *tmdbKey,
			Limit:        *limit,
			OnlyMatching: *only,
			BatchSize:    *batchSize,
			Workers:      *workers,
			Delay:        time.Duration(*delayMs) * time.Millisecond,
			Refresh:      *refresh,
		})
		must(err)

	case "stats":
		fs := flag.NewFlagSet("stats", flag.ExitOnError)
		dbPath := fs.String("db", "imsdb.db", "SQLite DB path")
		_ = fs.Parse(args)

		conn, err := db.Open(*dbPath)
		must(err)
		defer conn.Close()

		var okCnt, enrichedCnt, blocksCnt, wordsSum int64
		_ = conn.QueryRow(`SELECT COUNT(*), SUM(CASE WHEN enriched_at != '' THEN 1 ELSE 0 END), COALESCE(SUM(word_count),0) FROM scripts WHERE status='ok'`).Scan(&okCnt, &enrichedCnt, &wordsSum)
		_ = conn.QueryRow(`SELECT COUNT(*) FROM script_blocks`).Scan(&blocksCnt)
		var peopleCnt, coCnt int64
		_ = conn.QueryRow(`SELECT COUNT(*) FROM people`).Scan(&peopleCnt)
		_ = conn.QueryRow(`SELECT COUNT(*) FROM companies`).Scan(&coCnt)
		fmt.Printf("Database:         %s\n", *dbPath)
		fmt.Printf("Indexed scripts:  %d (enriched: %d)\n", okCnt, enrichedCnt)
		fmt.Printf("Dialogue/action:  %d blocks\n", blocksCnt)
		fmt.Printf("Total words:      %d\n", wordsSum)
		fmt.Printf("Facet entities:   %d people, %d companies\n", peopleCnt, coCnt)

	case "export-d1":
		fs := flag.NewFlagSet("export-d1", flag.ExitOnError)
		dbPath := fs.String("db", "imsdb.db", "SQLite DB path")
		outDir := fs.String("out-dir", "d1-export", "Output directory for SQL batches")
		chunkKB := fs.Int("chunk-kb", 1500, "Target SQL batch file size in KB")
		limit := fs.Int("limit", 0, "Export at most N scripts (0 = all)")
		writeRaw := fs.Bool("raw", true, "Also export raw .txt scripts for R2")
		_ = fs.Parse(args)

		conn, err := db.Open(*dbPath)
		must(err)
		defer conn.Close()

		files, ids, err := cfpush.ExportD1(conn, cfpush.ExportOptions{
			OutDir:   *outDir,
			ChunkKB:  *chunkKB,
			Limit:    *limit,
			WriteRaw: *writeRaw,
		})
		must(err)
		fmt.Printf("Exported %d scripts into %d SQL batch file(s) in %s\n", len(ids), len(files), *outDir)

	case "reparse":
		fs := flag.NewFlagSet("reparse", flag.ExitOnError)
		dbPath := fs.String("db", "imsdb.db", "SQLite DB path")
		maxDlg := fs.Int("below-dialogue", 50, "Only reparse scripts with fewer than N dialogue blocks (0 = all)")
		pushD1 := fs.String("push-d1", "", "Optional Cloudflare D1 database name to push reparsed scripts")
		workerDir := fs.String("worker-dir", "web", "Directory containing wrangler.jsonc")
		_ = fs.Parse(args)

		conn, err := db.Open(*dbPath)
		must(err)
		defer conn.Close()

		q := `
			SELECT s.id, s.title, r.script_text,
			       COALESCE(SUM(CASE WHEN b.block_type='dialogue' THEN 1 ELSE 0 END), 0) AS dlg
			FROM scripts s
			JOIN script_raw r ON r.script_id = s.id
			LEFT JOIN script_blocks b ON b.script_id = s.id
			WHERE s.status = 'ok'
			GROUP BY s.id
		`
		if *maxDlg > 0 {
			q += fmt.Sprintf(" HAVING dlg < %d", *maxDlg)
		}
		q += " ORDER BY s.id ASC"

		rows, err := conn.Query(q)
		must(err)
		type item struct {
			id     int64
			title  string
			text   string
			oldDlg int
		}
		var todos []item
		for rows.Next() {
			var it item
			must(rows.Scan(&it.id, &it.title, &it.text, &it.oldDlg))
			todos = append(todos, it)
		}
		rows.Close()

		var updatedIDs []int64
		recovered := 0
		for _, it := range todos {
			blocks := parser.ParseBlocks(it.text, 1600)
			newDlg := 0
			for _, b := range blocks {
				if b.BlockType == "dialogue" {
					newDlg++
				}
			}
			if newDlg > it.oldDlg || *maxDlg == 0 {
				tx, err := conn.Begin()
				must(err)
				must(db.ReplaceBlocks(tx, it.id, blocks))
				must(tx.Commit())
				updatedIDs = append(updatedIDs, it.id)
				if newDlg >= 50 {
					recovered++
				}
				fmt.Printf("  [%4d] %-38s | dialogue: %3d -> %4d (total %d blocks)\n",
					it.id, it.title[:min(len(it.title), 38)], it.oldDlg, newDlg, len(blocks))
			}
		}
		must(db.OptimizeFTS(conn))
		fmt.Printf("\nReparsed %d/%d candidate scripts (%d now >=50 dialogue blocks).\n", len(updatedIDs), len(todos), recovered)

		if *pushD1 != "" && len(updatedIDs) > 0 {
			err := cfpush.PushToCloudflare(ctx, conn, cfpush.PushOptions{
				D1Database: *pushD1,
				WorkerDir:  *workerDir,
				ChunkKB:    2500,
				ScriptIDs:  updatedIDs,
				SkipR2:     true,
			})
			must(err)
		}

	case "push-cf":
		fs := flag.NewFlagSet("push-cf", flag.ExitOnError)
		dbPath := fs.String("db", "imsdb.db", "SQLite DB path")
		d1Name := fs.String("d1", "imsdb-scripts", "Cloudflare D1 database name")
		r2Bucket := fs.String("r2", "imsdb-scripts-raw", "Cloudflare R2 bucket name")
		workerDir := fs.String("worker-dir", "worker", "Directory containing wrangler.jsonc")
		workerURL := fs.String("worker-url", "", "Optional Worker URL for fast HTTP R2 ingest")
		ingestToken := fs.String("ingest-token", os.Getenv("INGEST_TOKEN"), "Bearer token for /api/admin/script/:id")
		chunkKB := fs.Int("chunk-kb", 2500, "Target SQL batch file size in KB")
		limit := fs.Int("limit", 0, "Push at most N scripts (0 = all)")
		idsCSV := fs.String("ids", "", "Optional comma-separated script IDs to push")
		skipD1 := fs.Bool("skip-d1", false, "Skip importing SQL batches into D1")
		skipR2 := fs.Bool("skip-r2", false, "Skip uploading raw scripts to R2")
		startBatch := fs.Int("start-batch", 1, "Resume D1 import from 1-based batch index")
		r2Workers := fs.Int("r2-workers", 16, "Concurrent R2 upload workers")
		_ = fs.Parse(args)

		var onlyIDs []int64
		if *idsCSV != "" {
			for _, part := range strings.Split(*idsCSV, ",") {
				if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
					onlyIDs = append(onlyIDs, id)
				}
			}
		}

		conn, err := db.Open(*dbPath)
		must(err)
		defer conn.Close()

		err = cfpush.PushToCloudflare(ctx, conn, cfpush.PushOptions{
			D1Database:  *d1Name,
			R2Bucket:    *r2Bucket,
			WorkerDir:   *workerDir,
			WorkerURL:   *workerURL,
			IngestToken: *ingestToken,
			ChunkKB:     *chunkKB,
			Limit:       *limit,
			ScriptIDs:   onlyIDs,
			SkipD1:      *skipD1,
			SkipR2:      *skipR2,
			StartBatch:  *startBatch,
			R2Workers:   *r2Workers,
		})
		must(err)

	default:
		usage()
		os.Exit(2)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
