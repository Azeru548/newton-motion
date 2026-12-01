// Command vector validates the modernc.org/sqlite + modernc.org/sqlite/vec
// stack at Newton's stated Phase 1 scale: 20,000 segments x 768 dims, with
// FTS5, metadata filtering, hybrid fusion, rebuild and a Go brute-force
// baseline.
//
// It is a measurement tool, not production code.
package main

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"

	_ "modernc.org/sqlite"
	_ "modernc.org/sqlite/vec"
)

const (
	nClusters  = 40
	batchSize  = 500
	warmupRuns = 20
)

type stats struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50_ms"`
	P95   float64 `json:"p95_ms"`
	P99   float64 `json:"p99_ms"`
	Mean  float64 `json:"mean_ms"`
	Max   float64 `json:"max_ms"`
}

type segRow struct {
	id     int64
	refID  int64
	start  int
	end    int
	kind   string
	motion string
	hue    float64
	text   string
}

func main() {
	n := flag.Int("n", 20000, "number of segments")
	dim := flag.Int("dim", 768, "embedding dimensions")
	nq := flag.Int("queries", 200, "measured queries")
	k := flag.Int("k", 20, "neighbours per query")
	out := flag.String("out", "out", "output directory")
	flag.Parse()

	if err := os.MkdirAll(*out, 0o755); err != nil {
		panic(err)
	}
	dbPath := filepath.Join(*out, "vectors.db")
	_ = os.Remove(dbPath)
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)")
	if err != nil {
		panic(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	vecTable := fmt.Sprintf("vec_d%d", *dim)

	mustExec(db, `CREATE TABLE segment(
		id INTEGER PRIMARY KEY, ref_id INTEGER NOT NULL, start_ms INTEGER NOT NULL,
		end_ms INTEGER NOT NULL, kind TEXT NOT NULL, motion TEXT NOT NULL, hue REAL NOT NULL)`)
	mustExec(db, `CREATE TABLE embedding(
		owner_id INTEGER PRIMARY KEY, model TEXT NOT NULL, dim INTEGER NOT NULL, vector BLOB NOT NULL)`)
	mustExec(db, fmt.Sprintf(`CREATE VIRTUAL TABLE %s USING vec0(
		embedding float[%d] distance_metric=cosine,
		kind text,
		motion text,
		hue float)`, vecTable, *dim))
	mustExec(db, `CREATE VIRTUAL TABLE search_doc USING fts5(body, tokenize='unicode61 remove_diacritics 2')`)

	rng := rand.New(rand.NewSource(42))
	centroids := make([][]float32, nClusters)
	for i := range centroids {
		centroids[i] = randVec(rng, *dim)
	}

	rows := make([]segRow, 0, *n)
	vecs := make([][]float32, 0, *n)
	vectorBytes := make([][]byte, 0, *n)
	words := vocab()
	kinds := []string{"shot", "shot", "shot", "subshot", "scene"}
	motions := []string{"static", "pan_l", "pan_r", "tilt_u", "tilt_d", "zoom_in", "zoom_out", "whip"}

	for i := 1; i <= *n; i++ {
		start := rng.Intn(60000)
		dur := 120 + rng.Intn(1400)
		sentence := make([]string, 0, 12)
		for w := 0; w < 10+rng.Intn(5); w++ {
			sentence = append(sentence, words[rng.Intn(len(words))])
		}
		rows = append(rows, segRow{
			id: int64(i), refID: int64(1 + i%50), start: start, end: start + dur,
			kind: kinds[rng.Intn(len(kinds))], motion: motions[rng.Intn(len(motions))],
			hue: rng.Float64() * 360, text: joinWords(sentence),
		})
		c := centroids[rng.Intn(nClusters)]
		v := make([]float32, *dim)
		for d := range v {
			v[d] = c[d] + 0.35*float32(rng.NormFloat64())
		}
		normalize(v)
		vecs = append(vecs, v)
		vectorBytes = append(vectorBytes, float32Bytes(v))
	}

	// ---- insert ----
	insStart := time.Now()
	tx, err := db.Begin()
	if err != nil {
		panic(err)
	}
	segStmt, _ := tx.Prepare(`INSERT INTO segment(id,ref_id,start_ms,end_ms,kind,motion,hue) VALUES(?,?,?,?,?,?,?)`)
	embStmt, _ := tx.Prepare(`INSERT INTO embedding(owner_id,model,dim,vector) VALUES(?,?,?,?)`)
	vecStmt, _ := tx.Prepare(fmt.Sprintf(`INSERT INTO %s(rowid,embedding,kind,motion,hue) VALUES(?,?,?,?,?)`, vecTable))
	ftsStmt, _ := tx.Prepare(`INSERT INTO search_doc(rowid,body) VALUES(?,?)`)
	var segMs, embMs, vecMs, ftsMs float64
	for i, r := range rows {
		t0 := time.Now()
		if _, err := segStmt.Exec(r.id, r.refID, r.start, r.end, r.kind, r.motion, r.hue); err != nil {
			panic(fmt.Errorf("segment insert: %w", err))
		}
		segMs += ms(time.Since(t0))

		t0 = time.Now()
		if _, err := embStmt.Exec(r.id, "spike/768", *dim, vectorBytes[i]); err != nil {
			panic(fmt.Errorf("embedding insert: %w", err))
		}
		embMs += ms(time.Since(t0))

		t0 = time.Now()
		if _, err := vecStmt.Exec(r.id, vectorBytes[i], r.kind, r.motion, r.hue); err != nil {
			panic(fmt.Errorf("vec insert: %w", err))
		}
		vecMs += ms(time.Since(t0))

		t0 = time.Now()
		if _, err := ftsStmt.Exec(r.id, r.text); err != nil {
			panic(fmt.Errorf("fts insert: %w", err))
		}
		ftsMs += ms(time.Since(t0))

		if (i+1)%batchSize == 0 {
			segStmt.Close(); embStmt.Close(); vecStmt.Close(); ftsStmt.Close()
			if err := tx.Commit(); err != nil {
				panic(err)
			}
			tx, err = db.Begin()
			if err != nil {
				panic(err)
			}
			segStmt, _ = tx.Prepare(`INSERT INTO segment(id,ref_id,start_ms,end_ms,kind,motion,hue) VALUES(?,?,?,?,?,?,?)`)
			embStmt, _ = tx.Prepare(`INSERT INTO embedding(owner_id,model,dim,vector) VALUES(?,?,?,?)`)
			vecStmt, _ = tx.Prepare(fmt.Sprintf(`INSERT INTO %s(rowid,embedding,kind,motion,hue) VALUES(?,?,?,?,?)`, vecTable))
			ftsStmt, _ = tx.Prepare(`INSERT INTO search_doc(rowid,body) VALUES(?,?)`)
		}
	}
	segStmt.Close(); embStmt.Close(); vecStmt.Close(); ftsStmt.Close()
	if err := tx.Commit(); err != nil {
		panic(err)
	}
	insertWall := time.Since(insStart)

	var segCount, vecCount, ftsCount int
	_ = db.QueryRow(`SELECT count(*) FROM segment`).Scan(&segCount)
	_ = db.QueryRow(fmt.Sprintf(`SELECT count(*) FROM %s`, vecTable)).Scan(&vecCount)
	_ = db.QueryRow(`SELECT count(*) FROM search_doc`).Scan(&ftsCount)

	mustExec(db, `PRAGMA wal_checkpoint(TRUNCATE)`)
	dbSize := fileSize(dbPath)
	var pageCount, pageSize int64
	_ = db.QueryRow(`PRAGMA page_count`).Scan(&pageCount)
	_ = db.QueryRow(`PRAGMA page_size`).Scan(&pageSize)

	// ---- queries (separate RNG so the query set is reproducible independently
	// of how many rows were generated) ----
	qrng := rand.New(rand.NewSource(7))
	queries := make([][]byte, 0, warmupRuns+*nq)
	queryTexts := make([]string, 0, warmupRuns+*nq)
	for i := 0; i < warmupRuns+*nq; i++ {
		c := centroids[qrng.Intn(nClusters)]
		v := make([]float32, *dim)
		for d := range v {
			v[d] = c[d] + 0.35*float32(qrng.NormFloat64())
		}
		normalize(v)
		queries = append(queries, float32Bytes(v))
		queryTexts = append(queryTexts, words[qrng.Intn(len(words))])
	}

	vecKNN := func(q []byte) error {
		rows, err := db.Query(fmt.Sprintf(
			`SELECT rowid, distance FROM %s WHERE embedding MATCH ? AND k = ? ORDER BY distance`, vecTable), q, *k)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var d float64
			if err := rows.Scan(&id, &d); err != nil {
				return err
			}
		}
		return rows.Err()
	}

	vecFiltered := func(q []byte) error {
		rows, err := db.Query(fmt.Sprintf(
			`SELECT rowid, distance FROM %s WHERE embedding MATCH ? AND k = ? AND kind = 'shot' ORDER BY distance`, vecTable), q, *k)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var d float64
			if err := rows.Scan(&id, &d); err != nil {
				return err
			}
		}
		return rows.Err()
	}

	vecFilteredMotion := func(q []byte) error {
		rows, err := db.Query(fmt.Sprintf(
			`SELECT rowid, distance FROM %s WHERE embedding MATCH ? AND k = ? AND motion = 'zoom_in' ORDER BY distance`, vecTable), q, *k)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var d float64
			if err := rows.Scan(&id, &d); err != nil {
				return err
			}
		}
		return rows.Err()
	}

	ftsSearch := func(text string) ([]int64, error) {
		rows, err := db.Query(`SELECT rowid FROM search_doc WHERE search_doc MATCH ? ORDER BY rank LIMIT 50`, text)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		return ids, rows.Err()
	}

	// Brute force baseline over the same vectors, held in memory.
	bfStart := time.Now()
	flat := make([]float32, 0, len(vecs)*(*dim))
	for _, v := range vecs {
		flat = append(flat, v...)
	}
	bfLoad := time.Since(bfStart)
	qvec := make([]float32, *dim)
	brute := func(q []byte) error {
		raw := q
		for i := 0; i < *dim; i++ {
			qvec[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		}
		type pair struct {
			id  int
			sim float32
		}
		top := make([]pair, 0, *k)
		for i := 0; i < len(vecs); i++ {
			base := i * (*dim)
			var dot float32
			for d := 0; d < *dim; d++ {
				dot += qvec[d] * flat[base+d]
			}
			if len(top) < *k {
				top = append(top, pair{i + 1, dot})
				if len(top) == *k {
					sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
				}
			} else if dot > top[len(top)-1].sim {
				top[len(top)-1] = pair{i + 1, dot}
				sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
			}
		}
		return nil
	}

	// Parallel scan: 4 workers, the shape a production in-process index would use.
	brutePar := func(q []byte) error {
		raw := q
		for i := 0; i < *dim; i++ {
			qvec[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		}
		const workers = 4
		var wg sync.WaitGroup
		var mu sync.Mutex
		type pair struct {
			id  int
			sim float32
		}
		merged := make([]pair, 0, workers**k)
		chunk := (len(vecs) + workers - 1) / workers
		for w := 0; w < workers; w++ {
			lo, hi := w*chunk, (w+1)*chunk
			if hi > len(vecs) {
				hi = len(vecs)
			}
			if lo >= hi {
				continue
			}
			wg.Add(1)
			go func(lo, hi int) {
				defer wg.Done()
				top := make([]pair, 0, *k)
				for i := lo; i < hi; i++ {
					base := i * (*dim)
					var dot float32
					for d := 0; d < *dim; d++ {
						dot += qvec[d] * flat[base+d]
					}
					if len(top) < *k {
						top = append(top, pair{i + 1, dot})
						if len(top) == *k {
							sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
						}
					} else if dot > top[len(top)-1].sim {
						top[len(top)-1] = pair{i + 1, dot}
						sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
					}
				}
				mu.Lock()
				merged = append(merged, top...)
				mu.Unlock()
			}(lo, hi)
		}
		wg.Wait()
		sort.Slice(merged, func(a, b int) bool { return merged[a].sim > merged[b].sim })
		return nil
	}

	// The shape the revised ADR proposes: filters narrow the candidate set, then
	// the scan runs only over the surviving vectors. The id set and float matrix
	// are held in memory by the adapter (loaded once, appended on write), which
	// is why no per-query SQL fetch is charged here.
	shotIDs := make([]int64, 0, segCount)
	mask := make([]bool, segCount)
	idRows, err := db.Query(`SELECT id FROM segment WHERE kind = 'shot' ORDER BY id`)
	if err != nil {
		panic(err)
	}
	for idRows.Next() {
		var id int64
		_ = idRows.Scan(&id)
		shotIDs = append(shotIDs, id)
		mask[id-1] = true
	}
	idRows.Close()

	bruteFiltered := func(q []byte) error {
		for i := 0; i < *dim; i++ {
			qvec[i] = math.Float32frombits(binary.LittleEndian.Uint32(q[i*4:]))
		}
		type pair struct {
			id  int64
			sim float32
		}
		top := make([]pair, 0, *k)
		for i := 0; i < len(vecs); i++ {
			if !mask[i] {
				continue
			}
			base := i * (*dim)
			var dot float32
			for d := 0; d < *dim; d++ {
				dot += qvec[d] * flat[base+d]
			}
			if len(top) < *k {
				top = append(top, pair{int64(i + 1), dot})
				if len(top) == *k {
					sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
				}
			} else if dot > top[len(top)-1].sim {
				top[len(top)-1] = pair{int64(i + 1), dot}
				sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
			}
		}
		return nil
	}

	// Brute-force vector ids for hybrid fusion (exact top-k over all vectors).
	bruteIDs := func(q []byte) []int64 {
		for i := 0; i < *dim; i++ {
			qvec[i] = math.Float32frombits(binary.LittleEndian.Uint32(q[i*4:]))
		}
		type pair struct {
			id  int64
			sim float32
		}
		top := make([]pair, 0, *k)
		for i := 0; i < len(vecs); i++ {
			base := i * (*dim)
			var dot float32
			for d := 0; d < *dim; d++ {
				dot += qvec[d] * flat[base+d]
			}
			if len(top) < *k {
				top = append(top, pair{int64(i + 1), dot})
				if len(top) == *k {
					sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
				}
			} else if dot > top[len(top)-1].sim {
				top[len(top)-1] = pair{int64(i + 1), dot}
				sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
			}
		}
		ids := make([]int64, len(top))
		for i := range top {
			ids[i] = top[i].id
		}
		return ids
	}

	hybridVec := func(q []byte, text string) error {
		ids, err := ftsSearch(text)
		if err != nil {
			return err
		}
		vids, err := vecIDs(db, vecTable, q, *k)
		if err != nil {
			return err
		}
		_ = fuseRRF(ids, vids, *k)
		return nil
	}

	hybridBrute := func(q []byte, text string) error {
		ids, err := ftsSearch(text)
		if err != nil {
			return err
		}
		_ = fuseRRF(ids, bruteIDs(q), *k)
		return nil
	}

	res := map[string]stats{
		"vec_knn_k20":             bench(*nq, queries, func(q []byte, i int) error { return vecKNN(q) }),
		"vec_knn_filtered_kind":   bench(*nq, queries, func(q []byte, i int) error { return vecFiltered(q) }),
		"vec_knn_filtered_motion": bench(*nq, queries, func(q []byte, i int) error { return vecFilteredMotion(q) }),
		"hybrid_fts_plus_vec":     bench(*nq, queries, func(q []byte, i int) error { return hybridVec(q, queryTexts[i]) }),
		"hybrid_fts_plus_brute":   bench(*nq, queries, func(q []byte, i int) error { return hybridBrute(q, queryTexts[i]) }),
		"bruteforce_go_k20":       bench(*nq, queries, func(q []byte, i int) error { return brute(q) }),
		"bruteforce_par4_k20":     bench(*nq, queries, func(q []byte, i int) error { return brutePar(q) }),
		"bruteforce_filtered_cached": bench(*nq, queries, func(q []byte, i int) error { return bruteFiltered(q) }),
	}

	// Correctness: does vec0 return the same neighbours as exact search?
	agreement := compareTopK(db, vecTable, queries[len(queries)-1], flat, *dim, *k, len(vecs))

	// ---- rebuild ----
	rbStart := time.Now()
	mustExec(db, fmt.Sprintf(`DROP TABLE %s`, vecTable))
	mustExec(db, fmt.Sprintf(`CREATE VIRTUAL TABLE %s USING vec0(
		embedding float[%d] distance_metric=cosine,
		kind text,
		motion text,
		hue float)`, vecTable, *dim))
	type meta struct {
		kind, motion string
		hue          float64
	}
	metas := make(map[int64]meta, segCount)
	mrows, err := db.Query(`SELECT id, kind, motion, hue FROM segment`)
	if err != nil {
		panic(err)
	}
	for mrows.Next() {
		var id int64
		var m meta
		if err := mrows.Scan(&id, &m.kind, &m.motion, &m.hue); err != nil {
			panic(err)
		}
		metas[id] = m
	}
	mrows.Close()

	// Read the authoritative vectors first: with MaxOpenConns(1) a transaction
	// holds the only connection, so querying from db while the tx is open would
	// deadlock. This is exactly the write-discipline constraint the architecture
	// describes, hit in practice.
	src, err := db.Query(`SELECT owner_id, vector FROM embedding ORDER BY owner_id`)
	if err != nil {
		panic(err)
	}
	srcRows := make([][]byte, 0, segCount)
	srcIDs := make([]int64, 0, segCount)
	for src.Next() {
		var id int64
		var vec []byte
		if err := src.Scan(&id, &vec); err != nil {
			panic(err)
		}
		srcIDs = append(srcIDs, id)
		srcRows = append(srcRows, vec)
	}
	src.Close()
	rbPrepared := time.Since(rbStart)

	rtx, err := db.Begin()
	if err != nil {
		panic(err)
	}
	rstmt, _ := rtx.Prepare(fmt.Sprintf(`INSERT INTO %s(rowid,embedding,kind,motion,hue) VALUES(?,?,?,?,?)`, vecTable))
	var rebuilt int
	for i, id := range srcIDs {
		m := metas[id]
		if _, err := rstmt.Exec(id, srcRows[i], m.kind, m.motion, m.hue); err != nil {
			panic(fmt.Errorf("rebuild insert: %w", err))
		}
		rebuilt++
	}
	rstmt.Close()
	if err := rtx.Commit(); err != nil {
		panic(err)
	}
	rebuildWall := time.Since(rbStart)

	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)

	outp := map[string]any{
		"stack":          "modernc.org/sqlite + modernc.org/sqlite/vec",
		"segments":       segCount,
		"vectors":        vecCount,
		"fts_docs":       ftsCount,
		"dim":            *dim,
		"k":              *k,
		"queries":        *nq,
		"insert_wall_ms": ms(insertWall),
		"insert_per_row_ms": map[string]float64{
			"segment": segMs / float64(segCount), "embedding": embMs / float64(segCount),
			"vec0": vecMs / float64(segCount), "fts5": ftsMs / float64(segCount),
		},
		"insert_rows_per_s": float64(segCount) / insertWall.Seconds(),
		"db_bytes":          dbSize,
		"db_page_count":     pageCount,
		"db_page_size":      pageSize,
		"benchmarks":        res,
		"vec_vs_bruteforce_topk_agreement": agreement,
		"bf_load_ms":                       ms(bfLoad),
		"rebuild_wall_ms":                  ms(rebuildWall),
		"rebuild_read_ms":                  ms(rbPrepared),
		"rebuild_rows_per_s":               float64(rebuilt) / rebuildWall.Seconds(),
		"heap_alloc_bytes":                 m.HeapAlloc,
		"heap_sys_bytes":                   m.HeapSys,
		"total_alloc_bytes":                m.TotalAlloc,
		"process_working_set":              workingSetBytes(),
		"go_version":                       runtime.Version(),
	}
	b, _ := json.MarshalIndent(outp, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "metrics.json"), b, 0o644); err != nil {
		panic(err)
	}

	fmt.Printf("rows=%d dim=%d db=%.1fMB insert=%.0fms (%.0f rows/s) rebuild=%.0fms\n",
		segCount, *dim, float64(dbSize)/1e6, ms(insertWall), float64(segCount)/insertWall.Seconds(), ms(rebuildWall))
	for _, name := range []string{"vec_knn_k20", "vec_knn_filtered_kind", "vec_knn_filtered_motion", "hybrid_fts_plus_vec", "bruteforce_go_k20", "bruteforce_par4_k20", "bruteforce_filtered_cached", "hybrid_fts_plus_brute"} {
		s := res[name]
		fmt.Printf("%-24s p50=%7.2fms p95=%7.2fms p99=%7.2fms mean=%7.2fms\n", name, s.P50, s.P95, s.P99, s.Mean)
	}
	fmt.Printf("vec0 vs exact top-%d agreement=%.2f%%\n", *k, agreement*100)
}

