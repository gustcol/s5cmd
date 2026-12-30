package log

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	t.Parallel()

	RegisterSecret("registered/secret+value", "short")

	testcases := []struct {
		in    string
		leaks []string
		keeps []string
	}{
		{
			in:    `Get "https://h/k?X-Amz-Credential=id%2Fdate&X-Amz-Security-Token=tok123&X-Amz-Signature=sig456&partNumber=2": refused`,
			leaks: []string{"id%2Fdate", "tok123", "sig456"},
			keeps: []string{"partNumber=2", "refused", "https://h/k"},
		},
		{
			in:    "AWS4-HMAC-SHA256 Credential=abc/20260101, SignedHeaders=host, Signature=def",
			leaks: []string{"abc/2026", "def"},
			keeps: []string{"SignedHeaders=host"},
		},
		{
			in:    "x-amz-security-token: tokvalue\nAuthorization: Bearer xyz",
			leaks: []string{"tokvalue", "xyz"},
		},
		{
			in:    `body {"AccessKeyId":"k1","SecretAccessKey": "s1", "SessionToken":"t1"}`,
			leaks: []string{`"k1"`, `"s1"`, `"t1"`},
		},
		{
			// made up, and in two parts so that secret scanners do not report it
			in:    "key ASIA" + "ABCDEFGHIJKLMNOP via http://user:password@proxy:3128",
			leaks: []string{"ASIA" + "ABCDEFGHIJKLMNOP", "password"},
			keeps: []string{"proxy:3128"},
		},
		{
			in:    "got registered/secret+value and registered%2Fsecret%2Bvalue, short",
			leaks: []string{"registered/secret", "registered%2F"},
			keeps: []string{"short"},
		},
		{
			in:    "SerializationError: failed, status code: 403 00000000 3c 68 74 6d |<html AKID| 00000010 41 |A|",
			leaks: []string{"3c 68", "AKID"},
			keeps: []string{"status code: 403"},
		},
		{
			in:    "ProcessProviderParseError: parse failed of credential_process output: whatever-secret\ncaused by: x",
			leaks: []string{"whatever-secret"},
			keeps: []string{"ProcessProviderParseError"},
		},
	}

	for _, tc := range testcases {
		got := Redact(tc.in)
		for _, leak := range tc.leaks {
			if strings.Contains(got, leak) {
				t.Errorf("%q still in %q", leak, got)
			}
		}
		for _, keep := range tc.keeps {
			if !strings.Contains(got, keep) {
				t.Errorf("%q lost from %q", keep, got)
			}
		}
	}
}
