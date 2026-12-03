package perch

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const credentialNames = `(?:api[_-]?key|(?:aws[_-]?)?(?:access[_-]?key[_-]?id|secret[_-]?access[_-]?key|session[_-]?token)|access[_-]?key|access[_-]?token|secret|token|password|(?:proxy[-_])?authorization|x[-_]api[-_]key|x[-_]amz[-_]security[-_]token)`
const escapedCredentialValue = `\\"(?:\\\\(?:\\\\|\\"|[^"\\])|[^"\\])*\\"|\\'(?:\\\\(?:\\\\|\\'|[^'\\])|[^'\\])*\\'`

var keyPattern = regexp.MustCompile(`(?i)\b(` + credentialNames + `)\b(?:\\?["'])?\s*[:=]\s*(` + escapedCredentialValue + `|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|(?:(?:Bearer|Basic)\s+)?[^"'\s,}\\]+)`)
var tokenPattern = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{8,}|(?:AKIA|ASIA)[A-Z0-9]{16})\b`)
var sensitiveField = regexp.MustCompile(`(?i)^` + credentialNames + `$`)

type redaction struct{ secrets []string }

// credentialEnv reports whether the environment variable key holds a
// credential by its name.
func credentialEnv(key string) bool {
	upper := strings.ToUpper(key)
	for _, mark := range []string{"TOKEN", "SECRET", "PASSWORD", "ACCESS_KEY"} {
		if strings.Contains(upper, mark) {
			return true
		}
	}
	return strings.HasSuffix(upper, "_KEY")
}

func redactor(credentialEnvs ...string) func(string) string {
	return redactorWith(nil, credentialEnvs...)
}

// redactorWith also scrubs secrets that are not in the environment.
func redactorWith(secrets []string, credentialEnvs ...string) func(string) string {
	secrets = slices.Clone(secrets)
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if value != "" && (slices.Contains(credentialEnvs, key) || credentialEnv(key)) {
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
		value := match[indices[4]:indices[5]]
		replacement := "[REDACTED]"
		if strings.HasPrefix(value, `\"`) || strings.HasPrefix(value, `\'`) {
			replacement = value[:2] + replacement + value[:2]
		} else if value[0] == '"' || value[0] == '\'' {
			replacement = string(value[0]) + replacement + string(value[0])
		}
		return match[:indices[4]] + replacement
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
