package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"newton/internal/domain"
)

// probeTable is a scratch table for transaction tests; using `project` would
// drag domain validation into every rollback assertion.
func probeTable(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.writer.ExecContext(context.Background(),
		`CREATE TABLE tx_probe (v INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
}

func countProbes(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.reader.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM tx_probe`).Scan(&n); err != nil {
		t.Fatalf("count probes: %v", err)
	}
	return n
}

func TestWithTxCommits(t *testing.T) {
	db := migratedTestDB(t)
	probeTable(t, db)
	ctx := context.Background()

	err := db.WithTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (v) VALUES (1)`)
		return err
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
	if n := countProbes(t, db); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

func TestWithTxRollsBackOnError(t *testing.T) {
	db := migratedTestDB(t)
	probeTable(t, db)
	sentinel := errors.New("stop")

	err := db.WithTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (v) VALUES (1)`); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithTx error = %v, want the callback error", err)
	}
	if n := countProbes(t, db); n != 0 {
		t.Fatalf("rows = %d after rollback, want 0", n)
	}
}

func TestWithTxRollsBackOnPanic(t *testing.T) {
	db := migratedTestDB(t)
	probeTable(t, db)

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the panic did not propagate")
			}
		}()
		_ = db.WithTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (v) VALUES (1)`); err != nil {
				return err
			}
			panic("boom")
		})
	}()
	if n := countProbes(t, db); n != 0 {
		t.Fatalf("rows = %d after panic rollback, want 0", n)
	}
}

func TestWithTxNestedReusesTx(t *testing.T) {
	db := migratedTestDB(t)
	probeTable(t, db)
	ctx := context.Background()

	err := db.WithTx(ctx, func(outer context.Context, outerTx *sql.Tx) error {
		if _, err := outerTx.ExecContext(outer, `INSERT INTO tx_probe (v) VALUES (1)`); err != nil {
			return err
		}
		// The inner call must reuse the outer transaction: acquiring the
		// writer's single connection a second time would block forever.
		return db.WithTx(outer, func(inner context.Context, innerTx *sql.Tx) error {
			if innerTx != outerTx {
				t.Error("nested WithTx opened a second transaction")
			}
			_, err := innerTx.ExecContext(inner, `INSERT INTO tx_probe (v) VALUES (2)`)
			return err
		})
	})
	if err != nil {
		t.Fatalf("nested WithTx: %v", err)
	}
	if n := countProbes(t, db); n != 2 {
		t.Fatalf("rows = %d, want 2", n)
	}
}

// TestTxDoesNotSelfDeadlock is the test §14.2/AC17 requires: inside an open
// write transaction the writer's only connection is held, so a query on the
// *sql.DB waits for a connection that cannot be returned until the transaction
// ends. busy_timeout does not apply to connection acquisition, so the wait is
// bounded only by the context. The store must fail within it, not hang.
func TestTxDoesNotSelfDeadlock(t *testing.T) {
	db := migratedTestDB(t)
	probeTable(t, db)
	ctx := context.Background()

	start := time.Now()
	err := db.WithTx(ctx, func(outer context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(outer, `INSERT INTO tx_probe (v) VALUES (1)`); err != nil {
			return err
		}
		blocked, cancel := context.WithTimeout(outer, 2*time.Second)
		defer cancel()
		var one int
		err := db.writer.QueryRowContext(blocked, `SELECT 1`).Scan(&one)
		if err == nil {
			t.Fatal("querying the writer inside an open transaction succeeded; the single connection is not exclusive")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("query error = %v, want the context deadline", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("the deadlock path took %v; it must be bounded by the context", elapsed)
	}
	// The transaction survived the failed query and committed its insert.
	if n := countProbes(t, db); n != 1 {
		t.Fatalf("rows = %d, want the transaction's 1", n)
	}
}

func TestWithTxCarriesTxInContext(t *testing.T) {
	db := migratedTestDB(t)
	probeTable(t, db)

	if _, ok := InTx(context.Background()); ok {
		t.Fatal("a bare context already carries a transaction")
	}
	err := db.WithTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		got, ok := InTx(ctx)
		if !ok || got != tx {
			t.Fatal("InTx did not return the transaction WithTx started")
		}
		// readExec/writeExec must both pick the transaction, never a handle.
		if db.readExec(ctx) != execer(tx) {
			t.Error("readExec did not reuse the transaction")
		}
		if db.writeExec(ctx) != execer(tx) {
			t.Error("writeExec did not reuse the transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
}

func TestWithTxCanceledContext(t *testing.T) {
	db := migratedTestDB(t)
	probeTable(t, db)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := db.WithTx(ctx, func(context.Context, *sql.Tx) error { return nil })
	if err == nil {
		t.Fatal("WithTx with a canceled context succeeded")
	}
}

func TestRepositoriesRejectRawDriverErrors(t *testing.T) {
	// A sanity check on the shared wrapper: no error leaving the package is a
	// bare driver error, so callers branch on codes only.
	db := migratedTestDB(t)
	_, err := db.Projects().Get(context.Background(), domain.ProjectID("prj_01ARZ3NDEKTSV4RRFFQ69G5FAV"))
	if err == nil {
		t.Fatal("Get of a missing project succeeded")
	}
	var typed *domain.Error
	if !errors.As(err, &typed) {
		t.Fatalf("error is not typed: %v", err)
	}
}
