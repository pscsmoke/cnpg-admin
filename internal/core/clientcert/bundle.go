package clientcert

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Bundle is what a client needs to log in with a certificate: the key, the
// certificate, the CA that signed the server certificate, and where to
// connect. It holds a private key, so interfaces show it only on request
// and the web writes each read to the audit log.
type Bundle struct {
	Cert
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	TLSCert   string `json:"tlsCrt"`
	TLSKey    string `json:"tlsKey"`
	// CACert is the server CA, for sslrootcert.
	CACert string `json:"caCrt"`
	// Host is the read-write Service's in-cluster DNS name.
	Host     string `json:"host"`
	Port     string `json:"port"`
	Database string `json:"dbname"`
	// Conninfo is a libpq connection string that uses files named
	// tls.crt, tls.key and ca.crt in the current directory.
	Conninfo string `json:"conninfo"`
}

// GetBundle reads a client certificate's Secret, refusing any Secret that
// does not hold a certificate signed by the cluster's client CA.
func GetBundle(ctx context.Context, c client.Reader, ns, cluster, secret string, now time.Time) (*Bundle, error) {
	_, cert, err := find(ctx, c, ns, cluster, secret, now)
	if err != nil {
		return nil, err
	}
	cl, err := getCluster(ctx, c, ns, cluster)
	if err != nil {
		return nil, err
	}
	var s corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: secret}, &s); err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", secret, err)
	}
	serverCA, err := readServerCA(ctx, c, cl)
	if err != nil {
		return nil, err
	}
	svc := cl.Name + "-rw"
	if cl.Status.WriteService != "" {
		svc = cl.Status.WriteService
	}
	db := "app"
	if b := cl.Spec.Bootstrap; b != nil && b.InitDB != nil && b.InitDB.Database != "" {
		db = b.InitDB.Database
	}
	b := &Bundle{
		Cert: *cert, Namespace: ns, Cluster: cluster,
		TLSCert: string(s.Data[keyTLSCert]), TLSKey: string(s.Data[keyTLSKey]), CACert: string(serverCA),
		Host: svc + "." + ns + ".svc", Port: "5432", Database: db,
	}
	b.Conninfo = fmt.Sprintf("host=%s port=%s dbname=%s user=%s sslmode=verify-full sslrootcert=ca.crt sslcert=tls.crt sslkey=tls.key",
		b.Host, b.Port, b.Database, conninfoValue(cert.User))
	return b, nil
}

// conninfoValue quotes a libpq connection-string value when it needs it.
func conninfoValue(v string) string {
	plain := v != ""
	for _, r := range v {
		if r == ' ' || r == '\'' || r == '\\' || r == '=' {
			plain = false
		}
	}
	if plain {
		return v
	}
	out := []rune{'\''}
	for _, r := range v {
		if r == '\'' || r == '\\' {
			out = append(out, '\\')
		}
		out = append(out, r)
	}
	return string(append(out, '\''))
}
