/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	"errors"
	"testing"
)

func TestValidateDecisionAnswer(t *testing.T) {
	tests := []struct {
		name           string
		answer         string
		options        []string
		wantErr        bool
		wantNotOffered bool
	}{
		{
			name:    "exact match in options",
			answer:  "approve",
			options: []string{"approve", "replan-neon", "abort"},
		},
		{
			name:    "trimmed exact match in options",
			answer:  "  approve  ",
			options: []string{"approve", "abort"},
		},
		{
			name:    "free-text allowed when options empty",
			answer:  "use 30s timeout",
			options: nil,
		},
		{
			name:    "decide prefix accepted when decide offered",
			answer:  "decide: keep fail-closed default",
			options: []string{"decide", "drop"},
		},
		{
			name:           "decide prefix rejected when decide not offered",
			answer:         "decide: something",
			options:        []string{"approve", "abort"},
			wantErr:        true,
			wantNotOffered: true,
		},
		{
			name:           "decide prefix with blank text rejected",
			answer:         "decide:   ",
			options:        []string{"decide", "drop"},
			wantErr:        true,
			wantNotOffered: true,
		},
		{
			name:           "unlisted answer rejected",
			answer:         "aproove",
			options:        []string{"approve", "abort"},
			wantErr:        true,
			wantNotOffered: true,
		},
		{
			name:    "blank answer rejected even with empty options",
			answer:  "   ",
			options: nil,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateDecisionAnswer(tc.answer, tc.options)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if tc.wantNotOffered && !errors.Is(err, ErrDecisionAnswerNotOffered) {
				t.Fatalf("expected ErrDecisionAnswerNotOffered, got %v", err)
			}
		})
	}
}
