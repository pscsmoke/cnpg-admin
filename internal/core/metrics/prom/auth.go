package prom

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

// authorizer signs one request.
type authorizer interface {
	authorize(ctx context.Context, r *http.Request) error
}

type authFunc func(ctx context.Context, r *http.Request) error

func (f authFunc) authorize(ctx context.Context, r *http.Request) error { return f(ctx, r) }

// staticAuth is a bearer token or basic auth, read from files at each
// request so rotated tokens are picked up.
func staticAuth(cfg Config) (authorizer, error) {
	if (cfg.BearerToken != "" || cfg.BearerTokenFile != "") && (cfg.Username != "") {
		return nil, errors.New("use either a bearer token or basic auth, not both")
	}
	read := func(value, file string) (string, error) {
		if file == "" {
			return value, nil
		}
		if rest, ok := strings.CutPrefix(file, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			file = filepath.Join(home, rest)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	return authFunc(func(_ context.Context, r *http.Request) error {
		switch {
		case cfg.BearerToken != "" || cfg.BearerTokenFile != "":
			tok, err := read(cfg.BearerToken, cfg.BearerTokenFile)
			if err != nil {
				return err
			}
			r.Header.Set("Authorization", "Bearer "+tok)
		case cfg.Username != "":
			pw, err := read(cfg.Password, cfg.PasswordFile)
			if err != nil {
				return err
			}
			r.SetBasicAuth(cfg.Username, pw)
		}
		return nil
	}), nil
}

// AzureScope is the token audience of Azure Monitor managed Prometheus.
const AzureScope = "https://prometheus.monitor.azure.com/.default"

// azureAuth uses the default Azure credential chain (environment, workload
// identity, managed identity, Azure CLI, Azure Developer CLI). The
// identity needs the Monitoring Data Reader role on the workspace.
func azureAuth() (authorizer, error) {
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, fmt.Errorf("finding Azure credentials: %w", err)
	}
	return tokenAuth(cred), nil
}

func tokenAuth(cred azcore.TokenCredential) authorizer {
	return authFunc(func(ctx context.Context, r *http.Request) error {
		tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{AzureScope}})
		if err != nil {
			return err
		}
		r.Header.Set("Authorization", "Bearer "+tok.Token)
		return nil
	})
}

// emptySHA256 is the payload hash of a request without a body.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// awsAuth signs with SigV4 for service "aps", using the default AWS
// credential chain (environment, shared profiles and SSO, IRSA, EKS pod
// identity, instance roles). The identity needs aps:QueryMetrics.
func awsAuth(ctx context.Context, region string) (authorizer, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading AWS configuration: %w", err)
	}
	return sigv4Auth(cfg.Credentials, region), nil
}

func sigv4Auth(creds aws.CredentialsProvider, region string) authorizer {
	signer := v4.NewSigner()
	return authFunc(func(ctx context.Context, r *http.Request) error {
		c, err := creds.Retrieve(ctx)
		if err != nil {
			return fmt.Errorf("AWS credentials: %w", err)
		}
		return signer.SignHTTP(ctx, c, r, emptySHA256, "aps", region, time.Now())
	})
}
