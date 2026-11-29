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
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/lib/pq"
	"gorm.io/gorm/schema"
	"ragflow/internal/entity"
)

func TestKnowledgeCompileQueuesHaveNoPrimaryKey(t *testing.T) {
	for _, model := range []interface{}{&entity.KnowledgeCompileBacklog{}, &entity.KnowledgeCompileInflight{}} {
		parsed, err := schema.Parse(model, &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			t.Fatalf("parse %T schema: %v", model, err)
		}
		if len(parsed.PrimaryFields) != 0 || parsed.FieldsByName["ID"] != nil {
			t.Fatalf("%s must have no primary key or ID", parsed.Table)
		}
		indexes := parsed.ParseIndexes()
		if len(indexes) != 1 {
			t.Fatalf("%s indexes = %v, want one queue index", parsed.Table, indexes)
		}
		for _, index := range indexes {
			if index.Class == "UNIQUE" || len(index.Fields) != 2 ||
				index.Fields[0].DBName != "dataset_id" || index.Fields[1].DBName != "queue_position" {
				t.Fatalf("unexpected queue index: %+v", index)
			}
		}
	}
}

// TestIsDuplicateColumnErrorClassification pins the convergence criteria for
// "the column is already there": the typed duplicate-object SQLSTATEs on the
// lib/pq connection. A bare "already exists" text match is intentionally out —
// unrelated failures phrase themselves that way.
func TestIsDuplicateColumnErrorClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"pq duplicate column", &pq.Error{Code: "42701", Message: `column "x" of relation "t" already exists`}, true},
		{"pq duplicate relation", &pq.Error{Code: "42P07", Message: `relation "uk_tenant_llm" already exists`}, true},
		{"pq duplicate constraint", &pq.Error{Code: "42710", Message: `constraint "c" for relation "t" already exists`}, true},
		{"pq other sqlstate", &pq.Error{Code: "42602", Message: "invalid name syntax"}, false},
		{"wrapped pq duplicate", fmt.Errorf("alter table: %w", &pq.Error{Code: "42701", Message: `column "x" already exists`}), true},
		{"plain already-exists text is not convergence", errors.New("the snapshot already exists"), false},
	}
	for _, tc := range cases {
		if got := isDuplicateColumnError(tc.err); got != tc.want {
			t.Errorf("%s: isDuplicateColumnError = %v, want %v", tc.name, got, tc.want)
		}
	}
}