func bench(n int, queries [][]byte, fn func([]byte, int) error) stats {
	// queries[0:warmupRuns] are warm-up.
	for i := 0; i < warmupRuns && i < len(queries); i++ {
		if err := fn(queries[i], i); err != nil {
			panic(err)
		}
	}
	lats := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		q := queries[warmupRuns+i]
		t0 := time.Now()
		if err := fn(q, warmupRuns+i); err != nil {
			panic(err)
		}
		lats = append(lats, ms(time.Since(t0)))
	}
	sort.Float64s(lats)
	var sum float64
	for _, v := range lats {
		sum += v
	}
	return stats{Count: n, P50: pct(lats, .5), P95: pct(lats, .95), P99: pct(lats, .99), Mean: sum / float64(len(lats)), Max: lats[len(lats)-1]}
}

func vecIDs(db *sql.DB, table string, q []byte, k int) ([]int64, error) {
	rows, err := db.Query(fmt.Sprintf(`SELECT rowid FROM %s WHERE embedding MATCH ? AND k = ? ORDER BY distance`, table), q, k)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func fuseRRF(a, b []int64, k int) []int64 {
	const c = 60.0
	score := map[int64]float64{}
	for i, id := range a {
		score[id] += 1.0 / (c + float64(i+1))
	}
	for i, id := range b {
		score[id] += 1.0 / (c + float64(i+1))
	}
	type p struct {
		id int64
		s  float64
	}
	ps := make([]p, 0, len(score))
	for id, s := range score {
		ps = append(ps, p{id, s})
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].s > ps[j].s })
	if len(ps) > k {
		ps = ps[:k]
	}
	out := make([]int64, len(ps))
	for i := range ps {
		out[i] = ps[i].id
	}
	return out
}

