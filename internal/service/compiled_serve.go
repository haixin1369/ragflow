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
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"ragflow/internal/agent/runtime"
	"ragflow/internal/common"
	"ragflow/internal/engine"
	enginetypes "ragflow/internal/engine/types"
)

// compiledServeMode selects which corpus text reaches the model after the
// standard retrieval recall: raw chunks (off), compiled products only (only),
// or compiled products with the raw body kept underneath (first).
type csMode int

const (
	csOff csMode = iota
	csOnly
	csFirst
)

func compiledServeMode() csMode {
	switch strings.ToLower(strings.TrimSpace(common.GetEnv(common.EnvCompiledServe))) {
	case "only":
		return csOnly
	case "first":
		return csFirst
	default:
		return csOff
	}
}

func compiledServeTopN() int {
	return envIntDefault(common.EnvCompiledServeTopN, 12)
}

func compiledServeKinds() []string {
	return nonEmptyStrings(strings.Split(common.GetEnv(common.EnvCompiledServeKinds), ","))
}

// compiledServeTypes narrows the served rows to these entity_type_kwd values.
// Empty keeps every type, which is the graph/hypergraph behaviour: those rows
// carry no entity_type_kwd. Setting TYPES=claim is what makes the same arm serve
// claims compiled from the recalled chunk instead of abstract graph products.
func compiledServeTypes() []string {
	return nonEmptyStrings(strings.Split(common.GetEnv(common.EnvCompiledServeTypes), ","))
}

// compiledRow is one knowledge-compiled product derived from a recalled chunk.
type compiledRow struct {
	id          string
	kind        string // compile_kwd (graph/hypergraph/tree/wiki/...)
	typeName    string // payload "type" (person/event/summary/...)
	name        string
	description string
	docID       string
	chunkIDs    []string // source_chunk_ids — the lineage back to raw chunks
	mention     int      // mention_count_int — drives the relevance ordering
}

// fetchCompiledProductsFn is the seam the rendering path calls. It is a package
// var (not a direct call) so tests can substitute an engine-free source; the
// real implementation reads ES/Infinity by source_chunk_ids lineage.
var fetchCompiledProductsFn = fetchCompiledProducts

// buildCompiledFilter is the lineage query: every compiled row whose
// source_chunk_ids contains one of the recalled chunk ids, restricted to rows
// that actually carry compile_kwd (ordinary chunks do not). This is the B design
// — pure provenance linkage, no keyword/text matching on the compiled text.
func buildCompiledFilter(chunkIDs, kinds, types []string) map[string]interface{} {
	f := map[string]interface{}{
		"exists":           "compile_kwd",
		"source_chunk_ids": chunkIDs,
	}
	if len(kinds) > 0 {
		f["compile_kwd"] = kinds
	}
	if len(types) > 0 {
		// Claim rows share compile_kwd=tree with tree nodes; entity_type_kwd is the
		// only field that tells them apart, so claim serving is KINDS=tree +
		// TYPES=claim.
		f["entity_type_kwd"] = types
	}
	return f
}

func fetchCompiledProducts(ctx context.Context, tenantID string, datasetIDs, chunkIDs []string) []compiledRow {
	de := engine.Get()
	if de == nil || len(chunkIDs) == 0 {
		return nil
	}
	start := time.Now()
	res, err := de.Search(ctx, &enginetypes.SearchRequest{
		IndexNames:   []string{indexNameFor(tenantID, "")},
		KbIDs:        datasetIDs,
		SelectFields: []string{"id", "content_with_weight", "source_chunk_ids", "compile_kwd", "doc_id"},
		Filter:       buildCompiledFilter(chunkIDs, compiledServeKinds(), compiledServeTypes()),
		Limit:        compiledServeTopN() * 4, // overscan so a mention_count sort can trim to top-N
		// IncludeUnavailable mirrors the compiled-products probe: a product the
		// pipeline hid should still be showable here, and the junk filter in
		// parseCompiledRow drops rows that carry no usable content.
		IncludeUnavailable: true,
	})
	if err != nil || res == nil {
		common.DebugCtx(ctx, "compiled serve fetch failed",
			zap.Strings("datasets", datasetIDs), zap.Error(err))
		return nil
	}
	rows := make([]compiledRow, 0, len(res.Chunks))
	for _, raw := range res.Chunks {
		if r, ok := parseCompiledRow(raw); ok {
			rows = append(rows, r)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return mentionCountOf(rows[i]) > mentionCountOf(rows[j])
	})
	if len(rows) > compiledServeTopN() {
		rows = rows[:compiledServeTopN()]
	}
	common.InfoCtx(ctx, "compiled serve fetched",
		zap.Int("rows", len(rows)),
		zap.Int("chunks", len(chunkIDs)),
		zap.Duration("latency", time.Since(start)))
	return rows
}

