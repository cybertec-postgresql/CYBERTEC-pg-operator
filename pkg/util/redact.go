package util

import (
	"bytes"
	"encoding/json"
	"regexp"
)

const (
	redacted = "***"

	// names of fields with a secret in the operator configuration, the manifests and the pgBackRest options
	secretFieldNames = `password|passwd|cipher-pass|secret_?access_?key|access_?key_?id|account_?key|api_?key|` +
		`(?:s3|azure|gcs)-key|key-secret|s3-token|credentials`
	quotedValue = `"(?:[^"\\]|\\.)+"`

	lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"
)

var (
	secretField = regexp.MustCompile(`(?i)(?:` + secretFieldNames + `)$`)
	// names of environment variables are free, their values are hidden rather once too often
	secretEnvVar = regexp.MustCompile(`(?i)pass|secret|token|key|credential`)

	// `Spec.Clone.S3SecretAccessKey: "a" != "b"`, the format of Diff
	secretDiff = regexp.MustCompile(`(?s)^([^\s:]*(?:(?i:` + secretFieldNames + `)|\.Value|\.Key)): .* != .*$`)
	// the complete manifest is in one value
	lastApplied = regexp.MustCompile(`(?m)(last-applied-configuration"?\]?:\s?).*$`)
	// `+   value: abc,`, a changed environment variable or key of a repository. The name is in another line.
	valueLine = regexp.MustCompile(`(?m)^(\s*[+-]?\s*"?(?:value|key)"?:\s*)[^\s,"].*$|^(\s*[+-]?\s*"?(?:value|key)"?:\s*)` + quotedValue)
	// `"password": "abc"`, `password: abc` and `Password:"abc"`
	secretInText = regexp.MustCompile(`((?i:` + secretFieldNames + `)\\?"?\s*:\s*)(?:&?` + quotedValue + `|\\"[^"]+"|[^\s,"{}&]+)`)
	// `{Name:"PGPASSWORD", Value:"abc"}`
	structValue = regexp.MustCompile(`(\b(?:Value|Key):\s*)` + quotedValue)
)

// RedactSecrets returns the JSON representation of the object as generic value with all secrets replaced. The object
// itself is not changed.
func RedactSecrets(obj interface{}) (interface{}, error) {
	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	var result interface{}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return nil, err
	}
	return redactValue(result), nil
}

// RedactSecretsInText replaces the secrets in logs, diffs and marshalled objects
func RedactSecretsInText(text string) string {
	text = secretDiff.ReplaceAllString(text, "${1}: "+redacted+" != "+redacted)
	text = lastApplied.ReplaceAllString(text, "${1}"+redacted)
	text = valueLine.ReplaceAllString(text, `${1}${2}"`+redacted+`"`)
	text = secretInText.ReplaceAllString(text, `${1}"`+redacted+`"`)
	return structValue.ReplaceAllString(text, `${1}"`+redacted+`"`)
}

func redactValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case string:
		return RedactSecretsInText(typed)
	case []interface{}:
		for i := range typed {
			typed[i] = redactValue(typed[i])
		}
	case map[string]interface{}:
		envVar, _ := typed["name"].(string)
		_, isRepo := typed["storage"]
		for key, field := range typed {
			text, isText := field.(string)
			if !isText {
				typed[key] = redactValue(field)
				continue
			}
			isSecret := secretField.MatchString(key) ||
				key == lastAppliedAnnotation ||
				key == "value" && secretEnvVar.MatchString(envVar) ||
				key == "key" && isRepo // of a pgBackRest repository
			if isSecret && text != "" {
				typed[key] = redacted
			} else {
				typed[key] = redactValue(field)
			}
		}
	}
	return value
}
