package storage

import (
	"os"

	"github.com/aws/aws-sdk-go/aws/endpoints"
)

// loginEndpointVariables are the standard variables of the newer AWS SDKs for
// the address of each login service. This SDK version does not read them.
var loginEndpointVariables = map[string]string{
	"sts":        "AWS_ENDPOINT_URL_STS",
	"portal.sso": "AWS_ENDPOINT_URL_SSO",
	"oidc":       "AWS_ENDPOINT_URL_SSO_OIDC",
}

// loginResolver returns nil unless one of loginEndpointVariables is set.
func loginResolver() endpoints.Resolver {
	custom := map[string]string{}
	for service, name := range loginEndpointVariables {
		if value := os.Getenv(name); value != "" {
			custom[service] = value
		}
	}
	if len(custom) == 0 {
		return nil
	}

	return endpoints.ResolverFunc(func(service, region string, opts ...func(*endpoints.Options)) (endpoints.ResolvedEndpoint, error) {
		url, ok := custom[service]
		if !ok {
			return endpoints.DefaultResolver().EndpointFor(service, region, opts...)
		}
		if region == "" {
			region = endpoints.UsEast1RegionID
		}
		return endpoints.ResolvedEndpoint{URL: url, SigningRegion: region}, nil
	})
}