// parseCompiledRow turns one compiled row into a hit, dropping junk: rows whose
// compile_kwd is the "*" placeholder carry no content, and rows whose payload
// yields neither a name nor a description are unusable anchors.
func parseCompiledRow(raw map[string]interface{}) (compiledRow, bool) {
	kind := strings.TrimSpace(fmt.Sprint(raw["compile_kwd"]))
	if kind == "" || kind == "*" {
		return compiledRow{}, false
	}
	payload, ok := decodeJSONObject(contentWithWeightFromRaw(raw))
	if !ok || payload == nil {
		return compiledRow{}, false
	}
	name := strings.TrimSpace(stringFromAny(payload["name"]))
	desc := strings.TrimSpace(stringFromAny(payload["description"]))
	if name == "" && desc == "" {
		return compiledRow{}, false
	}
	if desc == "" {
		desc = name
	}
	return compiledRow{
		id:          fmt.Sprint(raw["id"]),
		kind:        kind,
		typeName:    strings.TrimSpace(stringFromAny(payload["type"])),
		name:        name,
		description: desc,
		docID:       strings.TrimSpace(fmt.Sprint(raw["doc_id"])),
		chunkIDs:    navStringList(raw["source_chunk_ids"]),
		mention:     atoiOrZero(fmt.Sprint(raw["mention_count_int"])),
	}, true
}

func mentionCountOf(r compiledRow) int {
	return r.mention
}

// atoiOrZero parses an engine int field that may arrive as a string; a missing
// or non-numeric value (the common case for rows never stamped with a count) is 0.
func atoiOrZero(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func compileProductText(p compiledRow) string {
	t := p.name
	if p.typeName != "" {
		t = p.typeName + ": " + p.name
	}
	if p.description != "" {
		if t != "" {
			t += " — " + p.description
		} else {
			t = p.description
		}
	}
	return t
}

func chunkIDOf(c map[string]interface{}) string {
	if id, _ := c["id"].(string); id != "" {
		return id
	}
	if id, _ := c["chunk_id"].(string); id != "" {
		return id
	}
	return ""
}

func shallowCopyChunk(c map[string]interface{}) map[string]interface{} {
	nc := make(map[string]interface{}, len(c))
	for k, v := range c {
		nc[k] = v
	}
	return nc
}

func setChunkModelContent(c map[string]interface{}, text string) {
	c["content_with_weight"] = text
	c["content"] = text
}

// renderCompiledProductBlock renders the <compiled_products> block for a set of
// products derived from one chunk.
func renderCompiledProductBlock(prods []compiledRow) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("<compiled_products count=\"%d\">\n", len(prods)))
	for _, p := range prods {
		kind := xmlEscape(p.kind)
		if kind == "" {
			kind = "compiled"
		}
		b.WriteString(fmt.Sprintf("<product kind=\"%s\" doc_id=\"%s\">%s</product>\n",
			kind, xmlEscape(p.docID), xmlEscape(compileProductText(p))))
	}
	b.WriteString("</compiled_products>\n")
	return b.String()
}

