//
//  Copyright 2026 The InfiniFlow Authors. All Rights Reserved.
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.
//

package dao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"ragflow/internal/common"
	"ragflow/internal/entity"
	"slices"
	"strings"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

// RunMigrations runs all manual database migrations
// These are migrations that cannot be handled by AutoMigrate alone
func RunMigrations(ctx context.Context, db *gorm.DB) error {
	// Add unique index on user.email
	if err := migrateAddUniqueEmail(ctx, db); err != nil {
		return fmt.Errorf("failed to add unique index on user.email: %w", err)
	}

	// Add unique index on ingestion_task.document_id
	if err := migrateIngestionTaskDocumentIDUnique(ctx, db); err != nil {
		return fmt.Errorf("failed to add unique index on ingestion_task.document_id: %w", err)
	}

	// Add case-insensitive unique constraint on knowledgebase (tenant_id, name)
	if err := migrateKnowledgebaseNameUnique(ctx, db); err != nil {
		return fmt.Errorf("failed to add unique index on knowledgebase (tenant_id, name): %w", err)
	}

	// Add unique constraint on user_canvas (user_id, canvas_category, title)
	if err := migrateUserCanvasTitleUnique(ctx, db); err != nil {
		return fmt.Errorf("failed to add unique index on user_canvas (user_id, canvas_category, title): %w", err)
	}

	if err := migrateGeneralChunkerParserConfigs(ctx, db); err != nil {
		return fmt.Errorf("failed to migrate general chunker parser configs: %w", err)
	}

	if err := migrateConnectorCredentials(ctx, db); err != nil {
		return fmt.Errorf("failed to encrypt connector credentials: %w", err)
	}

	// Backfill the tenant model tables from the legacy tenant_llm table.
	if err := migrateModelData(ctx, db); err != nil {
		return fmt.Errorf("failed to migrate tenant model data: %w", err)
	}

	// Drop the tables left behind by the abandoned tenant-level model group
	// feature. Failover is configured per conversation instead, so nothing
	// read or wrote them any more.
	if err := dropAbandonedModelGroupTables(ctx, db); err != nil {
		return fmt.Errorf("failed to drop abandoned model group tables: %w", err)
	}

	common.Info("All manual migrations completed successfully")
	return nil
}

// dropAbandonedModelGroupTables removes tenant_model_group_mapping, and a
// tenant_model_group table that still carries the abandoned feature's schema.
//
// The tables were created by AutoMigrate for a tenant-scoped failover-group
// feature that was never shipped: no service read them, and the per-conversation
// failover path replaced the concept entirely. Their Go definitions are gone, so
// without this they would linger in every existing database with no way to remove
// them. AutoMigrate cannot express a drop, hence the explicit migration.
//
// The enterprise model-group feature now owns the tenant_model_group name
// (entity.TenantModelGroup, auto-migrated together with tenant_model_group_map),
// so the group table must never be dropped blindly. It is removed only when the
// feature's map table is absent: the feature always creates both tables in one
// auto-migrate pass, so their presence proves the table is live, while their
// absence proves the table is the abandoned feature's leftover and safe to drop
// before AutoMigrate recreates it with the current definition.
func dropAbandonedModelGroupTables(ctx context.Context, db *gorm.DB) error {
	migrator := db.WithContext(ctx).Migrator()
	if migrator.HasTable("tenant_model_group_mapping") {
		if err := migrator.DropTable("tenant_model_group_mapping"); err != nil {
			return fmt.Errorf("drop tenant_model_group_mapping: %w", err)
		}
		common.Info("Dropped unused table", zap.String("table", "tenant_model_group_mapping"))
	}
	if migrator.HasTable("tenant_model_group") && !migrator.HasTable("tenant_model_group_map") {
		if err := migrator.DropTable("tenant_model_group"); err != nil {
			return fmt.Errorf("drop tenant_model_group: %w", err)
		}
		common.Info("Dropped unused table", zap.String("table", "tenant_model_group"))
	}
	return nil
}

