package web

import (
	"context"
	"net/http"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// Identity is who a request acts for.
type Identity struct {
	// User is the Kubernetes user name: in team mode the one impersonated,
	// in single-user mode the person who started the server (informational,
	// the kubeconfig's credentials decide what they can do).
	User string `json:"user"`
	// Groups are the Kubernetes groups impersonated in team mode.
	Groups []string `json:"groups,omitempty"`
	// Email and Name come from the ID token, for display only.
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
	// Source is "oidc" in team mode and "kubeconfig" in single-user mode.
	Source string `json:"source"`
}

const (
	SourceOIDC       = "oidc"
	SourceKubeconfig = "kubeconfig"
)

// impersonation is what Kubernetes calls should act as: nil in single-user
// mode, where the kubeconfig's own credentials are used.
func (id *Identity) impersonation() *kube.Impersonation {
	if id == nil || id.Source != SourceOIDC {
		return nil
	}
	return &kube.Impersonation{User: id.User, Groups: id.Groups}
}

type identityKey struct{}

func withIdentity(r *http.Request, id *Identity) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), identityKey{}, id))
}

// identityOf returns the request's identity. The guard sets it on every API
// request it lets through.
func identityOf(r *http.Request) *Identity {
	id, _ := r.Context().Value(identityKey{}).(*Identity)
	return id
}
