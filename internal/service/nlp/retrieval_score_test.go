//
//  Copyright 2025 The InfiniFlow Authors. All Rights Reserved.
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

package nlp

import (
	"testing"
)

// TestRerankStandardIncludesQuestionTks pins that RerankStandard picks up the
// question tokens on top of the chunk content.
func TestRerankStandardIncludesQuestionTks(t *testing.T) {
	qb := NewQueryBuilder()
	withQuestions := map[string]interface{}{
		"content_ltks": "alpha",
		"question_tks": "epsilon",
	}
	withoutQuestions := map[string]interface{}{
		"content_ltks": "alpha",
	}

	_, withTsim, _ := RerankStandard(
		[]map[string]interface{}{withQuestions}, nil, nil, "epsilon",
		0.3, 0.7, "content_ltks", qb, nil, "",
	)
	_, withoutTsim, _ := RerankStandard(
		[]map[string]interface{}{withoutQuestions}, nil, nil, "epsilon",
		0.3, 0.7, "content_ltks", qb, nil, "",
	)

	if len(withTsim) != 1 || len(withoutTsim) != 1 {
		t.Fatalf("tsim lengths = %d/%d, want 1/1", len(withTsim), len(withoutTsim))
	}
	if withTsim[0] <= withoutTsim[0] {
		t.Fatalf("question_tks did not increase tsim: with=%v without=%v", withTsim[0], withoutTsim[0])
	}
}
