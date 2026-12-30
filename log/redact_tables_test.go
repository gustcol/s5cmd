package log

import (
	"strings"
	"testing"
)

// one fake value for every place a secret can be in what the SDK logs or
// returns. No value is registered, so each has to be found by its place.
func TestRedactEveryPlaceOfASecret(t *testing.T) {
	t.Parallel()

	const fake = "FAKEvalue0123456789abcdef"
	dump := func(header string) string {
		return "DEBUG: Request s3/GetObject Details:\n---[ REQUEST ]---\nGET /bucket/key HTTP/1.1\r\nHost: h\r\n" + header + ": " + fake + "\r\nAccept: */*\r\n"
	}

	testcases := map[string]string{
		"authorization":               dump("Authorization"),
		"container credentials token": dump("Authorization"),
		"proxy authorization":         dump("Proxy-Authorization"),
		"session token header":        dump("X-Amz-Security-Token"),
		"SSO token":                   dump("X-Amz-Sso_bearer_token"),
		"metadata service token":      dump("X-Aws-Ec2-Metadata-Token"),
		"SSE-C key":                   dump("X-Amz-Server-Side-Encryption-Customer-Key"),
		"SSE-C key digest":            dump("X-Amz-Server-Side-Encryption-Customer-Key-Md5"),
		"SSE-C copy source key":       dump("X-Amz-Copy-Source-Server-Side-Encryption-Customer-Key"),
		"cookie":                      dump("Cookie"),
		"set cookie":                  dump("Set-Cookie"),
		"SigV4 credential":            "denied AWS4-HMAC-SHA256 Credential=" + fake + ", SignedHeaders=host",
		"SigV4 signature":             "denied SignedHeaders=host;x-amz-date, Signature=" + fake,
		"SigV2":                       "denied AWS AKIDAKIDAKIDAKID:" + fake,
		"signed query signature":      `Get "https://h/k?X-Amz-Signature=` + fake + `": EOF`,
		"signed query credential":     `Get "https://h/k?a=1&X-Amz-Credential=` + fake + `": EOF`,
		"signed query token":          "DEBUG: GET host=h path=/b/k query=X-Amz-Security-Token=" + fake + " status=200",
		"signed query v2":             "Location: http://h/k?AWSAccessKeyId=x&Signature=" + fake,
		"encoded signed query":        "https://h/k?next=%2Fk%3FX-Amz-Signature%3D" + fake,
		"STS secret key":              "<Credentials><SecretAccessKey>" + fake + "</SecretAccessKey>",
		"STS session token":           "<SessionToken>" + fake + "</SessionToken>",
		"SSO secret key":              `{"roleCredentials":{"secretAccessKey":"` + fake + `"}}`,
		"SSO session token":           `{"roleCredentials":{"sessionToken":"` + fake + `"}}`,
		"container credentials":       `{"Token":"` + fake + `","Expiration":"x"}`,
		"SSO access token":            `{"accessToken":"` + fake + `"}`,
		"SSO refresh token":           `{"refreshToken":"` + fake + `"}`,
		"client secret":               `{"clientSecret":"` + fake + `"}`,
		"web identity token":          "Action=AssumeRoleWithWebIdentity&WebIdentityToken=" + fake + "&Version=1",
		"SAML assertion":              "Action=AssumeRoleWithSAML&SAMLAssertion=" + fake,
		"MFA code":                    "Action=AssumeRole&TokenCode=" + fake,
		"password in a URL":           "proxy http://user:" + fake + "@proxy:3128 refused",
	}

	for name, in := range testcases {
		if got := Redact(in); strings.Contains(got, fake) {
			t.Errorf("%v: still there: %q", name, got)
		}
	}
}

// names that look like what Redact searches for must come out as they are.
func TestRedactKeepsObjectNames(t *testing.T) {
	t.Parallel()

	RegisterSecret("namesecret-value")

	for _, in := range []string{
		"delete s3://bucket/a&signature=abc: the server did not confirm the delete",
		"delete s3://bucket/what?X-Amz-Signature=abc: refused",
		"s3://bucket/authorization:list.txt not found",
		"s3://bucket/AKIAIOSFODNN7EXAMPLE not found",
		"open dir/AKIAIOSFODNN7EXAMPLE/file: no such file or directory",
		"open my signature=1: no such file or directory",
		"s3://bucket/namesecret-value not found",
		"given object s3://bucket/00000000 ab cd| not found",
		"PUT /bucket/a&signature=abc HTTP/1.1",
	} {
		if got := Redact(in); got != in {
			t.Errorf("altered: %q -> %q", in, got)
		}
	}
}