func compareTopK(db *sql.DB, table string, q []byte, flat []float32, dim, k, n int) float64 {
	got, err := vecIDs(db, table, q, k)
	if err != nil {
		return 0
	}
	want := map[int64]bool{}
	qf := make([]float32, dim)
	for i := 0; i < dim; i++ {
		qf[i] = math.Float32frombits(binary.LittleEndian.Uint32(q[i*4:]))
	}
	type pair struct {
		id  int64
		sim float32
	}
	top := make([]pair, 0, k)
	for i := 0; i < n; i++ {
		base := i * dim
		var dot float32
		for d := 0; d < dim; d++ {
			dot += qf[d] * flat[base+d]
		}
		if len(top) < k {
			top = append(top, pair{int64(i + 1), dot})
			if len(top) == k {
				sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
			}
		} else if dot > top[len(top)-1].sim {
			top[len(top)-1] = pair{int64(i + 1), dot}
			sort.Slice(top, func(a, b int) bool { return top[a].sim > top[b].sim })
		}
	}
	for _, p := range top {
		want[p.id] = true
	}
	hit := 0
	for _, id := range got {
		if want[id] {
			hit++
		}
	}
	if len(got) == 0 {
		return 0
	}
	return float64(hit) / float64(len(got))
}

func mustExec(db *sql.DB, q string) {
	if _, err := db.Exec(q); err != nil {
		panic(fmt.Errorf("exec %q: %w", q, err))
	}
}

func randVec(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	normalize(v)
	return v
}

func normalize(v []float32) {
	var n float32
	for _, x := range v {
		n += x * x
	}
	n = float32(math.Sqrt(float64(n)))
	if n == 0 {
		return
	}
	for i := range v {
		v[i] /= n
	}
}

func float32Bytes(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
	}
	return b
}

func vocab() []string {
	return []string{"product", "hero", "whip", "pan", "zoom", "cut", "fade", "reveal",
		"logo", "grid", "title", "card", "cinematic", "editorial", "minimal", "dark",
		"accent", "motion", "beat", "synced", "texture", "grain", "shadow", "light",
		"hard", "soft", "camera", "dolly", "handheld", "static", "sequence", "montage",
		"closeup", "wide", "macro", "speed", "ramp", "slide", "wipe", "mask",
		"gradient", "contrast", "warm", "cool", "neutral", "launch", "feature", "callout"}
}

func joinWords(w []string) string {
	out := ""
	for i, s := range w {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

func fileSize(p string) int64 {
	var total int64
	for _, suffix := range []string{"", "-wal"} {
		if st, err := os.Stat(p + suffix); err == nil {
			total += st.Size()
		}
	}
	return total
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(p*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}