// migrateAddUniqueEmail enforces uniqueness on user.email.
//
// Rows that already share an address are resolved before the index is created:
// the superuser - or the oldest account when the address has none - keeps it,
// and the remaining rows are renamed to "<email>_DUPLICATE_<id prefix>".
// Renaming is what makes the index creatable on installations that accumulated
// duplicates before the constraint existed.
func migrateAddUniqueEmail(ctx context.Context, db *gorm.DB) error {
	if !db.WithContext(ctx).Migrator().HasTable("user") {
		return nil
	}

	hasUnique, err := hasUniqueIndex(ctx, db, "user", []string{"email"})
	if err != nil {
		return err
	}
	if hasUnique {
		return nil
	}

	if err = renameDuplicateEmails(ctx, db); err != nil {
		return err
	}

	// Reaching this point means any existing index on the address is not unique,
	// and a same-named non-unique index would block the unique one.
	if err = dropIndexIfExists(ctx, db, "user", "idx_user_email"); err != nil {
		return err
	}

	common.Info("Adding unique index on user.email...")
	return addUniqueIndex(ctx, db, `"user"`, "idx_user_email", []string{"email"})
}

func migrateIngestionTaskDocumentIDUnique(ctx context.Context, db *gorm.DB) error {
	if !db.WithContext(ctx).Migrator().HasTable("ingestion_task") {
		return nil
	}

	const indexName = "idx_ingestion_task_document_id"
	columns := []string{"document_id"}

	hasUnique, err := hasUniqueIndex(ctx, db, "ingestion_task", columns)
	if err != nil {
		return err
	}
	if hasUnique {
		return nil
	}

	if err = repairDuplicateIngestionTasks(ctx, db); err != nil {
		return err
	}

	// A non-unique index under the same name would block the unique one.
	if err = dropIndexIfExists(ctx, db, "ingestion_task", indexName); err != nil {
		return err
	}

	return addUniqueIndex(ctx, db, "ingestion_task", indexName, columns)
}

// repairDuplicateIngestionTasks keeps the task selected by GetByDocumentID and
// removes older terminal rows before the unique document index is created.
// Active duplicates and terminal rows whose bound pipeline log is still open
// require operator intervention because deleting them could orphan a worker or
// run ledger.
func repairDuplicateIngestionTasks(ctx context.Context, db *gorm.DB) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var documentIDs []string
		if err := tx.Model(&entity.IngestionTask{}).
			Select("document_id").
			Group("document_id").
			Having("COUNT(*) > 1").
			Order("document_id").
			Pluck("document_id", &documentIDs).Error; err != nil {
			return fmt.Errorf("find duplicate ingestion_task.document_id values: %w", err)
		}
		if len(documentIDs) == 0 {
			return nil
		}

		hasPipelineLogID := tx.Migrator().HasColumn(&entity.IngestionTask{}, "pipeline_log_id")
		columns := "id, document_id, status, create_time"
		if hasPipelineLogID {
			columns += ", pipeline_log_id"
		}

		var staleTasks []entity.IngestionTask
		for _, documentID := range documentIDs {
			var tasks []entity.IngestionTask
			if err := tx.Model(&entity.IngestionTask{}).
				Select(columns).
				Where("document_id = ?", documentID).
				Order("COALESCE(create_time, 0) DESC").
				Order("id DESC").
				Find(&tasks).Error; err != nil {
				return fmt.Errorf("load duplicate ingestion tasks for document %s: %w", documentID, err)
			}
			if len(tasks) < 2 {
				continue
			}
			for _, task := range tasks[1:] {
				if !common.IsTerminalTaskStatus(task.Status) {
					return fmt.Errorf(
						"cannot add unique index on ingestion_task.document_id: duplicate task %s for document %s is %s; stop ingestors and resolve the duplicate task before upgrading",
						task.ID, task.DocumentID, task.Status,
					)
				}
				if hasPipelineLogID && task.PipelineLogID != nil && *task.PipelineLogID != "" {
					if err := requireSettledDuplicateTaskRun(tx, task); err != nil {
						return err
					}
				}
				staleTasks = append(staleTasks, task)
			}
		}

		for _, task := range staleTasks {
			result := tx.Where("id = ? AND status = ?", task.ID, task.Status).
				Delete(&entity.IngestionTask{})
			if result.Error != nil {
				return fmt.Errorf("delete duplicate ingestion task %s: %w", task.ID, result.Error)
			}
			if result.RowsAffected != 1 {
				return fmt.Errorf(
					"cannot delete duplicate ingestion task %s for document %s: task changed during migration",
					task.ID, task.DocumentID,
				)
			}
		}
		common.Warn(
			"Removed duplicate terminal ingestion tasks before adding the unique document index",
			zap.Int("rows", len(staleTasks)),
		)
		return nil
	})
}

