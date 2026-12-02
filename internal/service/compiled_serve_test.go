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

package service

import (
	"context"
	"strings"
	"testing"

	"ragflow/internal/common"
)

func withFetchFn(t *testing.T, fn func(context.Context, string, []string, []string) []compiledRow) {
	t.Helper()
	saved := fetchCompiledProductsFn
	fetchCompiledProductsFn = fn
	t.Cleanup(func() { fetchCompiledProductsFn = saved })
}

func sampleServeChunks() []map[string]interface{} {
	return []map[string]interface{}{
		{"id": "chunkA", "content_with_weight": "raw body for A", "doc_id": "doc1"},
		{"id": "chunkB", "content_with_weight": "raw body for B", "doc_id": "doc1"},
	}
}

func sampleServeProducts() []compiledRow {
	return []compiledRow{
		{id: "p1", kind: "graph", typeName: "person", name: "Harold Peel",
			description: "Former player", docID: "doc1", chunkIDs: []string{"chunkA"}},
		{id: "p2", kind: "graph", typeName: "event", name: "1911 Cup Final",
			description: "Home won", docID: "doc1", chunkIDs: []string{"chunkA", "chunkB"}},
	}
}

// TestCompiledServeRequestShape: the lineage query is pure provenance (B design) —
// it filters by source_chunk_ids and compile_kwd, with NO MatchExprs on the
// compiled text, so query-phrasing drift cannot drop a recalled chunk's product.
func TestCompiledServeRequestShape(t *testing.T) {
	f := buildCompiledFilter([]string{"c1", "c2"}, nil, nil)
	if got, _ := f["exists"].(string); got != "compile_kwd" {
		t.Errorf("filter must require compile_kwd presence, got %v", f["exists"])
	}
	if got, _ := f["source_chunk_ids"].([]string); len(got) != 2 {
		t.Errorf("filter must carry the recalled chunk ids, got %v", f["source_chunk_ids"])
	}
	if _, ok := f["compile_kwd"]; ok {
		t.Errorf("without explicit kinds the filter must not add a compile_kwd terms clause")
	}
	if _, ok := f["entity_type_kwd"]; ok {
		t.Errorf("without explicit types the filter must not add an entity_type_kwd terms clause")
	}

	f2 := buildCompiledFilter([]string{"c1"}, []string{"tree", "graph"}, nil)
	if got, _ := f2["compile_kwd"].([]string); len(got) != 2 {
		t.Errorf("explicit kinds must become a compile_kwd terms clause, got %v", f2["compile_kwd"])
	}

	// Claim rows carry compile_kwd=tree just like tree nodes, so TYPES is the only
	// knob that separates them.
	f3 := buildCompiledFilter([]string{"c1"}, []string{"tree"}, []string{"claim"})
	got, _ := f3["entity_type_kwd"].([]string)
	if len(got) != 1 || got[0] != "claim" {
		t.Errorf("explicit types must become an entity_type_kwd terms clause, got %v", f3["entity_type_kwd"])
	}
}

// TestCompiledServeOffReturnsNil: the off path is a no-op — the caller keeps the
// raw chunks.
func TestCompiledServeOffReturnsNil(t *testing.T) {
	t.Setenv(common.EnvCompiledServe, "off")
	if out := CompiledServeChunks(context.Background(), "tenant", sampleServeChunks(), []string{"kb1"}); out != nil {
		t.Fatalf("off mode must return nil, got %d chunks", len(out))
	}
}

// TestCompiledServeOnlySwapsText: only mode replaces the recalled chunk's
// model-visible text with its compiled products and withholds the raw body.
func TestCompiledServeOnlySwapsText(t *testing.T) {
	t.Setenv(common.EnvCompiledServe, "only")
	withFetchFn(t, func(context.Context, string, []string, []string) []compiledRow { return sampleServeProducts() })
	out := CompiledServeChunks(context.Background(), "tenant", sampleServeChunks(), []string{"kb1"})
	if out == nil || len(out) != 2 {
		t.Fatalf("only mode must return the full chunk list, got %v", out)
	}
	for _, c := range out {
		text, _ := c["content_with_weight"].(string)
		if strings.Contains(text, "raw body") {
			t.Errorf("only mode must not leak the raw chunk body: %q", text)
		}
		if !strings.Contains(text, "<compiled_products ") || !strings.Contains(text, "<product kind=\"graph\"") {
			t.Errorf("only mode must render the compiled products block: %q", text)
		}
	}
}

// TestCompiledServeFirstKeepsRawBody: first mode prepends the compiled products
// and keeps the original chunk text underneath.
func TestCompiledServeFirstKeepsRawBody(t *testing.T) {
	t.Setenv(common.EnvCompiledServe, "first")
	withFetchFn(t, func(context.Context, string, []string, []string) []compiledRow { return sampleServeProducts() })
	out := CompiledServeChunks(context.Background(), "tenant", sampleServeChunks(), []string{"kb1"})
	if out == nil || len(out) != 2 {
		t.Fatalf("first mode must return the full chunk list, got %v", out)
	}
	for _, c := range out {
		text, _ := c["content_with_weight"].(string)
		if !strings.Contains(text, "raw body") {
			t.Errorf("first mode must keep the raw chunk body: %q", text)
		}
		if !strings.Contains(text, "<compiled_products ") {
			t.Errorf("first mode must prepend the compiled products: %q", text)
		}
	}
}

// TestCompiledServeFallsBackToRawChunks: with no compiled product found the
// caller keeps the raw chunks (nil return).
func TestCompiledServeFallsBackToRawChunks(t *testing.T) {
	t.Setenv(common.EnvCompiledServe, "only")
	withFetchFn(t, func(context.Context, string, []string, []string) []compiledRow { return nil })
	if out := CompiledServeChunks(context.Background(), "tenant", sampleServeChunks(), []string{"kb1"}); out != nil {
		t.Fatalf("no products must return nil, got %d chunks", len(out))
	}
}
