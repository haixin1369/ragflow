//go:build integration

package dao

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ragflow/internal/entity"

	"gorm.io/gorm"
)

func TestAPITokenLimitConcurrentPostgres(t *testing.T) {
	adminCfg := integrationPGConfig(t)
	adminCfg.DatabaseName = "postgres"
	admin, err := gorm.Open(newPgDialector(adminCfg), &gorm.Config{})
	if err != nil {
		t.Fatal("connect to test PostgreSQL")
	}
	sqlAdmin, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlAdmin.Close() })
	// Own a fresh database; never alter the database named in the supplied config.
	name := fmt.Sprintf("api_token_limit_%d", time.Now().UnixNano())
	if err := admin.Exec(`CREATE DATABASE "` + name + `"`).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Exec(`DROP DATABASE "` + name + `"`).Error; err != nil {
			t.Errorf("drop disposable database: %v", err)
		}
	})
	adminCfg.DatabaseName = name
	db, err := gorm.Open(newPgDialector(adminCfg), &gorm.Config{})
	if err != nil {
		t.Fatal("connect to disposable database")
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(&entity.Tenant{}, &entity.APIToken{}, &entity.SystemSettings{}); err != nil {
		t.Fatal(err)
	}
	if !t.Run("atomic default seed", func(t *testing.T) {
		seed := entity.SystemSettings{Name: "api_key.max_count", Value: "16", Source: "variable", DataType: "integer"}
		existing := entity.SystemSettings{Name: "api_key.max_count", Value: "37", Source: "admin", DataType: "integer"}
		if err := db.Create(&existing).Error; err != nil {
			t.Fatal(err)
		}
		if err := insertMissingSystemSettings(t.Context(), db, []entity.SystemSettings{seed}); err != nil {
			t.Fatal(err)
		}
		var stored entity.SystemSettings
		if err := db.Where("name = ?", seed.Name).Take(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Name != existing.Name || stored.Value != existing.Value || stored.Source != existing.Source || stored.DataType != existing.DataType {
			t.Fatalf("existing setting overwritten: got %+v, want %+v", stored, existing)
		}
		if err := db.Where("name = ?", seed.Name).Delete(&entity.SystemSettings{}).Error; err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				<-start
				if err := insertMissingSystemSettings(t.Context(), db, []entity.SystemSettings{seed}); err != nil {
					t.Errorf("concurrent seed: %v", err)
				}
			})
		}
		close(start)
		wg.Wait()
		var rows []entity.SystemSettings
		if err := db.Where("name = ?", seed.Name).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Value != "16" {
			t.Fatalf("unexpected seeded rows: %+v", rows)
		}
		if err := db.Where("name = ?", seed.Name).Delete(&entity.SystemSettings{}).Error; err != nil {
			t.Fatal(err)
		}
	}) {
		return
	}
	if err := db.Create(&entity.Tenant{ID: "tenant-1", ParserIDs: ""}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&entity.SystemSettings{Name: "api_key.max_count", Value: "24", Source: "admin", DataType: "integer"}).Error; err != nil {
		t.Fatal(err)
	}
	// PostgreSQL compares setting names case-sensitively: a case-variant name
	// is a different setting and cannot hijack the quota, so the reader falls
	// back to the default when the properly named row is missing.
	if err := db.Model(&entity.SystemSettings{}).Where("name = ?", "api_key.max_count").Updates(map[string]any{"name": "Api_Key.Max_Count", "value": "0"}).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := GetAPITokenLimit(t.Context(), db); err != nil || got != DefaultAPITokenLimit {
		t.Fatalf("case-variant setting name = (%d, %v), want default %d", got, err, DefaultAPITokenLimit)
	}
	if err := db.Model(&entity.SystemSettings{}).Where("name = ?", "Api_Key.Max_Count").Updates(map[string]any{"name": "api_key.max_count", "value": "24"}).Error; err != nil {
		t.Fatal(err)
	}
	limit, err := GetAPITokenLimit(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var created atomic.Int32
	for i := range 48 {
		wg.Go(func() {
			<-start
			err := NewAPITokenDAO().Create(t.Context(), db, &entity.APIToken{TenantID: "tenant-1", Token: fmt.Sprint(i)})
			switch {
			case err == nil:
				created.Add(1)
			case !errors.Is(err, ErrAPITokenLimitReached):
				t.Errorf("unexpected creation error: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
	var count int64
	if err := db.Model(&entity.APIToken{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if created.Load() != int32(limit) || count != int64(limit) {
		t.Fatalf("concurrent requests exceeded quota: created=%d stored=%d", created.Load(), count)
	}
}