func requireSettledDuplicateTaskRun(tx *gorm.DB, task entity.IngestionTask) error {
	if !tx.Migrator().HasTable("pipeline_operation_log") {
		return fmt.Errorf(
			"cannot add unique index on ingestion_task.document_id: duplicate task %s for document %s references pipeline log %s, but pipeline_operation_log is missing",
			task.ID, task.DocumentID, *task.PipelineLogID,
		)
	}

	var operationStatus string
	err := tx.Table("pipeline_operation_log").
		Select("operation_status").
		Where("id = ? AND document_id = ?", *task.PipelineLogID, task.DocumentID).
		Take(&operationStatus).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf(
			"cannot add unique index on ingestion_task.document_id: duplicate task %s for document %s references missing pipeline log %s",
			task.ID, task.DocumentID, *task.PipelineLogID,
		)
	}
	if err != nil {
		return fmt.Errorf("load pipeline log %s for duplicate task %s: %w", *task.PipelineLogID, task.ID, err)
	}
	if isOpenPipelineOperationStatus(operationStatus) {
		return fmt.Errorf(
			"cannot add unique index on ingestion_task.document_id: duplicate task %s for document %s is bound to open pipeline log %s; settle the log before upgrading",
			task.ID, task.DocumentID, *task.PipelineLogID,
		)
	}
	if !isTerminalPipelineOperationStatus(operationStatus) {
		return fmt.Errorf(
			"cannot add unique index on ingestion_task.document_id: duplicate task %s for document %s is bound to pipeline log %s with unknown status %q",
			task.ID, task.DocumentID, *task.PipelineLogID, operationStatus,
		)
	}
	return nil
}

func isOpenPipelineOperationStatus(status string) bool {
	return slices.Contains(expandPipelineOperationStatuses(OpenPipelineOperationStatuses()), status)
}

func isTerminalPipelineOperationStatus(status string) bool {
	return slices.Contains(expandPipelineOperationStatuses([]string{
		string(entity.TaskStatusCancel),
		string(entity.TaskStatusDone),
		string(entity.TaskStatusFail),
	}), status)
}

// migrateIngestionTaskPipelineLogID adds ingestion_task.pipeline_log_id when
// the column is missing.
//
// It runs after AutoMigrate rather than being left to it. AutoMigrate reaches a
// new column only once every earlier column has converged, so any failure on
// the way (a duplicate key, a rejected ALTER) silently skips it, and every
// ingestion_task query selects all columns: a missing column then fails the
// whole API with Error 1054.
func migrateIngestionTaskPipelineLogID(ctx context.Context, db *gorm.DB) error {
	// Use the model, not the bare table name: HasColumn resolves the field
	// against the statement schema and dereferences it, which a plain string
	// does not provide (the SQLite migrator tolerates it, the MySQL one panics).
	migrator := db.WithContext(ctx).Migrator()
	if !migrator.HasTable(&entity.IngestionTask{}) {
		return nil
	}
	if migrator.HasColumn(&entity.IngestionTask{}, "pipeline_log_id") {
		return nil
	}
	if err := db.WithContext(ctx).Exec(
		"ALTER TABLE ingestion_task ADD COLUMN pipeline_log_id varchar(32) NULL",
	).Error; err != nil {
		if isPostgresDuplicateObjectErr(err) {
			return nil
		}
		return fmt.Errorf("failed to add ingestion_task.pipeline_log_id: %w", err)
	}
	common.Info("Added ingestion_task.pipeline_log_id")
	return nil
}

