//go:build integration
// +build integration

package dao

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"ragflow/internal/common"
	"ragflow/internal/entity"
	"ragflow/internal/server/config"

	"gorm.io/gorm"
)

func knowledgeCompileBacklogFixture(count int) string {
	entries := make([]string, count)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"doc_id":"%032d","event_type":"doc_completed","variants":["structure"],"task_types":["Graph"]}`, i)
	}
	return "[" + strings.Join(entries, ",") + "]"
}

// integrationPGConfig builds the throwaway metadata database configuration
// from TEST_PG_* variables with the same defaults as the docker compose stack
// (postgres / infini_rag_flow on localhost:5432). CI does not provision a
// throwaway PostgreSQL, so an unset TEST_PG_HOST skips the suite instead of
// failing on a hardcoded localhost connect.
func integrationPGConfig(t *testing.T) config.PostgresConfig {
	t.Helper()
	host := os.Getenv("TEST_PG_HOST")
	if host == "" {
		t.Skip("TEST_PG_HOST unset: this test needs a throwaway PostgreSQL database")
	}
	port := 5432
	if raw := os.Getenv("TEST_PG_PORT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("invalid TEST_PG_PORT %q: %v", raw, err)
		}
		port = parsed
	}
	cfg := config.PostgresConfig{
		Host:         host,
		Port:         port,
		User:         "postgres",
		Password:     "infini_rag_flow",
		DatabaseName: "ragflow_test",
	}
	if v := os.Getenv("TEST_PG_USER"); v != "" {
		cfg.User = v
	}
	if v := os.Getenv("TEST_PG_PASSWORD"); v != "" {
		cfg.Password = v
	}
	if v := os.Getenv("TEST_PG_NAME"); v != "" {
		cfg.DatabaseName = v
	}
	return cfg
}

func openPGMigrationDB(t *testing.T) (*gorm.DB, context.Context) {
	t.Helper()
	db, err := gorm.Open(newPgDialector(integrationPGConfig(t)), &gorm.Config{TranslateError: true})
	if err != nil {
		t.Fatalf("failed to connect: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("failed to get database connection pool: %v", err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("failed to close database connection pool: %v", err)
		}
	})
	return db, context.Background()
}

// TestMigrateKnowledgeCompileQueues_Integration runs the queue split against a
// real PostgreSQL database. The SQLite unit tests cannot catch dialect
// differences in the JSON columns, so this seeds one oversized legacy backlog
// and verifies the same shape the unit tests expect.
//
// Run with:
//
//	TEST_PG_HOST=127.0.0.1 bash build.sh --test-integration ./internal/dao/...
func TestMigrateKnowledgeCompileQueues_Integration(t *testing.T) {
	db, ctx := openPGMigrationDB(t)

	for _, model := range []interface{}{&entity.KnowledgeCompileBacklog{}, &entity.KnowledgeCompileInflight{}} {
		if db.Migrator().HasTable(model) {
			t.Fatalf("%T already exists; this test requires an empty database", model)
		}
	}
	if err := db.WithContext(ctx).Exec(`CREATE TABLE knowledge_compile_docs (
		dataset_id varchar(64) NOT NULL PRIMARY KEY,
		backlog_doc_ids text NOT NULL,
		inflight_doc_ids text NOT NULL
	)`).Error; err != nil {
		t.Fatalf("failed to create legacy knowledge_compile_docs: %v", err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"knowledge_compile_docs", "knowledge_compile_docs_backlog", "knowledge_compile_docs_inflight", "system_settings"} {
			if err := db.WithContext(context.Background()).Migrator().DropTable(table); err != nil {
				t.Errorf("failed to drop %s test table: %v", table, err)
			}
		}
	})

	legacyBacklog := knowledgeCompileBacklogFixture(600)
	if len(legacyBacklog) <= 65535 {
		t.Fatalf("fixture is %d bytes, want a backlog large enough to force the split", len(legacyBacklog))
	}
	if err := db.WithContext(ctx).Exec(
		"INSERT INTO knowledge_compile_docs (dataset_id, backlog_doc_ids, inflight_doc_ids) VALUES (?, ?, '[]')",
		"kb1", legacyBacklog,
	).Error; err != nil {
		t.Fatalf("failed to seed legacy backlog: %v", err)
	}
	if err := db.AutoMigrate(&entity.KnowledgeCompileBacklog{}, &entity.KnowledgeCompileInflight{}, &entity.SystemSettings{}); err != nil {
		t.Fatal(err)
	}
	if err := setDatabaseMigrationVersion(ctx, db, tenantDefaultModelsTargetVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrateKnowledgeCompileQueues(ctx, db); err != nil {
		t.Fatalf("migrateKnowledgeCompileQueues failed: %v", err)
	}
	if version, err := GetDatabaseMigrationVersion(ctx, db); err != nil || version != knowledgeCompileQueueTargetVersion {
		t.Fatalf("migration version=%q want=%q err=%v", version, knowledgeCompileQueueTargetVersion, err)
	}

	for _, column := range []string{"backlog_doc_ids", "inflight_doc_ids"} {
		if db.Migrator().HasColumn(&entity.KnowledgeCompileDataset{}, column) {
			t.Errorf("source column %s still exists", column)
		}
	}
	var entries []entity.KnowledgeCompileEntry
	if err := db.Table((entity.KnowledgeCompileBacklog{}).TableName()).Order("queue_position").Find(&entries).Error; err != nil {
		t.Fatal(err)
	}
	if len(entries) != 600 {
		t.Fatalf("migrated %d events, want 600", len(entries))
	}
	for i, entry := range entries {
		if entry.DocID != fmt.Sprintf("%032d", i) || entry.QueuePosition != int64(i+1) || entry.EventType != "doc_completed" || len(entry.TaskTypes) != 1 || entry.TaskTypes[0] != "Graph" {
			t.Fatalf("unexpected event %d: %+v", i, entry)
		}
	}
	for _, table := range []string{"knowledge_compile_docs_backlog", "knowledge_compile_docs_inflight"} {
		var uniqueIndexes int64
		if err := db.Raw(
			"SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = ? AND indexdef LIKE 'CREATE UNIQUE %'",
			table,
		).Scan(&uniqueIndexes).Error; err != nil || uniqueIndexes != 0 {
			t.Fatalf("%s must have no primary key or unique indexes: count=%d err=%v", table, uniqueIndexes, err)
		}
	}
}

func createDuplicateIngestionTaskSchema(t *testing.T, db *gorm.DB, ctx context.Context, withPipelineLog bool) {
	t.Helper()

	tables := []string{"ingestion_task"}
	if withPipelineLog {
		tables = append(tables, "pipeline_operation_log")
	}
	for _, table := range tables {
		if db.Migrator().HasTable(table) {
			t.Fatalf("%s already exists; this test requires an empty database", table)
		}
	}
	t.Cleanup(func() {
		for _, table := range tables {
			if err := db.WithContext(context.Background()).Migrator().DropTable(table); err != nil {
				t.Errorf("failed to drop %s test table: %v", table, err)
			}
		}
	})
	if err := db.WithContext(ctx).Exec(`CREATE TABLE ingestion_task (
		id varchar(32) NOT NULL PRIMARY KEY,
		document_id varchar(32) NOT NULL,
		status varchar(32) NOT NULL,
		create_time bigint NULL,
		pipeline_log_id varchar(32) NULL
	)`).Error; err != nil {
		t.Fatalf("create ingestion_task: %v", err)
	}
	if err := db.WithContext(ctx).Exec(
		"CREATE INDEX idx_ingestion_task_document_id ON ingestion_task(document_id)",
	).Error; err != nil {
		t.Fatalf("create legacy document index: %v", err)
	}
	if !withPipelineLog {
		return
	}
	if err := db.WithContext(ctx).Exec(`CREATE TABLE pipeline_operation_log (
		id varchar(32) NOT NULL PRIMARY KEY,
		document_id varchar(32) NOT NULL,
		operation_status varchar(32) NOT NULL
	)`).Error; err != nil {
		t.Fatalf("create pipeline_operation_log: %v", err)
	}
}

func TestMigrateIngestionTaskDocumentIDUnique_Integration(t *testing.T) {
	db, ctx := openPGMigrationDB(t)

	t.Run("repairs terminal duplicates", func(t *testing.T) {
		createDuplicateIngestionTaskSchema(t, db, ctx, true)
		if err := db.WithContext(ctx).Exec(
			"INSERT INTO pipeline_operation_log (id, document_id, operation_status) VALUES (?, ?, ?)",
			"run-done", "doc-duplicate", string(entity.TaskStatusDone),
		).Error; err != nil {
			t.Fatalf("seed completed pipeline log: %v", err)
		}
		if err := db.WithContext(ctx).Exec(`INSERT INTO ingestion_task
			(id, document_id, status, create_time, pipeline_log_id)
			VALUES
			('task-old', 'doc-duplicate', 'COMPLETED', 100, 'run-done'),
			('task-new', 'doc-duplicate', 'FAILED', 200, NULL)`).Error; err != nil {
			t.Fatalf("seed duplicate ingestion tasks: %v", err)
		}

		if err := migrateIngestionTaskDocumentIDUnique(ctx, db); err != nil {
			t.Fatalf("migrateIngestionTaskDocumentIDUnique: %v", err)
		}
		var ids []string
		if err := db.WithContext(ctx).Table("ingestion_task").Pluck("id", &ids).Error; err != nil {
			t.Fatalf("list remaining ingestion tasks: %v", err)
		}
		if !reflect.DeepEqual(ids, []string{"task-new"}) {
			t.Fatalf("remaining task ids = %v, want [task-new]", ids)
		}
		hasUnique, err := hasUniqueIndex(ctx, db, "ingestion_task", []string{"document_id"})
		if err != nil {
			t.Fatalf("check unique document index: %v", err)
		}
		if !hasUnique {
			t.Fatal("ingestion_task.document_id is not unique after migration")
		}
		if err := migrateIngestionTaskDocumentIDUnique(ctx, db); err != nil {
			t.Fatalf("second migrateIngestionTaskDocumentIDUnique: %v", err)
		}
	})

	t.Run("rejects active duplicate", func(t *testing.T) {
		createDuplicateIngestionTaskSchema(t, db, ctx, false)
		if err := db.WithContext(ctx).Exec(`INSERT INTO ingestion_task
			(id, document_id, status, create_time, pipeline_log_id)
			VALUES
			('task-active', 'doc-duplicate', 'RUNNING', 100, NULL),
			('task-new', 'doc-duplicate', 'COMPLETED', 200, NULL)`).Error; err != nil {
			t.Fatalf("seed duplicate ingestion tasks: %v", err)
		}

		err := migrateIngestionTaskDocumentIDUnique(ctx, db)
		for _, want := range []string{"doc-duplicate", "task-active", common.RUNNING} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("migration error = %v, want it to contain %q", err, want)
			}
		}
		var count int64
		if err := db.WithContext(ctx).Table("ingestion_task").Count(&count).Error; err != nil {
			t.Fatalf("count ingestion tasks: %v", err)
		}
		if count != 2 {
			t.Fatalf("ingestion task count = %d, want 2 after failed migration", count)
		}
		hasUnique, err := hasUniqueIndex(ctx, db, "ingestion_task", []string{"document_id"})
		if err != nil {
			t.Fatalf("check unique document index: %v", err)
		}
		if hasUnique {
			t.Fatal("ingestion_task.document_id unexpectedly became unique")
		}
	})
}
