package storage

import (
	"strings"
	"sync/atomic"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/credentials"
)

// safeCredentials keeps the output of a credential_process out of errors.
func safeCredentials(creds *credentials.Credentials) *credentials.Credentials {
	if creds == nil || creds == credentials.AnonymousCredentials {
		return creds
	}
	return credentials.NewCredentials(&safeProvider{creds: creds})
}

type safeProvider struct {
	creds     *credentials.Credentials
	retrieved atomic.Bool
}

func (p *safeProvider) Retrieve() (credentials.Value, error) {
	return p.RetrieveWithContext(aws.BackgroundContext())
}

func (p *safeProvider) RetrieveWithContext(ctx credentials.Context) (credentials.Value, error) {
	// called again only once the credentials expired, so ask the source again
	// and not for what it has cached.
	if p.retrieved.Load() {
		p.creds.Expire()
	}
	value, err := p.creds.GetWithContext(ctx)
	if err == nil {
		p.retrieved.Store(true)
	}
	// the SDK puts the whole output of the process in this error.
	if err != nil && strings.Contains(err.Error(), "parse failed of credential_process output") {
		err = awserr.New("ProcessProviderParseError",
			"credential_process output could not be parsed, it is not shown because it may contain secrets", nil)
	}
	return value, err
}

func (p *safeProvider) IsExpired() bool { return p.creds.IsExpired() }