// migrateIngestionLogRunIdentity adds the run identity and pipeline version
// columns. It is explicit because runtime AutoMigrate cannot be trusted to
// converge an existing schema safely.
func migrateIngestionLogRunIdentity(ctx context.Context, db *gorm.DB) error {
	migrator := db.WithContext(ctx).Migrator()
	if migrator.HasTable(&entity.PipelineOperationLog{}) {
		if !migrator.HasColumn(&entity.PipelineOperationLog{}, "run_count") {
			if err := db.WithContext(ctx).Exec(
				"ALTER TABLE pipeline_operation_log ADD COLUMN run_count int NULL",
			).Error; err != nil && !isDuplicateColumnError(err) {
				return fmt.Errorf("add pipeline_operation_log.run_count: %w", err)
			}
		}
		if err := createIngestionLogIndexIfMissing(migrator, &entity.PipelineOperationLog{}, "idx_pipeline_operation_log_document_run", "add pipeline_operation_log document/run index"); err != nil {
			return err
		}
		if !migrator.HasColumn(&entity.PipelineOperationLog{}, "pipeline_version_id") {
			if err := db.WithContext(ctx).Exec(
				"ALTER TABLE pipeline_operation_log ADD COLUMN pipeline_version_id varchar(32) NULL",
			).Error; err != nil && !isDuplicateColumnError(err) {
				return fmt.Errorf("add pipeline_operation_log.pipeline_version_id: %w", err)
			}
		}
	}

	if migrator.HasTable(&entity.IngestionTaskLog{}) {
		if !migrator.HasColumn(&entity.IngestionTaskLog{}, "pipeline_log_id") {
			if err := db.WithContext(ctx).Exec(
				"ALTER TABLE ingestion_task_log ADD COLUMN pipeline_log_id varchar(32) NULL",
			).Error; err != nil && !isDuplicateColumnError(err) {
				return fmt.Errorf("add ingestion_task_log.pipeline_log_id: %w", err)
			}
		}
		if !migrator.HasColumn(&entity.IngestionTaskLog{}, "event_type") {
			if err := db.WithContext(ctx).Exec(
				"ALTER TABLE ingestion_task_log ADD COLUMN event_type smallint NOT NULL DEFAULT 4",
			).Error; err != nil && !isDuplicateColumnError(err) {
				return fmt.Errorf("add ingestion_task_log.event_type: %w", err)
			}
		}
		if err := createIngestionLogIndexIfMissing(migrator, &entity.IngestionTaskLog{}, "idx_ingestion_task_log_pipeline_id", "add ingestion_task_log pipeline index"); err != nil {
			return err
		}
	}
	return nil
}

type ingestionLogSchemaMigrator interface {
	HasIndex(any, string) bool
	CreateIndex(any, string) error
}

