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
	"github.com/spf13/viper"
)

type DocEngineConfig struct {
	ES         ElasticsearchConfig `mapstructure:"es"`
	OpenSearch OpenSearchConfig    `mapstructure:"os"`
	Infinity   InfinityConfig      `mapstructure:"infinity"`
}

type OpenSearchConfig struct {
	Hosts    string `mapstructure:"hosts"`
	Username string `mapstructure:"username"`
	Password string `mapstructure:"password"`
	// InsecureSkipVerify disables TLS certificate verification. It is off by
	// default; enable it only for a development cluster with a self-signed
	// certificate.
	InsecureSkipVerify bool `mapstructure:"insecure_skip_verify"`
	// CACertPath is the optional path to a PEM CA certificate bundle to trust.
	CACertPath string `mapstructure:"ca_cert_path"`
	// ClientCertPath is the optional path to a PEM client certificate for mTLS.
	ClientCertPath string `mapstructure:"client_cert_path"`
	// ClientKeyPath is the optional path to a PEM client private key for mTLS.
	ClientKeyPath string `mapstructure:"client_key_path"`
}

// ElasticsearchConfig Elasticsearch configuration
type ElasticsearchConfig struct {
	Hosts    string `mapstructure:"hosts"`
	Username string `mapstructure:"username"`
	Password string `mapstructure:"password"`
}

// InfinityConfig Infinity configuration
type InfinityConfig struct {
	URI                    string `mapstructure:"uri"`
	PostgresPort           int    `mapstructure:"postgres_port"`
	DBName                 string `mapstructure:"db_name"`
	MappingFileName        string `mapstructure:"mapping_file_name"`
	DocMetaMappingFileName string `mapstructure:"doc_meta_mapping_file_name"`
}

// ParseDocEngineConfig reads every document-engine section from the
// service configuration into the doc engine settings.
func (c *Config) ParseDocEngineConfig(v *viper.Viper) error {
	c.parseInfinityConfig(v)
	c.parseElasticsearchConfig(v)
	c.parseOpenSearchConfig(v)
	return nil
}

func (c *Config) parseInfinityConfig(v *viper.Viper) {
	// Default Infinity config
	c.docEngine.Infinity.URI = "localhost:23817"
	c.docEngine.Infinity.PostgresPort = 5432
	c.docEngine.Infinity.DBName = "default_db"
	c.docEngine.Infinity.MappingFileName = "infinity_mapping.json"
	c.docEngine.Infinity.DocMetaMappingFileName = "doc_meta_infinity_mapping.json"

	if !v.IsSet("infinity") {
		return
	}
	sub := v.Sub("infinity")
	if sub == nil {
		return
	}

	if sub.IsSet("uri") {
		c.docEngine.Infinity.URI = sub.GetString("uri")
	}

	if sub.IsSet("postgres_port") {
		c.docEngine.Infinity.PostgresPort = sub.GetInt("postgres_port")
	}

	if sub.IsSet("db_name") {
		c.docEngine.Infinity.DBName = sub.GetString("db_name")
	}

	if sub.IsSet("mapping_file_name") {
		c.docEngine.Infinity.MappingFileName = sub.GetString("mapping_file_name")
	}

	if sub.IsSet("doc_meta_mapping_file_name") {
		c.docEngine.Infinity.DocMetaMappingFileName = sub.GetString("doc_meta_mapping_file_name")
	}
}

func (c *Config) parseElasticsearchConfig(v *viper.Viper) {
	// Default Elasticsearch config
	c.docEngine.ES.Hosts = "http://localhost:1200"
	c.docEngine.ES.Username = "elastic"
	c.docEngine.ES.Password = "infini_rag_flow"

	if !v.IsSet("es") {
		return
	}
	sub := v.Sub("es")
	if sub == nil {
		return
	}

	if sub.IsSet("hosts") {
		c.docEngine.ES.Hosts = sub.GetString("hosts")
	}

	if sub.IsSet("username") {
		c.docEngine.ES.Username = sub.GetString("username")
	}

	if sub.IsSet("password") {
		c.docEngine.ES.Password = sub.GetString("password")
	}
}

