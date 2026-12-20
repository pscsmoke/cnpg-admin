// Package credentials reads the connection Secrets CNPG keeps for a cluster:
// the application owner's (CLUSTER-app) and, when superuser access is on,
// the postgres superuser's (CLUSTER-superuser). It needs "get" on that
// Secret; Kubernetes RBAC decides who may see it. Passwords are masked
// unless the caller asks to reveal them.
package credentials

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// User picks which credentials to read.
type User string

const (
	App       User = "app"
	Superuser User = "superuser"
)

// ParseUser accepts app (default) or superuser.
func ParseUser(s string) (User, error) {
	switch strings.ToLower(s) {
	case "", "app", "application", "owner":
		return App, nil
	case "superuser", "postgres", "su":
		return Superuser, nil
	}
	return "", fmt.Errorf("user must be app or superuser, not %q", s)
}

// Mask stands in for a hidden password.
const Mask = "********"

// Credentials are the connection details from one Secret.
type Credentials struct {
	User     User   `json:"user"`
	Secret   string `json:"secret"`
	Username string `json:"username"`
	Password string `json:"password"`
	Host     string `json:"host"`
	Port     string `json:"port"`
	Database string `json:"dbname,omitempty"`
	URI      string `json:"uri,omitempty"`
	JDBCURI  string `json:"jdbcURI,omitempty"`
	// Revealed is false when the password fields are masked.
	Revealed bool `json:"revealed"`
}

// SecretName returns the Secret that holds a user's credentials, or an
// error saying why there is none.
func SecretName(cl *cnpgv1.Cluster, u User) (string, error) {
	sp := cl.Spec
	switch u {
	case App:
		if sp.Bootstrap != nil && sp.Bootstrap.InitDB != nil && sp.Bootstrap.InitDB.Secret != nil {
			return sp.Bootstrap.InitDB.Secret.Name, nil
		}
		return cl.Name + "-app", nil
	case Superuser:
		if sp.EnableSuperuserAccess == nil || !*sp.EnableSuperuserAccess {
			return "", fmt.Errorf("superuser access is off for cluster %s (spec.enableSuperuserAccess), so there is no superuser secret", cl.Name)
		}
		if sp.SuperuserSecret != nil && sp.SuperuserSecret.Name != "" {
			return sp.SuperuserSecret.Name, nil
		}
		return cl.Name + "-superuser", nil
	}
	return "", fmt.Errorf("unknown user %q", u)
}

// Get reads a user's credentials. With reveal false the password, and the
// password inside the URIs, are masked.
func Get(ctx context.Context, c client.Reader, namespace, cluster string, u User, reveal bool) (*Credentials, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cluster}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, cluster, err)
	}
	name, err := SecretName(&cl, u)
	if err != nil {
		return nil, err
	}
	var s corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &s); err != nil {
		return nil, fmt.Errorf("reading secret %s/%s: %w", namespace, name, err)
	}
	return FromSecret(&cl, u, &s, reveal), nil
}

// FromSecret builds Credentials from a Secret, filling host and port from
// the cluster's read-write service when the Secret lacks them.
func FromSecret(cl *cnpgv1.Cluster, u User, s *corev1.Secret, reveal bool) *Credentials {
	v := func(k string) string { return string(s.Data[k]) }
	c := &Credentials{
		User: u, Secret: s.Name, Username: v("username"), Password: v("password"),
		Host: v("host"), Port: v("port"), Database: v("dbname"),
		URI: v("uri"), JDBCURI: v("jdbc-uri"), Revealed: true,
	}
	if c.Host == "" {
		c.Host = cl.Name + "-rw"
		if cl.Status.WriteService != "" {
			c.Host = cl.Status.WriteService
		}
	}
	if c.Port == "" {
		c.Port = "5432"
	}
	if !reveal {
		c.mask()
	}
	return c
}

func (c *Credentials) mask() {
	pw := c.Password
	c.Revealed = false
	if pw == "" {
		return
	}
	c.Password = Mask
	c.URI = maskURI(c.URI, pw)
	c.JDBCURI = strings.ReplaceAll(c.JDBCURI, url.QueryEscape(pw), Mask)
	c.JDBCURI = strings.ReplaceAll(c.JDBCURI, pw, Mask)
}

func maskURI(uri, pw string) string {
	if uri == "" {
		return ""
	}
	if u, err := url.Parse(uri); err == nil && u.User != nil {
		if _, ok := u.User.Password(); ok {
			u.User = url.UserPassword(u.User.Username(), "MASK")
			return strings.Replace(u.String(), ":MASK@", ":"+Mask+"@", 1)
		}
	}
	for _, enc := range []string{url.QueryEscape(pw), url.PathEscape(pw), pw} {
		uri = strings.ReplaceAll(uri, enc, Mask)
	}
	return uri
}
