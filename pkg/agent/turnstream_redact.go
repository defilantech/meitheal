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

package agent

import (
	"regexp"

	"github.com/defilantech/meitheal/pkg/agent/oai"
)

const redactedTokenPlaceholder = "[REDACTED]"

var secretPatterns = []*regexp.Regexp{
	// GitHub personal access, installation, OAuth, and fine-grained tokens.
	regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
	// Authorization: Bearer <token> headers or standalone Bearer tokens in logs.
	regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[A-Za-z0-9._\-+/=]{8,}`),
	// Basic/token credentials embedded in HTTPS/HTTP URLs (e.g. git clone URLs).
	regexp.MustCompile(`(https?://[^/\s:@]+:)[^@\s/]+(@)`),
	// Common cloud/LLM API key prefixes (OpenAI/Anthropic/Google/AWS).
	regexp.MustCompile(`\b(?:sk-(?:proj-|ant-)?[A-Za-z0-9_\-]{20,}|AIza[0-9A-Za-z_\-]{30,}|AKIA[0-9A-Z]{16})\b`),
}

// RedactSecrets scrubs common credential patterns from text before it is
// broadcast on the live TurnStream or rendered in the Command Center.
func RedactSecrets(s string) string {
	if s == "" {
		return s
	}
	out := s
	for _, re := range secretPatterns {
		switch re.NumSubexp() {
		case 1:
			out = re.ReplaceAllString(out, "${1}"+redactedTokenPlaceholder)
		case 2:
			out = re.ReplaceAllString(out, "${1}"+redactedTokenPlaceholder+"${2}")
		default:
			out = re.ReplaceAllString(out, redactedTokenPlaceholder)
		}
	}
	return out
}

// redactMessages returns a deep copy of msgs with secrets scrubbed from
// message text, reasoning traces, and tool call arguments.
func redactMessages(msgs []oai.Message) []oai.Message {
	if len(msgs) == 0 {
		return nil
	}
	cp := make([]oai.Message, len(msgs))
	for i, m := range msgs {
		m.Content = RedactSecrets(m.Content)
		m.ReasoningContent = RedactSecrets(m.ReasoningContent)
		if len(m.ToolCalls) > 0 {
			tcs := make([]oai.ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				tc.Function.Arguments = RedactSecrets(tc.Function.Arguments)
				tcs[j] = tc
			}
			m.ToolCalls = tcs
		}
		if len(m.Parts) > 0 {
			parts := make([]oai.ContentPart, len(m.Parts))
			for j, p := range m.Parts {
				p.Text = RedactSecrets(p.Text)
				parts[j] = p
			}
			m.Parts = parts
		}
		cp[i] = m
	}
	return cp
}
