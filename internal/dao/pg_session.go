package dao

import (
	"database/sql"
	"fmt"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// OpenIndependentPGDB opens a separate pool with the active connection
// settings. Session-scoped advisory locks must not reserve connections from
// the application pool while their owners run database operations through
// that same pool.
func OpenIndependentPGDB(db *gorm.DB) (*sql.DB, error) {
	var config *postgres.Config
	switch dialector := db.Dialector.(type) {
	case pgDialector:
		config = dialector.Config
	case *postgres.Dialector:
		config = dialector.Config
	default:
		return nil, fmt.Errorf("independent session requires a PostgreSQL dialector")
	}
	if config == nil || config.DSN == "" {
		return nil, fmt.Errorf("independent session requires a PostgreSQL DSN")
	}
	driverName := config.DriverName
	if driverName == "" {
		driverName = "postgres"
	}
	pool, err := sql.Open(driverName, config.DSN)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(0)
	return pool, nil
}