func createIngestionLogIndexIfMissing(migrator ingestionLogSchemaMigrator, model any, name, operation string) error {
	if migrator.HasIndex(model, name) {
		return nil
	}
	if err := migrator.CreateIndex(model, name); err != nil && !migrator.HasIndex(model, name) {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return nil
}

// isDuplicateColumnError reports whether err means the column is already
// there: one of the duplicate-object SQLSTATEs on the lib/pq connection. A
// bare "already exists" text match is deliberately absent — unrelated
// failures phrase themselves that way too.
func isDuplicateColumnError(err error) bool {
	if err == nil {
		return false
	}
	return isPostgresDuplicateObjectErr(err)
}

// migrateKnowledgebaseNameUnique adds a case-insensitive unique constraint on
// (tenant_id, name) for valid knowledge bases. A stored generated column
// (name_ci) computes LOWER(name) only for status='1' rows and is NULL otherwise,
// so soft-deleted rows never block name reuse (NULLs never conflict in a
// PostgreSQL unique index). The unique index backstops the check-then-write
// path in CreateDataset/UpdateDataset against concurrent duplicate inserts,
// and the resulting duplicate-key error is mapped back to the "already
// exists" domain error at the service layer.
func migrateKnowledgebaseNameUnique(ctx context.Context, db *gorm.DB) error {
	if !db.WithContext(ctx).Migrator().HasTable("knowledgebase") {
		return nil
	}

	// Add the generated column if it does not exist yet. PostgreSQL only
	// supports stored generated columns.
	var colExists int64
	if err := db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'knowledgebase' AND column_name = 'name_ci'`).Scan(&colExists).Error; err != nil {
		return err
	}
	if colExists == 0 {
		common.Info("Adding generated column name_ci to knowledgebase...")
		if err := db.WithContext(ctx).Exec(`ALTER TABLE knowledgebase
			ADD COLUMN name_ci VARCHAR(128) GENERATED ALWAYS AS (
				CASE WHEN status = '1' THEN LOWER(name) ELSE NULL END
			) STORED`).Error; err != nil {
			if isPostgresDuplicateObjectErr(err) {
				common.Info("Column name_ci already exists, skipping")
			} else {
				return fmt.Errorf("failed to add generated column name_ci: %w", err)
			}
		}
	}

	const indexName = "idx_kb_tenant_name_ci"

	// Check whether the unique index already exists.
	idxExists, err := hasNamedIndex(ctx, db, "knowledgebase", indexName)
	if err != nil {
		return err
	}
	if idxExists {
		return nil
	}

	// Check for duplicate valid names before adding the index.
	var duplicateCount int64
	if err := db.WithContext(ctx).Raw(`
		SELECT COUNT(*) FROM (
			SELECT tenant_id, name_ci FROM knowledgebase
			WHERE name_ci IS NOT NULL
			GROUP BY tenant_id, name_ci HAVING COUNT(*) > 1
		) AS duplicates
	`).Scan(&duplicateCount).Error; err != nil {
		return err
	}
	if duplicateCount > 0 {
		return fmt.Errorf("found %d duplicate (tenant_id, name) pairs among valid knowledge bases; resolve these before the unique index can be created", duplicateCount)
	}

	common.Info("Adding unique index on knowledgebase (tenant_id, name_ci)...")
	if err := db.WithContext(ctx).Exec(
		"CREATE UNIQUE INDEX " + indexName + " ON knowledgebase (tenant_id, name_ci)").Error; err != nil {
		if isPostgresDuplicateObjectErr(err) {
			common.Info("Index already exists, skipping")
			return nil
		}
		return fmt.Errorf("failed to add unique index on knowledgebase (tenant_id, name_ci): %w", err)
	}

	return nil
}

func migrateUserCanvasTitleUnique(ctx context.Context, db *gorm.DB) error {
	if !db.WithContext(ctx).Migrator().HasTable("user_canvas") {
		return nil
	}

	const indexName = "idx_user_canvas_user_category_title"

	idxExists, err := hasNamedIndex(ctx, db, "user_canvas", indexName)
	if err != nil {
		return err
	}
	if idxExists {
		return nil
	}

	var duplicateCount int64
	if err := db.WithContext(ctx).Raw(`
		SELECT COUNT(*) FROM (
			SELECT user_id, canvas_category, title FROM user_canvas
			WHERE title IS NOT NULL
			GROUP BY user_id, canvas_category, title HAVING COUNT(*) > 1
		) AS duplicates
	`).Scan(&duplicateCount).Error; err != nil {
		return err
	}
	if duplicateCount > 0 {
		return fmt.Errorf("found %d duplicate (user_id, canvas_category, title) groups in user_canvas; resolve these before the unique index can be created", duplicateCount)
	}

	common.Info("Adding unique index on user_canvas (user_id, canvas_category, title)...")
	if err := db.WithContext(ctx).Exec(
		"CREATE UNIQUE INDEX " + indexName + " ON user_canvas (user_id, canvas_category, title)").Error; err != nil {
		if isPostgresDuplicateObjectErr(err) {
			common.Info("Index already exists, skipping")
			return nil
		}
		return fmt.Errorf("failed to add unique index on user_canvas (user_id, canvas_category, title): %w", err)
	}

	return nil
}

// knowledgebaseParserConfigTargetVersion is the database version a completed
// ingestion/parser config migration brings the database to. It is stored in
// the shared system_settings migration marker and precedes the tenant-model
// max_tokens backfill.
const knowledgebaseParserConfigTargetVersion = "v1.0.0-rc2.dev1"

// removedParserConfigKeys are the top level knowledgebase parser config keys the
// cleanup deletes. raptor and graphrag moved out of the dataset
// parser config, so the stored sections are dead data.
var removedParserConfigKeys = []string{"raptor", "graphrag"}

// migrateKnowledgebaseParserConfig deletes the retired raptor and graphrag
// sections from knowledgebase.parser_config, leaving every other key of the
// stored JSON untouched.
//
// It runs after AutoMigrate: the shared version marker is monotonic, and this
// step's version sorts above the conversation split's, so running it any
// earlier would mark that split as done on a database that has not run it yet.
func migrateKnowledgebaseParserConfig(ctx context.Context, db *gorm.DB) error {
	currentVersion, err := GetDatabaseMigrationVersion(ctx, db)
	if err != nil {
		return fmt.Errorf("read database migration version: %w", err)
	}
	if shouldSkipMigration(currentVersion, knowledgebaseParserConfigTargetVersion) {
		common.Info("Knowledgebase parser configs already cleaned, skipping",
			zap.String("current_version", currentVersion),
			zap.String("target_version", knowledgebaseParserConfigTargetVersion))
		return nil
	}
	if !db.WithContext(ctx).Migrator().HasTable("knowledgebase") {
		return nil
	}

	common.Info("Running knowledgebase parser config migration",
		zap.String("current_version", currentVersion),
		zap.String("target_version", knowledgebaseParserConfigTargetVersion))
	migrated, err := removeParserConfigKeys(ctx, db)
	if err != nil {
		return err
	}
	if err := setDatabaseMigrationVersion(ctx, db, knowledgebaseParserConfigTargetVersion); err != nil {
		return fmt.Errorf("mark database migration version %s: %w", knowledgebaseParserConfigTargetVersion, err)
	}
	common.Info("Knowledgebase parser config migration completed",
		zap.Int("knowledgebases", migrated),
		zap.String("version", knowledgebaseParserConfigTargetVersion))
	return nil
}

// knowledgebaseParserConfigRow reads one knowledgebase row's parser config as
// raw text, so a malformed payload is skipped instead of failing the stage.
type knowledgebaseParserConfigRow struct {
	ID           string  `gorm:"column:id"`
	ParserConfig *string `gorm:"column:parser_config"`
}

func removeParserConfigKeys(ctx context.Context, db *gorm.DB) (int, error) {
	var migrated int
	var rows []knowledgebaseParserConfigRow
	result := db.WithContext(ctx).Model(&entity.Knowledgebase{}).
		Select("id", "parser_config").Order("id").
		FindInBatches(&rows, parserConfigMigrationBatchSize, func(batchDB *gorm.DB, _ int) error {
			return batchDB.Transaction(func(tx *gorm.DB) error {
				for _, row := range rows {
					config, ok := parseParserConfig(row.ParserConfig)
					if !ok || !dropRemovedParserConfigKeys(config) {
						continue
					}
					if err := tx.Model(&entity.Knowledgebase{}).Where("id = ?", row.ID).
						Update("parser_config", entity.JSONMap(config)).Error; err != nil {
						return fmt.Errorf("update knowledgebase parser config %q: %w", row.ID, err)
					}
					migrated++
				}
				return nil
			})
		})
	if result.Error != nil {
		return migrated, fmt.Errorf("read knowledgebase parser configs: %w", result.Error)
	}
	return migrated, nil
}

// parseParserConfig decodes one stored parser config. It reports false for a
// missing, empty or non-object payload, which no cleanup can apply to.
func parseParserConfig(raw *string) (map[string]interface{}, bool) {
	if raw == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, false
	}
	config := make(map[string]interface{})
	if err := json.Unmarshal([]byte(trimmed), &config); err != nil {
		return nil, false
	}
	return config, true
}

// dropRemovedParserConfigKeys deletes the retired sections and reports whether
// the config changed, so only rows that actually carry them are rewritten.
func dropRemovedParserConfigKeys(config map[string]interface{}) bool {
	removed := false
	for _, key := range removedParserConfigKeys {
		if _, ok := config[key]; ok {
			delete(config, key)
			removed = true
		}
	}
	return removed
}

// addColumnIfNotExists adds a column if it doesn't exist
func addColumnIfNotExists(ctx context.Context, db *gorm.DB, tableName, columnName, columnDef string) error {
	if !db.WithContext(ctx).Migrator().HasTable(tableName) {
		return nil
	}

	exists, err := columnExists(ctx, db, tableName, columnName)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}

	common.Info("Adding column",
		zap.String("table", tableName),
		zap.String("column", columnName))
	sql := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", tableName, columnName, columnDef)
	return db.WithContext(ctx).Exec(sql).Error
}

// columnExists reports whether the current database already has the column.
// table_schema is pinned to current_schema() so that a PostgreSQL cluster
// hosting more than one RAGFlow database never matches another schema's
// tables.
//
// It replaces gorm's Migrator.HasColumn, which panics when the table is passed
// as a string: HasColumn only fills Statement.Table for strings and then
// dereferences the unparsed Statement.Schema.
func columnExists(ctx context.Context, db *gorm.DB, table, column string) (bool, error) {
	var count int64
	if err := db.WithContext(ctx).Raw(`
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?
	`, table, column).Scan(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// pgIndexRow is one index as reported by pg_indexes.
type pgIndexRow struct {
	Indexname string
	Indexdef  string
}

// listTableIndexes returns the indexes of one table in the current schema.
func listTableIndexes(ctx context.Context, db *gorm.DB, table string) ([]pgIndexRow, error) {
	var rows []pgIndexRow
	if err := db.WithContext(ctx).Raw(`
		SELECT indexname, indexdef FROM pg_indexes
		WHERE schemaname = current_schema() AND tablename = ?
	`, table).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// extractIndexColumns pulls the column list out of a pg_indexes.indexdef
// ("CREATE [UNIQUE] INDEX name ON table USING btree (col1, col2) [WHERE ...]").
// The first balanced parenthesis group after the accessor is the column list;
// trailing WHERE clauses are separate groups and are ignored.
func extractIndexColumns(indexdef string) []string {
	start := strings.Index(indexdef, "(")
	if start < 0 {
		return nil
	}
	depth := 0
	end := -1
	for i := start; i < len(indexdef); i++ {
		switch indexdef[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				end = i
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return nil
	}
	raw := indexdef[start+1 : end]
	parts := strings.Split(raw, ",")
	columns := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		part = strings.Trim(part, `"`)
		if part != "" {
			columns = append(columns, part)
		}
	}
	return columns
}

