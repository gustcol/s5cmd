package storage

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/s3"
)

const s3Host = "s3.other-provider.test"

type seenRequest struct{ host, path, all string }

// recorder answers every request in the process, so nothing reaches the network.
type recorder struct {
	sync.Mutex
	seen []seenRequest
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	r.Lock()
	r.seen = append(r.seen, seenRequest{req.URL.Host, req.URL.Path, fmt.Sprint(req.URL.String(), req.Header, string(body))})
	r.Unlock()

	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	status, out := 200, ""
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/" && !strings.Contains(req.URL.RawQuery, "Action"):
		out = "<ListAllMyBucketsResult></ListAllMyBucketsResult>"
	case strings.HasSuffix(req.URL.Path, "/token"):
		out = `{"accessToken":"NEW-ACCESS","expiresIn":3600,"refreshToken":"NEW-REFRESH","tokenType":"Bearer"}`
	case strings.HasSuffix(req.URL.Path, "/federation/credentials"):
		out = fmt.Sprintf(`{"roleCredentials":{"accessKeyId":"AKSSO","secretAccessKey":"sk","sessionToken":"st","expiration":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	default:
		action := "AssumeRole"
		if strings.Contains(string(body), "WithWebIdentity") {
			action = "AssumeRoleWithWebIdentity"
		}
		out = fmt.Sprintf("<%[1]sResponse><%[1]sResult><Credentials><AccessKeyId>AKSTS</AccessKeyId><SecretAccessKey>sk</SecretAccessKey><SessionToken>st</SessionToken><Expiration>%[2]s</Expiration></Credentials></%[1]sResult></%[1]sResponse>", action, exp)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(out)), Request: req}, nil
}

func cacheName(key string) string {
	sum := sha1.Sum([]byte(key))
	return hex.EncodeToString(sum[:]) + ".json"
}

const loginConfig = `
[profile sso]
sso_start_url = https://example.awsapps.test/start
sso_region = eu-west-1
sso_account_id = 111111111111
sso_role_name = dev

[sso-session live]
sso_start_url = https://live.awsapps.test/start
sso_region = eu-west-1

[sso-session old]
sso_start_url = https://old.awsapps.test/start
sso_region = eu-west-1

[profile session]
sso_session = live
sso_account_id = 111111111111
sso_role_name = dev

[profile refresh]
sso_session = old
sso_account_id = 111111111111
sso_role_name = dev

[profile base]
aws_access_key_id = AKBASE
aws_secret_access_key = basesecret

[profile role]
role_arn = arn:aws:iam::111111111111:role/a
source_profile = base

[profile chain]
role_arn = arn:aws:iam::111111111111:role/b
source_profile = role

[profile proc]
credential_process = %[3]s %[2]s

[profile procrole]
role_arn = arn:aws:iam::111111111111:role/d
source_profile = proc

[profile web]
role_arn = arn:aws:iam::111111111111:role/e
web_identity_token_file = %[1]s
`

func TestLoginRequestsDoNotGoToTheS3Endpoint(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		// secrets must reach a login service and never the S3 endpoint.
		secrets []string
	}{
		{name: "sso", env: map[string]string{"AWS_PROFILE": "sso"}, secrets: []string{"LEGACY-BEARER"}},
		{name: "sso session", env: map[string]string{"AWS_PROFILE": "session"}, secrets: []string{"SESSION-BEARER"}},
		{name: "sso refresh", env: map[string]string{"AWS_PROFILE": "refresh"}, secrets: []string{"OLD-REFRESH", "CLIENT-SECRET"}},
		{name: "web identity from the environment", env: map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": "TOKEN", "AWS_ROLE_ARN": "arn:aws:iam::111111111111:role/e"}, secrets: []string{"WEB-TOKEN"}},
		{name: "web identity from a profile", env: map[string]string{"AWS_PROFILE": "web"}, secrets: []string{"WEB-TOKEN"}},
		{name: "assume role", env: map[string]string{"AWS_PROFILE": "role"}, secrets: []string{"AKBASE"}},
		{name: "role chain", env: map[string]string{"AWS_PROFILE": "chain"}, secrets: []string{"AKBASE"}},
		{name: "role from credential_process", env: map[string]string{"AWS_PROFILE": "procrole"}, secrets: []string{"AKPROC"}},
	}

	for _, override := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s/override=%v", tc.name, override), func(t *testing.T) {
				home := t.TempDir()
				token := filepath.Join(home, "token")
				write := func(path, body string) {
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				write(token, "WEB-TOKEN")
				// cmd.exe splits an argument at "=", which the test's own
				// temporary directory has in its name.
				procDir, err := os.MkdirTemp("", "proc")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.RemoveAll(procDir) })
				proc := filepath.Join(procDir, "proc.json")
				printFile := "/bin/cat"
				if runtime.GOOS == "windows" {
					printFile = "type"
				}
				write(proc, `{"Version":1,"AccessKeyId":"AKPROC","SecretAccessKey":"procsecret"}`)
				write(filepath.Join(home, ".aws", "config"), fmt.Sprintf(loginConfig, token, proc, printFile))
				cache := filepath.Join(home, ".aws", "sso", "cache")
				later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
				past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
				write(filepath.Join(cache, cacheName("https://example.awsapps.test/start")), fmt.Sprintf(`{"accessToken":"LEGACY-BEARER","expiresAt":%q}`, later))
				write(filepath.Join(cache, cacheName("live")), fmt.Sprintf(`{"accessToken":"SESSION-BEARER","expiresAt":%q}`, later))
				write(filepath.Join(cache, cacheName("old")), fmt.Sprintf(`{"accessToken":"STALE","expiresAt":%q,"refreshToken":"OLD-REFRESH","clientId":"CLIENT-ID","clientSecret":"CLIENT-SECRET","registrationExpiresAt":%q}`, past, later))

				for _, name := range []string{
					"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_SESSION_TOKEN",
					"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_SDK_LOAD_CONFIG", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
					"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_STS", "AWS_ENDPOINT_URL_SSO", "AWS_ENDPOINT_URL_SSO_OIDC", "AWS_CA_BUNDLE",
				} {
					t.Setenv(name, "")
				}
				t.Setenv("HOME", home)
				// the SDK looks for the home directory here on Windows.
				t.Setenv("USERPROFILE", home)
				t.Setenv("AWS_REGION", "eu-central-1")
				for k, v := range tc.env {
					if v == "TOKEN" {
						v = token
					}
					t.Setenv(k, v)
				}
				if override {
					t.Setenv("AWS_ENDPOINT_URL_STS", "https://sts.mine.test")
					t.Setenv("AWS_ENDPOINT_URL_SSO", "https://sso.mine.test")
					t.Setenv("AWS_ENDPOINT_URL_SSO_OIDC", "https://oidc.mine.test")
				}

				rec := &recorder{}
				old := http.DefaultClient.Transport
				http.DefaultClient.Transport = rec
				defer func() { http.DefaultClient.Transport = old }()

				cache0 := &SessionCache{sessions: map[Options]*session.Session{}}
				sess, err := cache0.newSession(context.Background(), Options{Endpoint: "https://" + s3Host, region: "eu-central-1", bucket: tc.name})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s3.New(sess, aws.NewConfig().WithMaxRetries(0)).ListBuckets(&s3.ListBucketsInput{}); err != nil {
					t.Fatal(err)
				}

				reachedS3 := false
				sent := map[string]bool{}
				for _, r := range rec.seen {
					if r.host == s3Host {
						reachedS3 = true
						if r.path != "/" {
							t.Errorf("login request sent to the S3 endpoint: %s", r.path)
						}
					}
					login := strings.HasSuffix(r.host, ".amazonaws.com")
					if override {
						login = strings.HasSuffix(r.host, ".mine.test")
					}
					if r.host != s3Host && !login {
						t.Errorf("login request sent to %s", r.host)
					}
					for _, secret := range tc.secrets {
						if !strings.Contains(r.all, secret) {
							continue
						}
						// a signed request carries the key ID, never the key.
						if r.host == s3Host {
							t.Errorf("%s reached the S3 endpoint", secret)
						}
						sent[secret] = true
					}
				}
				if !reachedS3 {
					t.Error("no request reached the S3 endpoint")
				}
				for _, secret := range tc.secrets {
					if !sent[secret] {
						t.Errorf("%s was never used, the case proves nothing", secret)
					}
				}
			})
		}
	}
}