// CompiledServeChunks applies compiled-serve to the standard retrieval result
// that the chat pipeline feeds to kbPrompt. It returns the transformed chunk
// list, or nil when compiled-serve is inactive or no product was found for any
// recalled chunk (the caller then keeps the raw chunks). The only mode swaps
// each chunk's model-visible text for its compiled products; the first mode
// prepends the products and keeps the original text so the model can fall back
// to the raw chunk.
func CompiledServeChunks(ctx context.Context, tenantID string, chunks []map[string]interface{}, datasetIDs []string) []map[string]interface{} {
	mode := compiledServeMode()
	if mode == csOff || len(chunks) == 0 {
		return nil
	}
	chunkIDs := make([]string, 0, len(chunks))
	for _, c := range chunks {
		if id := chunkIDOf(c); id != "" {
			chunkIDs = append(chunkIDs, id)
		}
	}
	products := fetchCompiledProductsFn(ctx, tenantID, datasetIDs, chunkIDs)
	if len(products) == 0 {
		common.InfoCtx(ctx, "compiled serve (standard) no products",
			zap.Int("chunks", len(chunkIDs)))
		return nil
	}
	byChunk := map[string][]compiledRow{}
	for _, p := range products {
		for _, cid := range p.chunkIDs {
			byChunk[cid] = append(byChunk[cid], p)
		}
	}
	out := make([]map[string]interface{}, 0, len(chunks))
	served := 0
	for _, c := range chunks {
		id := chunkIDOf(c)
		nc := shallowCopyChunk(c)
		prods := byChunk[id]
		if len(prods) == 0 {
			out = append(out, c)
			continue
		}
		org := ""
		if v, _ := c["content_with_weight"].(string); v != "" {
			org = v
		} else if v, _ := c["content"].(string); v != "" {
			org = v
		}
		block := renderCompiledProductBlock(prods)
		var text string
		if mode == csOnly {
			text = block
		} else {
			text = block + "\n\n" + org
		}
		setChunkModelContent(nc, text)
		out = append(out, nc)
		served++
	}
	common.InfoCtx(ctx, "compiled serve (standard) applied",
		zap.Int("chunks", len(out)), zap.Int("served", served), zap.Int("products", len(products)))
	return out
}

// contentWithWeightFromRaw returns the chunk's content string, preferring
// content_with_weight and falling back to content.
func contentWithWeightFromRaw(raw map[string]interface{}) string {
	if v := runtime.StringFromMap(raw, "content_with_weight"); v != "" {
		return v
	}
	return runtime.StringFromMap(raw, "content")
}

// nonEmptyStrings drops empty/whitespace-only strings, preserving order.
func nonEmptyStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// stringFromAny reads a scalar as a trimmed string, tolerating the numeric
// types engines decode JSON numbers into.
func stringFromAny(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

// navStringList coerces a doc-store column into a string slice: engines return
// []string, []interface{} or a bare string for the same field.
func navStringList(v any) []string {
	switch x := v.(type) {
	case []string:
		var out []string
		for _, s := range x {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		var out []string
		for _, item := range x {
			if s := strings.TrimSpace(stringFromAny(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if s := strings.TrimSpace(x); s != "" {
			return []string{s}
		}
	}
	return nil
}

// indexNameFor resolves the document/structure search index: the tenant's
// default "ragflow_<tenant_id>" unless a tenant overrides index_name.
func indexNameFor(tenantID, configured string) string {
	if configured != "" {
		return configured
	}
	return "ragflow_" + tenantID
}

func decodeJSONObject(s string) (map[string]any, bool) {
	v := firstJSONValue(s)
	m, ok := v.(map[string]any)
	return m, ok
}

// firstJSONValue finds the first JSON object in s (tolerating surrounding prose
// or code fences) and returns it decoded.
func firstJSONValue(s string) any {
	start := strings.Index(s, "{")
	if start < 0 {
		return nil
	}
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			// Inside a string literal a backslash escapes the next byte, so a
			// `\"` must not be read as the closing quote (which would flip the
			// in-string state and corrupt the brace depth - observed with entity
			// descriptions that carry escaped quotes).
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				raw := s[start : i+1]
				var v any
				if err := json.Unmarshal([]byte(raw), &v); err == nil {
					return v
				}
				return nil
			}
		}
	}
	return nil
}

// xmlEscape escapes characters that would break simple XML attribute/element
// values. The output is consumed by the LLM (forgiving parser).
func xmlEscape(s string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		"\"", "&quot;",
		"'", "&apos;",
	)
	return replacer.Replace(s)
}

// envIntDefault reads an integer env var, returning def when unset or
// unparseable, so a typo degrades to the measured default instead of a zero
// ceiling that would serve nothing.
func envIntDefault(name string, def int) int {
	v := strings.TrimSpace(common.GetEnv(name))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}