func (c *Config) GetElasticsearchConfig() ElasticsearchConfig {
	return c.docEngine.ES
}

func (e ElasticsearchConfig) ExportConfigs() map[string]interface{} {
	var esConfigs map[string]interface{}
	esConfigs = make(map[string]interface{})
	esConfigs["hosts"] = e.Hosts
	esConfigs["username"] = e.Username
	esConfigs["password"] = e.Password
	return esConfigs
}

func (c *Config) parseOpenSearchConfig(v *viper.Viper) {
	c.docEngine.OpenSearch.Hosts = "http://localhost:1201"
	c.docEngine.OpenSearch.Username = "admin"
	c.docEngine.OpenSearch.Password = "infini_rag_flow_OS_01"

	// Fully qualified parent keys, not v.Sub("os"): Sub drops the root
	// AutomaticEnv (env prefix/replacer), and IsSet("os") cannot see
	// child environment variables, so an env-only deployment
	// (RAGFLOW_OS_HOSTS, ... with no YAML section) would silently keep
	// every default.
	if v.IsSet("os.hosts") {
		c.docEngine.OpenSearch.Hosts = v.GetString("os.hosts")
	}
	if v.IsSet("os.username") {
		c.docEngine.OpenSearch.Username = v.GetString("os.username")
	}
	if v.IsSet("os.password") {
		c.docEngine.OpenSearch.Password = v.GetString("os.password")
	}
	if v.IsSet("os.insecure_skip_verify") {
		c.docEngine.OpenSearch.InsecureSkipVerify = v.GetBool("os.insecure_skip_verify")
	}
	if v.IsSet("os.ca_cert_path") {
		c.docEngine.OpenSearch.CACertPath = v.GetString("os.ca_cert_path")
	}
	if v.IsSet("os.client_cert_path") {
		c.docEngine.OpenSearch.ClientCertPath = v.GetString("os.client_cert_path")
	}
	if v.IsSet("os.client_key_path") {
		c.docEngine.OpenSearch.ClientKeyPath = v.GetString("os.client_key_path")
	}
}

func (c *Config) GetOpenSearchConfig() OpenSearchConfig {
	return c.docEngine.OpenSearch
}

func (o OpenSearchConfig) ExportConfigs() map[string]interface{} {
	osConfigs := make(map[string]interface{})
	osConfigs["hosts"] = o.Hosts
	osConfigs["username"] = o.Username
	osConfigs["password"] = o.Password
	osConfigs["insecure_skip_verify"] = o.InsecureSkipVerify
	if o.CACertPath != "" {
		osConfigs["ca_cert_path"] = o.CACertPath
	}
	if o.ClientCertPath != "" {
		osConfigs["client_cert_path"] = o.ClientCertPath
	}
	if o.ClientKeyPath != "" {
		osConfigs["client_key_path"] = o.ClientKeyPath
	}
	return osConfigs
}

func (c *Config) IsElasticConfigured() bool {
	return c.docEngine.ES.Hosts != ""
}

func (c *Config) GetInfinityConfig() InfinityConfig {
	return c.docEngine.Infinity
}

func (i InfinityConfig) ExportConfigs() map[string]interface{} {
	var infinityConfigs map[string]interface{}
	infinityConfigs = make(map[string]interface{})
	infinityConfigs["uri"] = i.URI
	infinityConfigs["postgres_port"] = i.PostgresPort
	infinityConfigs["db_name"] = i.DBName
	infinityConfigs["mapping_file_name"] = i.MappingFileName
	infinityConfigs["doc_meta_mapping_file_name"] = i.DocMetaMappingFileName
	return infinityConfigs
}
