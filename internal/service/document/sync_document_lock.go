package document

import (
	"context"
	"database/sql"
	"fmt"

	"ragflow/internal/common"
	"ragflow/internal/dao"
	"ragflow/internal/service"
)

// acquireSyncDocumentLock serializes sync side effects across database
// sessions, including for documents that have not been inserted yet. SQLite
// uses the process lock only for the default in-memory unit fixtures.
func acquireSyncDocumentLock(ctx context.Context, docID string) (func(), error) {
	key := "sync-document:" + service.Hash128(docID)
	if dao.DB.Dialector.Name() == "sqlite" {
		// SQLite is used by the in-memory service unit fixtures. Its lock key
		// must differ from the parse lock acquired by StartParseDocuments.
		return lockDocumentParse(key), nil
	}
	pool, err := dao.OpenIndependentPGDB(dao.DB)
	if err != nil {
		return nil, err
	}
	unlock, err := acquirePGSyncDocumentLock(ctx, pool, key)
	if err != nil {
		_ = pool.Close()
		return nil, err
	}
	return func() {
		// Closing the dedicated session also releases a session-scoped
		// advisory lock if the explicit release fails; it is never returned
		// to the application pool.
		defer pool.Close()
		unlock()
	}, nil
}

// acquirePGSyncDocumentLock owns a session advisory lock on one dedicated
// connection until its release callback runs. It holds no row lock or SQL
// transaction.
func acquirePGSyncDocumentLock(ctx context.Context, pool *sql.DB, key string) (func(), error) {
	lockCtx, cancel := context.WithTimeout(ctx, cleanupBatchTimeout)
	defer cancel()
	conn, err := pool.Conn(lockCtx)
	if err != nil {
		return nil, err
	}
	var granted bool
	err = conn.QueryRowContext(lockCtx, "SELECT pg_try_advisory_lock(hashtext($1))", key).Scan(&granted)
	if err != nil || !granted {
		_ = conn.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("could not acquire sync document lock %s", key)
	}
	return func() {
		defer conn.Close()
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupBatchTimeout)
		defer cancel()
		var released bool
		if err := conn.QueryRowContext(releaseCtx, "SELECT pg_advisory_unlock(hashtext($1))", key).Scan(&released); err != nil || !released {
			common.Warn(fmt.Sprintf("release sync document lock %s failed: %v", key, err))
		}
	}, nil
}