// sameColumnSet reports whether the two column lists hold the same names.
func sameColumnSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sortedA := slices.Clone(a)
	sortedB := slices.Clone(b)
	slices.Sort(sortedA)
	slices.Sort(sortedB)
	return slices.Equal(sortedA, sortedB)
}

// hasUniqueIndex reports whether a unique index spans exactly the given columns.
// Matching on the column set rather than on the index name keeps the migrations
// idempotent when an equivalent index already exists under another name.
func hasUniqueIndex(ctx context.Context, db *gorm.DB, table string, columns []string) (bool, error) {
	rows, err := listTableIndexes(ctx, db, table)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if !strings.HasPrefix(row.Indexdef, "CREATE UNIQUE INDEX") {
			continue
		}
		if sameColumnSet(extractIndexColumns(row.Indexdef), columns) {
			return true, nil
		}
	}
	return false, nil
}

// hasNamedIndex reports whether an index with the given name exists on the
// table.
func hasNamedIndex(ctx context.Context, db *gorm.DB, table, indexName string) (bool, error) {
	rows, err := listTableIndexes(ctx, db, table)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.Indexname == indexName {
			return true, nil
		}
	}
	return false, nil
}

// addUniqueIndex creates a unique index over the given columns.
func addUniqueIndex(ctx context.Context, db *gorm.DB, table, indexName string, columns []string) error {
	sql := fmt.Sprintf("CREATE UNIQUE INDEX %s ON %s (%s)", indexName, table, strings.Join(columns, ", "))
	if err := db.WithContext(ctx).Exec(sql).Error; err != nil {
		if isPostgresDuplicateObjectErr(err) {
			common.Info("Index already exists, skipping", zap.String("index", indexName))
			return nil
		}
		return fmt.Errorf("failed to add unique index %s on %s: %w", indexName, table, err)
	}
	return nil
}

