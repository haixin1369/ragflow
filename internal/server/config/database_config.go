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

package config

import (
	"fmt"

	"github.com/spf13/viper"

	"ragflow/internal/common"
)

// PostgresConfig is the metadata database configuration. PostgreSQL is the
// only supported metadata database.
type PostgresConfig struct {
	DatabaseName   string `mapstructure:"name"` // database name
	User           string `mapstructure:"user"`
	Password       string `mapstructure:"password"`
	Host           string `mapstructure:"host"`
	Port           int    `mapstructure:"port"`
	MaxConnections int    `mapstructure:"max_connections"`
	StaleTimeout   int    `mapstructure:"stale_timeout"`
	// SSLMode is the lib/pq sslmode. Empty is not a plaintext license: the
	// connection resolves it by host — disable on loopback, verify-full on
	// every other TCP host.
	SSLMode string `mapstructure:"ssl_mode"`
}

func (c *Config) ParseDatabaseConfig(v *viper.Viper) error {
	databaseType := c.general.Database
	if envType := common.GetEnvSmall(common.EnvDBType); envType != "" {
		databaseType = envType
	}
	if databaseType != "" && databaseType != "postgres" {
		return fmt.Errorf("database type %s is not supported; the metadata database is PostgreSQL", databaseType)
	}
	c.parsePostgresConfig(v)
	return nil
}

// parsePostgresConfig reads the `postgres:` section. Fully qualified keys
// rather than v.Sub("postgres"): Sub drops the root AutomaticEnv, so an
// env-only deployment would silently keep every default.
func (c *Config) parsePostgresConfig(v *viper.Viper) {
	c.database.DatabaseName = "rag_flow"
	c.database.User = "postgres"
	c.database.Password = "infini_rag_flow"
	c.database.Host = "localhost"
	c.database.Port = 5432
	c.database.MaxConnections = 100
	c.database.StaleTimeout = 300

	if v.IsSet("postgres.name") {
		c.database.DatabaseName = v.GetString("postgres.name")
	}
	if v.IsSet("postgres.user") {
		c.database.User = v.GetString("postgres.user")
	}
	if v.IsSet("postgres.password") {
		c.database.Password = v.GetString("postgres.password")
	}
	if v.IsSet("postgres.host") {
		c.database.Host = v.GetString("postgres.host")
	}
	if v.IsSet("postgres.port") {
		c.database.Port = v.GetInt("postgres.port")
	}
	if v.IsSet("postgres.max_connections") {
		c.database.MaxConnections = v.GetInt("postgres.max_connections")
	}
	if v.IsSet("postgres.stale_timeout") {
		c.database.StaleTimeout = v.GetInt("postgres.stale_timeout")
	}
	if v.IsSet("postgres.ssl_mode") {
		c.database.SSLMode = v.GetString("postgres.ssl_mode")
	}
}

// GetPostgresConfig returns the metadata database configuration.
func (c *Config) GetPostgresConfig() PostgresConfig {
	return c.database
}

func (m PostgresConfig) ExportConfigs() map[string]interface{} {
	postgresConfigs := make(map[string]interface{})
	postgresConfigs["database_name"] = m.DatabaseName
	postgresConfigs["username"] = m.User
	postgresConfigs["password"] = m.Password
	postgresConfigs["host"] = m.Host
	postgresConfigs["port"] = m.Port
	postgresConfigs["ssl_mode"] = m.SSLMode
	postgresConfigs["max_connections"] = m.MaxConnections
	postgresConfigs["stale_timeout"] = m.StaleTimeout
	return postgresConfigs
}
