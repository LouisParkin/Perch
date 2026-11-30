package perch

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
)

var keyPattern = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?key|secret|token|password|authorization)\b(?:\\?["'])?\s*[:=]\s*(?:\\?["'])?(?:(?:Bearer|Basic)\s+)?([^"'\s,}\\]+)`)
var tokenPattern = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{8,}|(?:AKIA|ASIA)[A-Z0-9]{16})\b`)
var sensitiveField = regexp.MustCompile(`(?i)^(?:api[_-]?key|(?:aws[_-]?)?(?:access[_-]?key[_-]?id|secret[_-]?access[_-]?key|session[_-]?token)|access[_-]?token|secret|token|password|authorization)$`)

type redaction struct{ secrets []string }

func redactor(credentialEnv string) func(string) string {
	var secrets []string
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if value != "" && (key == credentialEnv || strings.Contains(upper, "TOKEN") ||
			strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") ||
			strings.HasSuffix(upper, "_KEY")) {
			secrets = append(secrets, value)
		}
	}
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return redaction{secrets: secrets}.scrub
}

func (r redaction) scrub(text string) string {
	if json.Valid([]byte(text)) {
		var value any
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			panic(err) // json.Valid succeeded on the same immutable bytes.
		}
		value = r.scrubValue(value)
		data, err := json.Marshal(value)
		if err != nil {
			panic(err) // Only JSON-decoded values and replacement strings exist.
		}
		return string(data)
	}
	if strings.Contains(text, "\n") {
		lines := strings.Split(text, "\n")
		for i := range lines {
			lines[i] = r.scrub(lines[i])
		}
		return strings.Join(lines, "\n")
	}
	for _, secret := range r.secrets {
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	text = tokenPattern.ReplaceAllString(text, "[REDACTED]")
	return keyPattern.ReplaceAllStringFunc(text, func(match string) string {
		indices := keyPattern.FindStringSubmatchIndex(match)
		return match[:indices[4]] + "[REDACTED]"
	})
}

func (r redaction) scrubValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, item := range value {
			if sensitiveField.MatchString(key) {
				value[key] = "[REDACTED]"
			} else {
				value[key] = r.scrubValue(item)
			}
		}
		return value
	case []any:
		for i := range value {
			value[i] = r.scrubValue(value[i])
		}
		return value
	case string:
		return r.scrub(value)
	default:
		return value
	}
}