// dropIndexIfExists removes a named index when it is present.
func dropIndexIfExists(ctx context.Context, db *gorm.DB, table, indexName string) error {
	exists, err := hasNamedIndex(ctx, db, table, indexName)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if err := db.WithContext(ctx).Exec(fmt.Sprintf("DROP INDEX IF EXISTS %s", indexName)).Error; err != nil {
		return fmt.Errorf("failed to drop index %s on %s: %w", indexName, table, err)
	}
	return nil
}

// renameDuplicateEmails renames every user row that shares an address with
// another row, leaving the address on the superuser - or on the oldest row when
// the address has no superuser. The unique index is only creatable once no
// duplicates remain.
func renameDuplicateEmails(ctx context.Context, db *gorm.DB) error {
	var duplicates []string
	if err := db.WithContext(ctx).Raw(`
		SELECT email FROM "user" GROUP BY email HAVING COUNT(*) > 1
	`).Scan(&duplicates).Error; err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	common.Warn("Renaming duplicate user emails before adding the unique index", zap.Int("addresses", len(duplicates)))
	for _, email := range duplicates {
		var ids []string
		if err := db.WithContext(ctx).Raw(`
			SELECT id FROM "user" WHERE email = ?
			ORDER BY is_superuser DESC, create_time ASC
		`, email).Scan(&ids).Error; err != nil {
			return err
		}
		if len(ids) < 2 {
			continue
		}
		for _, id := range ids[1:] {
			if err := db.WithContext(ctx).Exec(
				`UPDATE "user" SET email = ? WHERE id = ?`,
				duplicateEmailAddress(email, id), id,
			).Error; err != nil {
				return fmt.Errorf("failed to rename duplicate email %q: %w", email, err)
			}
		}
	}
	return nil
}

// duplicateEmailAddress builds the placeholder address for a shadowed duplicate
// row, clamped to the column width so the rename cannot fail on length.
func duplicateEmailAddress(email, id string) string {
	const (
		maxEmailLength = 255
		duplicateTag   = "_DUPLICATE_"
		idPrefixLength = 8
	)
	if len(id) > idPrefixLength {
		id = id[:idPrefixLength]
	}
	suffix := duplicateTag + id
	runes := []rune(email)
	if keep := maxEmailLength - len(suffix); len(runes) > keep {
		runes = runes[:keep]
	}
	return string(runes) + suffix
}
