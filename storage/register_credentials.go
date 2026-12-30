package storage

import (
	"github.com/aws/aws-sdk-go/aws/credentials"
	"github.com/aws/aws-sdk-go/aws/request"

	"github.com/peak/s5cmd/v2/log"
)

// registerCredentials tells the logger which values must never be printed.
func registerCredentials(r *request.Request) {
	if r.Config.Credentials == nil || r.Config.Credentials == credentials.AnonymousCredentials {
		return
	}
	// signing has just retrieved them, so this does not fetch anything.
	if value, err := r.Config.Credentials.Get(); err == nil {
		// the key ID is not a secret, and some setups use the same text for
		// both, as minioadmin does: names would be altered then.
		for _, secret := range []string{value.SecretAccessKey, value.SessionToken} {
			if secret != value.AccessKeyID {
				log.RegisterSecret(secret)
			}
		}
	}
}
