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

package service

import (
	"context"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"ragflow/internal/entity"
)

const (
	scopeAllowedKB = "11111111-1111-1111-1111-111111111111"
	scopeVictimKB  = "22222222-2222-2222-2222-222222222222"
)

func mustContainScope(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("expected %q in rewritten SQL:\n%s", want, got)
	}
}

// TestAddKBFilterNeutralizesModelSuppliedKB checks the core invariant: the
// authorized filter is always conjoined, so a model-written kb_id for another
// dataset becomes a contradiction that returns no rows.
func TestAddKBFilterNeutralizesModelSuppliedKB(t *testing.T) {
	sql := "SELECT doc_id, docnm_kwd FROM ragflow_tenant_b WHERE kb_id = '" + scopeVictimKB + "'"
	got, ok := addKBFilter(sql, "elasticsearch", []*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected the statement to be safely scoped, got ok=false")
	}
	mustContainScope(t, got, "kb_id = '"+scopeAllowedKB+"'")
	mustContainScope(t, got, "WHERE (kb_id = '"+scopeVictimKB+"')")
	mustContainScope(t, got, ") AND (kb_id = '"+scopeAllowedKB+"')")
}

// TestAddKBFilterPrecedence checks that an OR in the model's predicate cannot
// escape the injected scope.
func TestAddKBFilterPrecedence(t *testing.T) {
	got, ok := addKBFilter("SELECT doc_id FROM t WHERE title = 'x' OR 1=1", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	mustContainScope(t, got, "WHERE (title = 'x' OR 1=1) AND (kb_id = '"+scopeAllowedKB+"')")
}

// TestAddKBFilterNoWhere checks that a statement without WHERE gets the scope
// inserted before trailing clauses.
func TestAddKBFilterNoWhere(t *testing.T) {
	got, ok := addKBFilter("SELECT doc_id FROM t ORDER BY x", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	mustContainScope(t, got, "WHERE kb_id = '"+scopeAllowedKB+"' ORDER BY x")
}

// TestAddKBFilterTrailingClauses checks the predicate ends before GROUP BY so
// the injected scope does not land inside the grouping clause.
func TestAddKBFilterTrailingClauses(t *testing.T) {
	got, ok := addKBFilter("SELECT doc_id FROM t WHERE x=1 GROUP BY g ORDER BY o LIMIT 5", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	mustContainScope(t, got, "WHERE (x=1) AND (kb_id = '"+scopeAllowedKB+"') GROUP BY g ORDER BY o LIMIT 5")
}

// TestAddKBFilterSubqueryAndCTE checks only the top-level predicate is wrapped.
func TestAddKBFilterSubqueryAndCTE(t *testing.T) {
	got, ok := addKBFilter("SELECT doc_id FROM t WHERE a IN (SELECT b FROM u WHERE c=1)", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	mustContainScope(t, got, "WHERE (a IN (SELECT b FROM u WHERE c=1)) AND (kb_id = '"+scopeAllowedKB+"')")

	got, ok = addKBFilter("WITH x AS (SELECT doc_id FROM t WHERE y=1) SELECT doc_id FROM x WHERE z=2", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	mustContainScope(t, got, "WHERE (z=2) AND (kb_id = '"+scopeAllowedKB+"')")
	mustContainScope(t, got, "(SELECT doc_id FROM t WHERE y=1)")
}

// TestAddKBFilterIgnoresKeywordsInsideLiterals checks a quoted keyword cannot
// be mistaken for the real clause.
func TestAddKBFilterIgnoresKeywordsInsideLiterals(t *testing.T) {
	got, ok := addKBFilter("SELECT doc_id FROM t WHERE title = 'where kb_id ='", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	mustContainScope(t, got, "WHERE (title = 'where kb_id =') AND (kb_id = '"+scopeAllowedKB+"')")

	got, ok = addKBFilter("SELECT doc_id FROM t /* where */ WHERE a=1 -- kb_id =", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	// The line comment stays inside the wrapper and is terminated by a newline
	// so the conjoined filter is not swallowed by it.
	if !strings.Contains(got, "WHERE (a=1 -- kb_id =\n) AND (kb_id = '"+scopeAllowedKB+"')") {
		t.Fatalf("trailing line comment must stay inside the wrapper, got:\n%s", got)
	}
}

// TestAddKBFilterMultiKB checks multiple authorized datasets are ORed inside
// the conjoined filter.
func TestAddKBFilterMultiKB(t *testing.T) {
	got, ok := addKBFilter("SELECT doc_id FROM t WHERE title='x'", "elasticsearch",
		[]*entity.Knowledgebase{{ID: scopeAllowedKB}, {ID: scopeVictimKB}})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	mustContainScope(t, got, "AND ((kb_id = '"+scopeAllowedKB+"' OR kb_id = '"+scopeVictimKB+"'))")
}

// TestAddKBFilterRejectsUnscopableShapes checks fail-closed behavior: shapes
// where the injected predicate cannot cover every arm must be refused.
func TestAddKBFilterRejectsUnscopableShapes(t *testing.T) {
	kbs := []*entity.Knowledgebase{{ID: scopeAllowedKB}}
	for _, sql := range []string{
		"SELECT doc_id FROM t1 UNION SELECT doc_id FROM t2",
		"SELECT doc_id FROM t1 INTERSECT SELECT doc_id FROM t2",
		"SELECT doc_id FROM t1 EXCEPT SELECT doc_id FROM t2",
		"SELECT doc_id FROM t WHERE title = 'unterminated",
		"SELECT doc_id FROM t WHERE a=1 /* unterminated",
		// Unbalanced parentheses would let the predicate escape the wrapping
		// parens: `WHERE (1=1) OR (1=1) AND (...)`, which is true for every row.
		"SELECT doc_id FROM t WHERE 1=1) OR (1=1",
		"SELECT doc_id FROM t WHERE (1=1",
		"SELECT doc_id FROM t WHERE ((a=1)",
	} {
		if got, ok := addKBFilter(sql, "elasticsearch", kbs); ok {
			t.Fatalf("SECURITY: unscopable SQL was accepted: %q -> %q", sql, got)
		}
	}
}

func TestAddKBFilterRejectsAmbiguousBackslashQuotes(t *testing.T) {
	kbs := []*entity.Knowledgebase{{ID: scopeAllowedKB}}
	// The newline ends the server's -- comment. If the scanner mistakes \' for
	// an escaped quote, its wrapper makes the first OR arm unscoped.
	sql := "SELECT doc_id FROM t WHERE a = 'x\\' OR 1=1) OR (1=1 --'\n AND b = 'y'"
	for _, engineName := range []string{"elasticsearch", "opensearch"} {
		if got, ok := addKBFilter(sql, engineName, kbs); ok {
			t.Fatalf("SECURITY: %s accepted ambiguous quote: %q", engineName, got)
		}
	}

	// Standard SQL literals: doubled quotes keep the same boundary, so a valid
	// quoted literal must still scope instead of being refused.
	for _, engineName := range []string{"elasticsearch", "opensearch"} {
		got, ok := addKBFilter("SELECT doc_id FROM t WHERE a = 'x''y'", engineName, kbs)
		if !ok {
			t.Fatalf("%s rejected valid quoted literal: %q", engineName, got)
		}
		mustContainScope(t, got, "AND (kb_id = '"+scopeAllowedKB+"')")
	}
}

// The engine removes backticks after filtering, which can turn a quoted
// identifier into SQL syntax that escapes the added predicate.
func TestAddKBFilterRejectsBackticks(t *testing.T) {
	kbs := []*entity.Knowledgebase{{ID: scopeAllowedKB}}
	for _, engineName := range []string{"elasticsearch", "opensearch"} {
		if got, ok := addKBFilter("SELECT doc_id FROM t WHERE `order by` = 1", engineName, kbs); ok {
			t.Fatalf("%s accepted backticks removed by its engine: %q", engineName, got)
		}
	}
}

func TestAddKBFilterScopesAfterElasticsearchPercentRemoval(t *testing.T) {
	kbs := []*entity.Knowledgebase{{ID: scopeAllowedKB}}
	for _, engineName := range []string{"elasticsearch", "opensearch"} {
		got, ok := addKBFilter("SELECT doc_id FROM t -%- ORDER BY doc_id", engineName, kbs)
		if !ok || !strings.Contains(got, "-- ORDER BY doc_id\nWHERE kb_id = '"+scopeAllowedKB+"'") {
			t.Fatalf("%s line comment did not keep the filter live: %q", engineName, got)
		}
		got, ok = addKBFilter("SELECT doc_id FROM t /%* ORDER BY doc_id *%/", engineName, kbs)
		if !ok || !strings.Contains(got, "/* ORDER BY doc_id */ WHERE kb_id = '"+scopeAllowedKB+"'") {
			t.Fatalf("%s block comment did not keep the filter live: %q", engineName, got)
		}
	}
}

// A nested block comment can keep the added WHERE inside the server's comment
// even though the scanner sees ORDER BY after the inner comment closes. The
// standard scanner dialect has no nested block comments, so every engine
// refuses them.
func TestAddKBFilterRejectsNestedBlockComments(t *testing.T) {
	kbs := []*entity.Knowledgebase{{ID: scopeAllowedKB}}
	sql := "SELECT doc_id FROM t /* outer /* inner */ ORDER BY x */"
	for _, engineName := range []string{"elasticsearch", "opensearch"} {
		if got, ok := addKBFilter(sql, engineName, kbs); ok {
			t.Fatalf("%s accepted nested block comment: %q", engineName, got)
		}
	}
}

// TestAddKBFilterWrapsPredicateAcrossLineComments checks a `--` comment cannot
// cut the predicate in two. Everything from the model's predicate must stay
// inside the wrapper, including any OR that follows on the next line, so the
// authorization filter (ANDed outside) always constrains the whole predicate.
func TestAddKBFilterWrapsPredicateAcrossLineComments(t *testing.T) {
	kbs := []*entity.Knowledgebase{{ID: scopeAllowedKB}}

	// The review bypass: OR after the comment used to escape the wrapper.
	// Wrapped output is `WHERE (1=1 -- note\nOR 1=1) AND (kb_id = 'A')`, so the
	// trailing OR can no longer make the predicate always true.
	got, ok := addKBFilter("SELECT doc_id FROM t WHERE 1=1 -- note\nOR 1=1", "elasticsearch", kbs)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if !strings.Contains(got, "-- note\nOR 1=1) AND (kb_id = '"+scopeAllowedKB+"')") {
		t.Fatalf("OR after the comment escaped the wrapper, got:\n%s", got)
	}

	// No WHERE: a comment before ORDER BY must not swallow the injected filter.
	got, ok = addKBFilter("SELECT doc_id FROM t -- note\nORDER BY x", "elasticsearch", kbs)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if !strings.Contains(got, "WHERE kb_id = '"+scopeAllowedKB+"'") {
		t.Fatalf("filter missing, got:\n%s", got)
	}
	if strings.Index(got, "WHERE kb_id") < strings.Index(got, "-- note") {
		t.Fatalf("filter injected inside the comment, got:\n%s", got)
	}

	// Comment between the predicate and LIMIT: the filter must still apply.
	got, ok = addKBFilter("SELECT doc_id FROM t WHERE 1=1 --\nLIMIT 5", "elasticsearch", kbs)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if !strings.Contains(got, ") AND (kb_id = '"+scopeAllowedKB+"')") {
		t.Fatalf("filter not conjoined after the wrapped predicate, got:\n%s", got)
	}
	if strings.Index(got, scopeAllowedKB) < strings.Index(got, "--") {
		t.Fatalf("filter landed inside the comment, got:\n%s", got)
	}

	// A block comment in the middle of the predicate stays inside the wrapper.
	got, ok = addKBFilter("SELECT doc_id FROM t WHERE a=1 /* x */ OR b=2 GROUP BY g", "elasticsearch", kbs)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if !strings.Contains(got, "WHERE (a=1 /* x */ OR b=2) AND (kb_id = '"+scopeAllowedKB+"') GROUP BY g") {
		t.Fatalf("block comment handling changed, got:\n%s", got)
	}
}

// TestAddKBFilterRejectsInvalidKBID checks a non-UUID id fails closed instead
// of producing an unfiltered query.
func TestAddKBFilterRejectsInvalidKBID(t *testing.T) {
	if got, ok := addKBFilter("SELECT doc_id FROM t", "elasticsearch",
		[]*entity.Knowledgebase{{ID: "kb-private"}}); ok {
		t.Fatalf("SECURITY: invalid kb id accepted: %q", got)
	}
}

// TestAddKBFilterInfinityNoop pins that Infinity keeps relying on its
// per-dataset table name, as before.
func TestAddKBFilterInfinityNoop(t *testing.T) {
	const sql = "SELECT doc_id FROM ragflow_t_kb"
	got, ok := addKBFilter(sql, "infinity", []*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok || got != sql {
		t.Fatalf("infinity must stay a no-op, got %q ok=%v", got, ok)
	}
}

// TestBuildChunkFetchSQLInheritsScope checks the aggregate secondary fetch
// builds on the already-scoped SQL, so it does not re-introduce a
// model-written kb_id. useSQL passes the filtered sqlText here.
func TestBuildChunkFetchSQLInheritsScope(t *testing.T) {
	scoped, ok := addKBFilter(
		"SELECT COUNT(*) FROM ragflow_tenant_a WHERE kb_id = '"+scopeVictimKB+"'",
		"elasticsearch", []*entity.Knowledgebase{{ID: scopeAllowedKB}})
	if !ok {
		t.Fatalf("expected the input to be scoped")
	}
	got, found := buildChunkFetchSQL(scoped, "ragflow_tenant_a", "docnm_kwd", false, "elasticsearch")
	if !found {
		t.Fatalf("expected a secondary fetch SQL")
	}
	mustContainScope(t, got, "kb_id = '"+scopeAllowedKB+"'")
	if !strings.Contains(got, "AND (kb_id = '"+scopeAllowedKB+"')") {
		t.Fatalf("secondary fetch lost the authorized filter:\n%s", got)
	}
}

func TestBuildChunkFetchSQLTopLevelPredicate(t *testing.T) {
	for _, tc := range []struct {
		name, sql, want string
	}{
		{"quoted alias", `SELECT COUNT(*) AS "where 1=1 --", COUNT(*) AS n FROM t WHERE kb_id = 'allowed'`, "select doc_id, docnm_kwd from t where kb_id = 'allowed' limit 20"},
		{"alias without predicate", `SELECT COUNT(*) AS "where 1=1 --", COUNT(*) AS n FROM t`, ""},
		{"nested predicate only", "SELECT COUNT(*) FROM (SELECT * FROM t WHERE x = 1) s", ""},
		{"nested and outer predicates", "SELECT COUNT(*) FROM (SELECT * FROM t WHERE x = 1) s WHERE x = 2", "select doc_id, docnm_kwd from t where x = 2 limit 20"},
		{"keywords in literal", "SELECT COUNT(*) FROM t WHERE title = 'group by order by limit' ORDER BY n", "select doc_id, docnm_kwd from t where title = 'group by order by limit' limit 20"},
		{"multiline predicate", "SELECT COUNT(*) FROM t WHERE x = 1 -- note\n OR x = 2 GROUP BY x HAVING COUNT(*) > 1", "select doc_id, docnm_kwd from t where x = 1 -- note\n OR x = 2 limit 20"},
		{"trailing comment", "SELECT COUNT(*) FROM t WHERE x = 1 -- note", "select doc_id, docnm_kwd from t where x = 1 -- note\nlimit 20"},
		{"having and offset", "SELECT COUNT(*) FROM t WHERE x = 1 GROUP BY x HAVING COUNT(*) > 1 OFFSET 5", "select doc_id, docnm_kwd from t where x = 1 limit 20"},
		{"unterminated literal", "SELECT COUNT(*) FROM t WHERE title = 'open", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := buildChunkFetchSQL(tc.sql, "t", "docnm_kwd", false, "elasticsearch")
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("buildChunkFetchSQL() = %q, %v; want %q, %v", got, ok, tc.want, tc.want != "")
			}
		})
	}
}

func TestAggregateReferencesStayInAuthorizedKB(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(1)
	if err := db.Exec("CREATE TABLE t (doc_id TEXT, docnm_kwd TEXT, kb_id TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO t VALUES (?, ?, ?), (?, ?, ?)",
		"allowed-doc", "Allowed", scopeAllowedKB, "victim-doc", "Victim", scopeVictimKB).Error; err != nil {
		t.Fatal(err)
	}
	docEngine := &sqlFakeEngine{
		engineType: "elasticsearch",
		runSQL: func(ctx context.Context, sqlText string) ([]map[string]interface{}, error) {
			var rows []map[string]interface{}
			err := db.WithContext(ctx).Raw(sqlText).Scan(&rows).Error
			return rows, err
		},
	}
	s := &ChatPipelineService{}
	kbs := []*entity.Knowledgebase{{ID: scopeAllowedKB}}
	t.Run("quoted alias in aggregate answer", func(t *testing.T) {
		scoped, ok := addKBFilter(`SELECT COUNT(*) AS "where 1=1 --", COUNT(*) AS n FROM t`, "elasticsearch", kbs)
		if !ok {
			t.Fatal("aggregate query could not be scoped")
		}
		rows, err := docEngine.RunSQL(t.Context(), scoped, "json")
		if err != nil {
			t.Fatal(err)
		}
		_, ref := s.buildSQLReference(t.Context(), docEngine, "t", scoped, rows, "", "elasticsearch", kbs, nil, true)
		chunks, _ := ref["chunks"].([]map[string]interface{})
		if len(chunks) != 1 || chunks[0]["document_id"] != "allowed-doc" {
			t.Fatalf("references = %#v, want only allowed-doc", ref)
		}
	})
	t.Run("secondary query reapplies scope", func(t *testing.T) {
		chunks, _ := s.fetchAggregateChunks(t.Context(), docEngine, "t", "SELECT COUNT(*) FROM t WHERE 1=1", "docnm_kwd", []string{scopeAllowedKB})
		if len(chunks) != 1 || chunks[0]["doc_id"] != "allowed-doc" {
			t.Fatalf("chunks = %#v, want only allowed-doc", chunks)
		}
	})
	t.Run("multi KB secondary query", func(t *testing.T) {
		chunks, _ := s.fetchAggregateChunks(t.Context(), docEngine, "t", "SELECT COUNT(*) FROM t WHERE doc_id = 'allowed-doc'", "docnm_kwd", []string{scopeAllowedKB, scopeVictimKB})
		if len(chunks) != 1 || chunks[0]["doc_id"] != "allowed-doc" || chunks[0]["kb_id"] != scopeAllowedKB {
			t.Fatalf("chunks = %#v, want allowed-doc with its KB", chunks)
		}
	})
	for _, kbIDs := range [][]string{nil, {"invalid"}} {
		t.Run("unscopable query skips execution", func(t *testing.T) {
			var calls []string
			docEngine := &sqlFakeEngine{engineType: "elasticsearch", sqlCalls: &calls}
			kbs := make([]*entity.Knowledgebase, len(kbIDs))
			for i, id := range kbIDs {
				kbs[i] = &entity.Knowledgebase{ID: id}
			}
			answer, ref := s.buildSQLReference(t.Context(), docEngine, "t", "SELECT COUNT(*) AS n, 'total' AS label FROM t WHERE 1=1",
				[]map[string]interface{}{{"n": 42, "label": "total"}}, "", "elasticsearch", kbs, nil, true)
			chunks, _ := ref["chunks"].([]map[string]interface{})
			if len(calls) != 0 || len(chunks) != 0 || !strings.Contains(answer, "42") {
				t.Fatalf("calls = %v, answer = %q, references = %#v; want aggregate answer without secondary execution", calls, answer, ref)
			}
		})
	}
}

func TestBuildChunkFetchSQLDialect(t *testing.T) {
	for _, tc := range []struct {
		engineName, sql, want string
	}{
		{"infinity", "SELECT COUNT(*) FROM t WHERE x = 1", "select doc_id, docnm from t where x = 1 limit 20"},
	} {
		t.Run(tc.engineName, func(t *testing.T) {
			expectedCol := expectedDocNameColumn(tc.engineName)
			got, ok := buildChunkFetchSQL(tc.sql, "t", expectedCol, false, tc.engineName)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("buildChunkFetchSQL() = %q, %v; want %q, %v", got, ok, tc.want, tc.want != "")
			}
		})
	}
}
