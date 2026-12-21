package support

import (
	"fmt"
	"sort"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
)

// Certificate is one TLS certificate a cluster uses, with its expiry as the
// operator records it in status.certificates.expirations.
type Certificate struct {
	Secret  string     `json:"secret"`
	Purpose string     `json:"purpose"`
	Expires *time.Time `json:"expires,omitempty"`
	// Managed is true when the operator made the certificate and renews it.
	Managed bool   `json:"managed"`
	Level   Level  `json:"level"`
	Text    string `json:"text"`
}

// RenewBefore is how long before expiry the operator renews the certificates
// it manages.
const RenewBefore = 7 * 24 * time.Hour

// UserWarnBefore and UserCriticalBefore grade certificates the operator does
// not renew: the person (or cert-manager) has to.
const (
	UserWarnBefore     = 30 * 24 * time.Hour
	UserCriticalBefore = 7 * 24 * time.Hour
)

// expiryLayouts are the ways the operator has written expirations: Go's
// time.Time String() (what it writes today) and RFC 3339.
var expiryLayouts = []string{"2006-01-02 15:04:05 -0700 MST", time.RFC3339, "2006-01-02 15:04:05.999999999 -0700 MST"}

func parseExpiry(s string) (time.Time, bool) {
	for _, l := range expiryLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Certificates lists a cluster's certificates, soonest expiry first.
func Certificates(cl *cnpgv1.Cluster, now time.Time) []Certificate {
	st := cl.Status.Certificates
	var spec cnpgv1.CertificatesConfiguration
	if cl.Spec.Certificates != nil {
		spec = *cl.Spec.Certificates
	}
	type role struct {
		purpose     string
		userDefined bool
	}
	roles := map[string]role{}
	add := func(name, purpose string, user bool) {
		if name == "" {
			return
		}
		if r, ok := roles[name]; ok {
			if purpose != "" {
				r.purpose += ", " + purpose
			}
			r.userDefined = r.userDefined || user
			roles[name] = r
			return
		}
		roles[name] = role{purpose, user}
	}
	add(st.ServerCASecret, "server CA", spec.ServerCASecret != "")
	add(st.ServerTLSSecret, "server TLS", spec.ServerTLSSecret != "")
	add(st.ClientCASecret, "client CA", spec.ClientCASecret != "")
	add(st.ReplicationTLSSecret, "replication client", spec.ReplicationTLSSecret != "")
	for name := range st.Expirations {
		add(name, "", false)
	}
	out := make([]Certificate, 0, len(roles))
	for name, r := range roles {
		c := Certificate{Secret: name, Purpose: r.purpose, Managed: !r.userDefined}
		if c.Purpose == "" {
			c.Purpose = "certificate"
		}
		raw, ok := st.Expirations[name]
		if t, parsed := parseExpiry(raw); ok && parsed {
			c.Expires = &t
		}
		c.Level, c.Text = gradeCert(c, raw, now)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Expires, out[j].Expires
		switch {
		case a == nil && b == nil:
			return out[i].Secret < out[j].Secret
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return a.Before(*b)
	})
	return out
}

func gradeCert(c Certificate, raw string, now time.Time) (Level, string) {
	if c.Expires == nil {
		if raw != "" {
			return Unknown, fmt.Sprintf("%s (%s): expiry %q not readable", c.Secret, c.Purpose, raw)
		}
		return Unknown, fmt.Sprintf("%s (%s): expiry not reported by the operator yet", c.Secret, c.Purpose)
	}
	left := c.Expires.Sub(now)
	when := c.Expires.UTC().Format("2006-01-02 15:04 UTC")
	switch {
	case left <= 0:
		return Critical, fmt.Sprintf("%s (%s) expired on %s; TLS connections to the cluster fail", c.Secret, c.Purpose, when)
	case c.Managed && left < RenewBefore-24*time.Hour:
		return Warning, fmt.Sprintf("%s (%s) expires %s in %s and the operator has not renewed it yet (it renews %d days ahead); check the operator log", c.Secret, c.Purpose, when, days(left), int(RenewBefore.Hours()/24))
	case c.Managed:
		return OK, fmt.Sprintf("%s (%s) expires %s, renewed by the operator", c.Secret, c.Purpose, when)
	case left < UserCriticalBefore:
		return Critical, fmt.Sprintf("%s (%s) expires %s, in %s; the operator does not renew certificates you provide", c.Secret, c.Purpose, when, days(left))
	case left < UserWarnBefore:
		return Warning, fmt.Sprintf("%s (%s) expires %s, in %s; renew it (the operator does not renew certificates you provide)", c.Secret, c.Purpose, when, days(left))
	}
	return OK, fmt.Sprintf("%s (%s) expires %s; you provide it, so renew it before then", c.Secret, c.Purpose, when)
}

func days(d time.Duration) string {
	n := int(d.Hours() / 24)
	switch {
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours())+1)
	case n == 1:
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}
