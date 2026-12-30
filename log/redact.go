package log

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Errors from the SDK and the HTTP client can repeat what was sent: headers,
// URLs with signed queries, response bodies, the output of a
// credential_process. The text of errors, debug and trace messages goes through
// Redact before it is printed.
//
// Object names are never altered: results are not redacted at all, commands are
// left as they are, and names written as s3:// URLs inside a message are set
// aside while it is redacted.

const redacted = "REDACTED"

// minSecretLen keeps short test or placeholder values from being replaced all
// over a message.
const minSecretLen = 8

var secrets = struct {
	sync.RWMutex
	values map[string]struct{}
}{values: map[string]struct{}{}}

// RegisterSecret adds values, such as a secret key or a session token in use,
// that must not be printed wherever they show up. Access key IDs are not
// secrets and must not be given: they can be part of object names.
func RegisterSecret(values ...string) {
	for _, value := range values {
		if len(value) < minSecretLen {
			continue
		}
		secrets.RLock()
		_, known := secrets.values[value]
		secrets.RUnlock()
		if !known {
			secrets.Lock()
			secrets.values[value] = struct{}{}
			secrets.Unlock()
		}
	}
}

// headers that carry a secret, as the SDK dumps them.
const secretHeaders = `authorization|proxy-authorization|cookie|set-cookie|` +
	`x-amz-security-token|x-amz-sso_bearer_token|x-aws-ec2-metadata-token|` +
	`x-amz-server-side-encryption-customer-key(?:-md5)?|` +
	`x-amz-copy-source-server-side-encryption-customer-key(?:-md5)?`

// fields of XML, JSON and form bodies that carry a secret.
const (
	secretFields = `secretaccesskey|sessiontoken|accesskeyid|token|accesstoken|refreshtoken|idtoken|clientsecret|secretkey|webidentitytoken`
	secretForm   = `WebIdentityToken|SAMLAssertion|TokenCode|client_secret|refresh_token`
)

var (
	// names written as URLs, which are kept as they are.
	objectName = regexp.MustCompile(`s3://[^\s"'\\]*`)

	// what follows these is raw data: the hex dump that the SDK makes of a
	// response it cannot read, and output of a credential_process.
	rawData = regexp.MustCompile(`(?s)(\b00000000 +(?:[0-9a-f]{2} +){1,}[^|]{0,200}\||parse failed of credential_process output:).*`)

	// parts of a message that are URLs or queries. Only in these are query
	// parameters looked for, a key may well be called "a&signature=b".
	urlText    = regexp.MustCompile(`(?i)(?:https?://|\bquery=|\bLocation: |\b(?:GET|PUT|POST|HEAD|DELETE) /)[^\s"'<>\\]*`)
	queryParam = regexp.MustCompile(`(?i)([?&]|%3F|%26|^query=)(x-amz-signature|x-amz-credential|x-amz-security-token|awsaccesskeyid|signature)(=|%3D)[^&)\]]+`)

	redactions = []struct {
		pattern     *regexp.Regexp
		replacement string
	}{
		// header lines of a dumped request or response. Only at the start of
		// a line, where no object name can be.
		{regexp.MustCompile(`(?im)^(` + secretHeaders + `)(: *)[^\r\n]+`), "${1}${2}" + redacted},
		// a signature repeated outside of its header
		{regexp.MustCompile(`(AWS4-HMAC-SHA256\s+Credential=)[^,\s]+`), "${1}" + redacted},
		{regexp.MustCompile(`(SignedHeaders=[^,\s]+,\s*Signature=)[0-9A-Za-z]+`), "${1}" + redacted},
		{regexp.MustCompile(`\b(AWS )[A-Z0-9]{16,}:[A-Za-z0-9+/]{20,}=*`), "${1}" + redacted},
		// bodies with credentials
		{regexp.MustCompile(`(?i)<(` + secretFields + `)>[^<]+`), "<${1}>" + redacted},
		{regexp.MustCompile(`(?i)"(` + secretFields + `)"(\s*:\s*)"[^"]*"`), `"${1}"${2}"` + redacted + `"`},
		{regexp.MustCompile(`(?m)(^|&)(` + secretForm + `)=[^&\s]+`), "${1}${2}=" + redacted},
		// access key IDs that stand on their own, not inside a path or name
		{regexp.MustCompile(`(^|[^/A-Za-z0-9._-])(?:AKIA|ASIA)[A-Z0-9]{16}($|[^/A-Za-z0-9._-])`), "${1}" + redacted + "${2}"},
		// passwords in URLs
		{regexp.MustCompile(`(https?://)[^/\s"'@]+:[^/\s"'@]+@`), "${1}" + redacted + "@"},
	}
)

// Redact removes credentials from the text of an error or of a trace. It must
// not be used on object names or on results.
func Redact(message string) string {
	var names []string
	message = objectName.ReplaceAllStringFunc(message, func(name string) string {
		names = append(names, name)
		return "\x00" + strconv.Itoa(len(names)-1) + "\x00"
	})

	message = rawData.ReplaceAllString(message, "(data omitted)")

	secrets.RLock()
	for value := range secrets.values {
		message = strings.ReplaceAll(message, value, redacted)
		if escaped := url.QueryEscape(value); escaped != value {
			message = strings.ReplaceAll(message, escaped, redacted)
		}
	}
	secrets.RUnlock()

	message = urlText.ReplaceAllStringFunc(message, func(text string) string {
		// without a "?" there is no query, only a path, which is a name
		start := 0
		if !strings.HasPrefix(strings.ToLower(text), "query=") {
			if start = strings.IndexByte(text, '?'); start < 0 {
				return text
			}
		}
		return text[:start] + queryParam.ReplaceAllString(text[start:], "${1}${2}${3}"+redacted)
	})
	for _, r := range redactions {
		message = r.pattern.ReplaceAllString(message, r.replacement)
	}

	for i, name := range names {
		message = strings.Replace(message, "\x00"+strconv.Itoa(i)+"\x00", name, 1)
	}
	return message
}

// redactMessage applies Redact to the messages that carry free text. The
// command of an error is what the user asked for, with the names of the
// objects, and stays as it is.
func redactMessage(message Message) Message {
	switch m := message.(type) {
	case ErrorMessage:
		m.Err = Redact(m.Err)
		return m
	case DebugMessage:
		m.Err = Redact(m.Err)
		return m
	case TraceMessage:
		m.Message = Redact(m.Message)
		return m
	}
	return message
}
