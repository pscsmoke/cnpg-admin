package web

import (
	"context"
	"fmt"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/clientcert"
)

// clientCerts lists the cluster's client certificates, without keys.
func (s *Server) clientCerts(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	inv, err := clientcert.List(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"), s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// clientCertRequest is a new certificate: action issue (cnpg-admin signs
// it) or auto (the operator issues it for a DatabaseRole).
type clientCertRequest struct {
	Action string `json:"action"`
	// User is the PostgreSQL role, for both actions.
	User      string `json:"user"`
	Secret    string `json:"secret,omitempty"`
	Days      int    `json:"days,omitempty"`
	RenewDays int    `json:"renewDays,omitempty"`
	AddHBA    bool   `json:"addHBA,omitempty"`
}

func (s *Server) planClientCert(w http.ResponseWriter, r *http.Request) {
	var req clientCertRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	now := s.cfg.Now()
	switch req.Action {
	case "issue":
		if req.RenewDays != 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "renewDays goes with action auto"})
			return
		}
		ir := clientcert.IssueRequest{Namespace: ns, Cluster: name, User: req.User, Secret: req.Secret, Days: req.Days, AddHBA: req.AddHBA}
		s.planChange(w, r, "clientcert.issue", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return clientcert.PlanIssue(ctx, c, ir, now)
		})
	case "auto":
		if req.Secret != "" {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "the operator names the Secret itself; secret goes with action issue"})
			return
		}
		ar := clientcert.AutoRequest{Namespace: ns, Cluster: name, Role: req.User, Days: req.Days, RenewDays: req.RenewDays, AddHBA: req.AddHBA}
		s.planChange(w, r, "clientcert.auto", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return clientcert.PlanAuto(ctx, c, ar)
		})
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: `action must be "issue" or "auto"`})
	}
}

// clientCertChange is a change to one certificate: renew or revoke.
type clientCertChange struct {
	Action    string `json:"action"`
	Days      int    `json:"days,omitempty"`
	RemoveHBA bool   `json:"removeHBA,omitempty"`
}

func (s *Server) planClientCertChange(w http.ResponseWriter, r *http.Request) {
	var req clientCertChange
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, name, secret := r.PathValue("ns"), r.PathValue("name"), r.PathValue("secret")
	now := s.cfg.Now()
	switch req.Action {
	case "renew":
		rr := clientcert.RenewRequest{Namespace: ns, Cluster: name, Secret: secret, Days: req.Days}
		s.planChange(w, r, "clientcert.renew", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return clientcert.PlanRenew(ctx, c, rr, now)
		})
	case "revoke":
		vr := clientcert.RevokeRequest{Namespace: ns, Cluster: name, Secret: secret, RemoveHBA: req.RemoveHBA}
		s.planChange(w, r, "clientcert.revoke", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return clientcert.PlanRevoke(ctx, c, vr, now)
		})
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: `action must be "renew" or "revoke"`})
	}
}

// clientCertBundle returns a certificate with its private key. Like a
// password reveal it is a POST, so it needs the CSRF header, and each read
// is written to the audit log.
func (s *Server) clientCertBundle(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if err := decode(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	ns, name, secret := r.PathValue("ns"), r.PathValue("name"), r.PathValue("secret")
	title := fmt.Sprintf("Show client certificate key in Secret %s of %s/%s", secret, ns, name)
	var b *clientcert.Bundle
	e := audit.Entry{Action: "clientcert.reveal", Namespace: ns, Cluster: name, Title: title}
	err := s.cfg.Recorder.Do(ctx, c, s.actor(r), e, func(ctx context.Context) (err error) {
		b, err = clientcert.GetBundle(ctx, c.Client, ns, name, secret, s.cfg.Now())
		return err
	})
	outcome := "revealed"
	if err != nil {
		outcome = "failed: " + err.Error()
	}
	s.audit.Printf("user=%q context=%q kind=clientcert.reveal %q %s", identityName(r), c.Context, title, outcome)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, b)
}
