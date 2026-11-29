package document

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPGSyncDocumentLockAcquisitionOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		granted bool
		err     error
	}{
		{"not granted", false, nil},
		{"query error", false, errors.New("lock query failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { pool.Close() })
			query := mock.ExpectQuery(`SELECT pg_try_advisory_lock\(hashtext\(\$1\)\)`).WithArgs("sync-document:test")
			if tc.err != nil {
				query.WillReturnError(tc.err)
			} else {
				query.WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(tc.granted))
			}
			unlock, err := acquirePGSyncDocumentLock(t.Context(), pool, "sync-document:test")
			if err == nil || unlock != nil {
				t.Fatalf("failed acquisition = %v, unlock = %v", err, unlock != nil)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("query error = %v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestPGSyncDocumentLockReleaseAfterCancellation pins that a release after the
// caller's context is cancelled still reaches the server: the release runs on
// a detached context, and the dedicated session closes even when the unlock
// reports failure.
func TestPGSyncDocumentLockReleaseAfterCancellation(t *testing.T) {
	for _, releaseFails := range []bool{false, true} {
		name := "release-success"
		if releaseFails {
			name = "release-error"
		}
		t.Run(name, func(t *testing.T) {
			pool, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			pool.SetMaxOpenConns(1)
			mock.ExpectQuery(`SELECT pg_try_advisory_lock\(hashtext\(\$1\)\)`).WithArgs("sync-document:test").
				WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
			release := mock.ExpectQuery(`SELECT pg_advisory_unlock\(hashtext\(\$1\)\)`).WithArgs("sync-document:test")
			if releaseFails {
				release.WillReturnError(errors.New("release unavailable"))
			} else {
				release.WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
			}
			ctx, cancel := context.WithCancel(t.Context())
			unlock, err := acquirePGSyncDocumentLock(ctx, pool, "sync-document:test")
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			cancel()
			unlock()
			// The session-scoped advisory lock dies with the dedicated
			// connection that the unlock callback closed.
			if err := pool.Close(); err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
